package client

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

type transferMatchReason string

const (
	transferMatchExactURL    transferMatchReason = "exact_url"
	transferMatchSignedURL   transferMatchReason = "signed_url_candidate"
	transferMatchFilename    transferMatchReason = "filename"
	transferMatchTorrentHash transferMatchReason = "torrent_info_hash"
)

type transferCreationLocks struct {
	mu      sync.Mutex
	entries map[string]*transferCreationLock
}

type transferCreationLock struct {
	mu   sync.Mutex
	refs int
}

type duplicateTransferConflict struct {
	matches any
}

func (err *duplicateTransferConflict) Error() string {
	return "a matching transfer already exists"
}

func (locks *transferCreationLocks) lock(source, filename string) (func(), error) {
	keys := make([]string, 0, 2)
	if normalized := normalizedTransferSource(source); normalized != "" {
		keys = append(keys, "url\x00"+normalized)
	}
	if normalized := normalizedTransferFilename(filename); normalized != "" {
		keys = append(keys, "filename\x00"+normalized)
	}
	if len(keys) == 0 {
		return nil, errors.New("transfer URL or filename cannot be normalized")
	}
	sort.Strings(keys)

	locks.mu.Lock()
	if locks.entries == nil {
		locks.entries = make(map[string]*transferCreationLock)
	}
	entries := make([]*transferCreationLock, len(keys))
	for index, key := range keys {
		entry := locks.entries[key]
		if entry == nil {
			entry = &transferCreationLock{}
			locks.entries[key] = entry
		}
		entry.refs++
		entries[index] = entry
	}
	locks.mu.Unlock()

	for _, entry := range entries {
		entry.mu.Lock()
	}
	return func() {
		for index := len(entries) - 1; index >= 0; index-- {
			entries[index].mu.Unlock()
		}
		locks.mu.Lock()
		for index, key := range keys {
			entry := entries[index]
			entry.refs--
			if entry.refs == 0 {
				delete(locks.entries, key)
			}
		}
		locks.mu.Unlock()
	}, nil
}

func withUniqueTransferCreate[T any](
	locks *transferCreationLocks,
	source, filename, excludeID string,
	skipDuplicateCheck bool,
	findDuplicates func(string, string, string) []T,
	create func() error,
) error {
	unlock, err := locks.lock(source, filename)
	if err != nil {
		return err
	}
	defer unlock()

	if !skipDuplicateCheck {
		matches := findDuplicates(source, filename, excludeID)
		if len(matches) > 0 {
			return &duplicateTransferConflict{matches: matches}
		}
	}
	return create()
}

func normalizedTransferSource(raw string) string {
	target, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || target.Scheme == "" {
		return ""
	}
	target.Scheme = strings.ToLower(target.Scheme)
	target.Fragment = ""
	target.RawFragment = ""

	switch target.Scheme {
	case "http", "https":
		if target.Host == "" {
			return ""
		}
		target.Host = strings.ToLower(target.Host)
		return target.String()
	case "magnet":
		query, err := url.ParseQuery(target.RawQuery)
		if err != nil {
			return ""
		}
		target.RawQuery = query.Encode()
		return target.String()
	case "file":
		path, err := localTorrentPath(raw)
		if err != nil {
			return ""
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return ""
		}
		absolute = filepath.Clean(absolute)
		if runtime.GOOS == "windows" {
			absolute = strings.ToLower(absolute)
		}
		return "file:" + absolute
	default:
		return ""
	}
}

func normalizedTransferFilename(filename string) string {
	if strings.TrimSpace(filename) == "" {
		return ""
	}
	return strings.ToLower(sanitizeDownloadFilename(filename))
}

func transferIdentityMatch(source, filename, otherSource, otherFilename string) transferMatchReason {
	leftSource := normalizedTransferSource(source)
	rightSource := normalizedTransferSource(otherSource)
	if leftSource != "" && leftSource == rightSource {
		return transferMatchExactURL
	}
	if leftSource != "" && rightSource != "" {
		leftCandidate := normalizedSignedTransferSource(leftSource)
		rightCandidate := normalizedSignedTransferSource(rightSource)
		if leftCandidate != "" && leftCandidate == rightCandidate {
			return transferMatchSignedURL
		}
	}
	leftFilename := normalizedTransferFilename(filename)
	rightFilename := normalizedTransferFilename(otherFilename)
	if leftFilename != "" && leftFilename == rightFilename {
		return transferMatchFilename
	}
	return ""
}

func normalizedSignedTransferSource(raw string) string {
	target, err := url.Parse(raw)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return ""
	}
	query, err := url.ParseQuery(target.RawQuery)
	if err != nil {
		return ""
	}
	removedSigningParameter := false
	for name := range query {
		if isKnownSigningParameter(name) {
			query.Del(name)
			removedSigningParameter = true
		}
	}
	if !removedSigningParameter {
		return ""
	}
	target.RawQuery = query.Encode()
	return target.String()
}

func isKnownSigningParameter(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "token", "access_token", "auth_key", "signature", "sig", "expires",
		"policy", "key-pair-id", "hdnea", "__gda__", "jwt":
		return true
	default:
		return strings.HasPrefix(name, "x-amz-") || strings.HasPrefix(name, "x-goog-")
	}
}

func torrentInfoHashesFromSource(source string) []string {
	target, err := url.Parse(strings.TrimSpace(source))
	if err != nil {
		return nil
	}
	if strings.EqualFold(target.Scheme, "file") {
		path, err := localTorrentPath(source)
		if err != nil {
			return nil
		}
		metadata, err := metainfo.LoadFromFile(path)
		if err != nil {
			return nil
		}
		return torrentInfoHashesFromInfoBytes(metadata.InfoBytes)
	}
	if !strings.EqualFold(target.Scheme, "magnet") {
		return nil
	}
	query, err := url.ParseQuery(target.RawQuery)
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{})
	var hashes []string
	for _, topic := range query["xt"] {
		topic = strings.TrimSpace(topic)
		switch {
		case strings.HasPrefix(strings.ToLower(topic), "urn:btih:"):
			if hash := normalizeBTIH(strings.TrimSpace(topic[len("urn:btih:"):])); hash != "" {
				if _, exists := seen[hash]; !exists {
					seen[hash] = struct{}{}
					hashes = append(hashes, hash)
				}
			}
		case strings.HasPrefix(strings.ToLower(topic), "urn:btmh:"):
			value := strings.ToLower(strings.TrimSpace(topic[len("urn:btmh:"):]))
			if isSHA256Multihash(value) {
				hash := "btmh:" + value
				if _, exists := seen[hash]; !exists {
					seen[hash] = struct{}{}
					hashes = append(hashes, hash)
				}
			}
		}
	}
	sort.Strings(hashes)
	return hashes
}

func normalizeBTIH(value string) string {
	if len(value) == 40 {
		decoded, err := hex.DecodeString(value)
		if err == nil && len(decoded) == sha1.Size {
			return "btih:" + strings.ToLower(value)
		}
	}
	if len(value) == 32 {
		decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(value))
		if err == nil && len(decoded) == sha1.Size {
			return "btih:" + hex.EncodeToString(decoded)
		}
	}
	return ""
}

func isSHA256Multihash(value string) bool {
	if len(value) != 68 || !strings.HasPrefix(value, "1220") {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 34
}

func torrentInfoHashesFromInfoBytes(info []byte) []string {
	if len(info) == 0 {
		return nil
	}
	metadata := metainfo.MetaInfo{InfoBytes: bencode.Bytes(info)}
	parsed, err := metadata.UnmarshalInfo()
	if err != nil {
		return nil
	}
	var hashes []string
	if parsed.HasV1() {
		v1 := sha1.Sum(info)
		hashes = append(hashes, "btih:"+hex.EncodeToString(v1[:]))
	}
	if parsed.HasV2() {
		v2 := sha256.Sum256(info)
		hashes = append(hashes, "btmh:1220"+hex.EncodeToString(v2[:]))
	}
	return hashes
}

func sameTorrentInfoHash(left, right []string) bool {
	if len(left) == 0 || len(right) == 0 {
		return false
	}
	index := make(map[string]struct{}, len(left))
	for _, hash := range left {
		index[hash] = struct{}{}
	}
	for _, hash := range right {
		if _, ok := index[hash]; ok {
			return true
		}
	}
	return false
}

func downloadSnapshotFromTorrent(snapshot TorrentSnapshot) DownloadSnapshot {
	return DownloadSnapshot{
		Kind:        "torrent",
		ID:          snapshot.ID,
		Name:        snapshot.Name,
		AddedAt:     snapshot.AddedAt,
		State:       snapshot.State,
		Source:      snapshot.Source,
		Location:    snapshot.Location,
		Size:        snapshot.Size,
		Downloaded:  snapshot.Downloaded,
		SpeedBps:    snapshot.SpeedBps,
		Progress:    snapshot.Progress,
		Error:       snapshot.Error,
		CanResume:   snapshot.CanResume,
		Networks:    []DownloadNetworkSnapshot{},
		MatchReason: snapshot.MatchReason,
	}
}

func torrentSnapshotFromDownload(snapshot DownloadSnapshot) TorrentSnapshot {
	return TorrentSnapshot{
		Kind:          "download",
		ID:            snapshot.ID,
		Name:          snapshot.Name,
		AddedAt:       snapshot.AddedAt,
		State:         snapshot.State,
		Source:        snapshot.Source,
		Location:      snapshot.Location,
		Size:          snapshot.Size,
		Downloaded:    snapshot.Downloaded,
		SpeedBps:      snapshot.SpeedBps,
		Progress:      snapshot.Progress,
		Error:         snapshot.Error,
		CanResume:     snapshot.CanResume,
		Networks:      []string{},
		Files:         []TorrentFileSnapshot{},
		Trackers:      []string{},
		PeerAddresses: []string{},
		MatchReason:   snapshot.MatchReason,
	}
}

func connectTransferManagers(downloads *DownloadManager, torrents *TorrentManager) {
	if downloads == nil || torrents == nil {
		return
	}
	sharedLocks := &transferCreationLocks{}
	downloads.sharedCreateLocks = sharedLocks
	torrents.sharedCreateLocks = sharedLocks
	downloads.crossTorrentDuplicates = func(source, filename, excludeID string) []TorrentSnapshot {
		return torrents.findLocalDuplicates(source, filename, excludeID)
	}
	torrents.crossDownloadDuplicates = func(source, filename, excludeID string) []DownloadSnapshot {
		return downloads.findLocalDuplicates(source, filename, excludeID)
	}
}

func writeDuplicateTransferConflict(w http.ResponseWriter, err error) bool {
	var conflict *duplicateTransferConflict
	if !errors.As(err, &conflict) {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error":      "A transfer with this URL or filename already exists.",
		"duplicates": conflict.matches,
	})
	return true
}
