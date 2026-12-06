package client

import (
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

func TestTransferIdentityUsesConservativeSignedURLCandidates(t *testing.T) {
	tests := []struct {
		name  string
		left  string
		right string
		want  transferMatchReason
	}{
		{
			name:  "token differs",
			left:  "https://cdn.example/file.zip?token=123&version=4",
			right: "https://cdn.example/file.zip?token=456&version=4",
			want:  transferMatchSignedURL,
		},
		{
			name:  "semantic parameter differs",
			left:  "https://cdn.example/file.zip?version=4",
			right: "https://cdn.example/file.zip?version=5",
		},
		{
			name:  "semantic and signing parameters differ",
			left:  "https://cdn.example/file.zip?token=123&version=4",
			right: "https://cdn.example/file.zip?token=456&version=5",
		},
		{
			name:  "different path",
			left:  "https://cdn.example/file.zip?token=123",
			right: "https://cdn.example/other.zip?token=456",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := transferIdentityMatch(test.left, "incoming.zip", test.right, "different-name.zip")
			if got != test.want {
				t.Fatalf("transferIdentityMatch() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestTorrentInfoHashesNormalizeMagnetTopicsAndMatchMetainfo(t *testing.T) {
	v1InfoBytes, err := bencode.Marshal(metainfo.Info{
		Name:        "test",
		PieceLength: 16384,
		Pieces:      []byte(strings.Repeat("x", 20)),
	})
	if err != nil {
		t.Fatal(err)
	}
	v1Hashes := torrentInfoHashesFromInfoBytes(v1InfoBytes)
	if len(v1Hashes) != 1 || !strings.HasPrefix(v1Hashes[0], "btih:") {
		t.Fatalf("v1 torrent info hashes = %v, want only a v1 hash", v1Hashes)
	}
	v1 := strings.TrimPrefix(v1Hashes[0], "btih:")
	decoded, err := hex.DecodeString(v1)
	if err != nil {
		t.Fatal(err)
	}
	base32Hash := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(decoded)
	for _, magnet := range []string{
		"magnet:?xt=urn:btih:" + v1,
		"magnet:?xt=urn:btih:" + base32Hash,
	} {
		if got := torrentInfoHashesFromSource(magnet); !sameTorrentInfoHash(got, v1Hashes) {
			t.Errorf("torrentInfoHashesFromSource(%q) = %v, want a matching info hash", magnet, got)
		}
	}
	if got := torrentInfoHashesFromSource("magnet:?xt=urn:btmh:1220deadbeef"); len(got) != 0 {
		t.Fatalf("invalid v2 multihash accepted: %v", got)
	}

	v2InfoBytes := []byte("d9:file treed0:d6:lengthi1e11:pieces root32:" +
		strings.Repeat("x", 32) + "ee12:meta versioni2e4:name4:test12:piece lengthi16384ee")
	var decodedV2 metainfo.Info
	if err := bencode.Unmarshal(v2InfoBytes, &decodedV2); err != nil {
		t.Fatalf("decode generated v2 info bytes: %v; bytes=%q", err, v2InfoBytes)
	}
	v2Hashes := torrentInfoHashesFromInfoBytes(v2InfoBytes)
	if len(v2Hashes) != 1 || !strings.HasPrefix(v2Hashes[0], "btmh:1220") {
		t.Fatalf("v2 torrent info hashes = %v, want only a v2 hash", v2Hashes)
	}
	v2 := strings.TrimPrefix(v2Hashes[0], "btmh:")
	if got := torrentInfoHashesFromSource("magnet:?xt=urn:btmh:" + v2); !sameTorrentInfoHash(got, v2Hashes) {
		t.Fatalf("v2 magnet hashes = %v, want %v", got, v2Hashes)
	}

	hybridInfoBytes := []byte("d9:file treed0:d6:lengthi1e11:pieces root32:" +
		strings.Repeat("x", 32) + "ee6:lengthi1e12:meta versioni2e4:name4:test12:piece lengthi16384e6:pieces20:" +
		strings.Repeat("x", 20) + "e")
	hybridHashes := torrentInfoHashesFromInfoBytes(hybridInfoBytes)
	if len(hybridHashes) != 2 || !strings.HasPrefix(hybridHashes[0], "btih:") || !strings.HasPrefix(hybridHashes[1], "btmh:1220") {
		t.Fatalf("hybrid torrent info hashes = %v, want both v1 and v2 hashes", hybridHashes)
	}
}

func TestCrossProtocolDuplicatesAreCandidatesAndShareCreationLock(t *testing.T) {
	downloads := &DownloadManager{tasks: make(map[string]*downloadTask)}
	torrents := &TorrentManager{tasks: make(map[string]*torrentTask)}
	connectTransferManagers(downloads, torrents)
	directory := t.TempDir()
	torrentSource := "magnet:?xt=urn:btih:1111111111111111111111111111111111111111"

	var ready sync.WaitGroup
	ready.Add(2)
	start := make(chan struct{})
	var created atomic.Int64
	var duplicates atomic.Int64
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		ready.Done()
		<-start
		err := withUniqueTransferCreate(downloads.creationLocks(), "https://cdn.example/ubuntu.iso", "ubuntu.iso", "", false, downloads.FindDuplicates, func() error {
			downloads.mu.Lock()
			downloads.tasks["http-transfer"] = &downloadTask{
				id: "http-transfer", name: "ubuntu.iso", target: "https://cdn.example/ubuntu.iso",
				final: filepath.Join(directory, "ubuntu.iso"), state: "paused",
			}
			downloads.mu.Unlock()
			created.Add(1)
			return nil
		})
		if err != nil {
			var conflict *duplicateTransferConflict
			if !errors.As(err, &conflict) {
				t.Errorf("HTTP creation error = %v, want duplicate conflict", err)
			}
			duplicates.Add(1)
		}
	}()
	go func() {
		defer wait.Done()
		ready.Done()
		<-start
		err := withUniqueTransferCreate(torrents.creationLocks(), torrentSource, "ubuntu.iso", "", false, torrents.FindDuplicates, func() error {
			torrents.mu.Lock()
			torrents.tasks["torrent-transfer"] = &torrentTask{
				id: "torrent-transfer", name: "ubuntu.iso", source: torrentSource,
				outputDir: directory, state: "paused", infoHashes: torrentInfoHashesFromSource(torrentSource),
			}
			torrents.mu.Unlock()
			created.Add(1)
			return nil
		})
		if err != nil {
			var conflict *duplicateTransferConflict
			if !errors.As(err, &conflict) {
				t.Errorf("torrent creation error = %v, want duplicate conflict", err)
			}
			duplicates.Add(1)
		}
	}()
	ready.Wait()
	close(start)
	wait.Wait()
	if created.Load() != 1 || duplicates.Load() != 1 {
		t.Fatalf("cross-protocol create results: created=%d duplicates=%d, want 1 each", created.Load(), duplicates.Load())
	}
	downloads.mu.Lock()
	if downloads.tasks["http-transfer"] == nil {
		downloads.tasks["http-transfer"] = &downloadTask{
			id: "http-transfer", name: "ubuntu.iso", target: "https://cdn.example/ubuntu.iso",
			final: filepath.Join(directory, "ubuntu.iso"), state: "paused",
		}
	}
	downloads.mu.Unlock()
	torrents.mu.Lock()
	if torrents.tasks["torrent-transfer"] == nil {
		torrents.tasks["torrent-transfer"] = &torrentTask{
			id: "torrent-transfer", name: "ubuntu.iso", source: torrentSource,
			outputDir: directory, state: "paused", infoHashes: torrentInfoHashesFromSource(torrentSource),
		}
	}
	torrents.mu.Unlock()

	downloadMatches := downloads.FindDuplicates("https://mirror.example/other.iso", "ubuntu.iso", "")
	var foundTorrentCandidate bool
	for _, match := range downloadMatches {
		foundTorrentCandidate = foundTorrentCandidate || (match.Kind == "torrent" && match.MatchReason == transferMatchFilename)
	}
	if !foundTorrentCandidate {
		t.Fatalf("HTTP-side cross-protocol matches = %+v, want a torrent filename candidate", downloadMatches)
	}
	torrentMatches := torrents.FindDuplicates("magnet:?xt=urn:btih:2222222222222222222222222222222222222222", "ubuntu.iso", "")
	var foundDownloadCandidate bool
	for _, match := range torrentMatches {
		foundDownloadCandidate = foundDownloadCandidate || (match.Kind == "download" && match.MatchReason == transferMatchFilename)
	}
	if !foundDownloadCandidate {
		t.Fatalf("torrent-side cross-protocol matches = %+v, want an HTTP filename candidate", torrentMatches)
	}
}

func TestDownloadManagerFindDuplicatesByNormalizedURLOrFilename(t *testing.T) {
	directory := t.TempDir()
	otherDirectory := t.TempDir()
	now := time.Now()
	manager := &DownloadManager{tasks: map[string]*downloadTask{
		"same-url": {
			id: "same-url", name: "renamed.zip",
			target: "https://EXAMPLE.com/archive.zip?token=old#fragment",
			final:  filepath.Join(directory, "renamed.zip"), size: 100, state: "completed", addedAt: now,
		},
		"same-url-other-directory": {
			id: "same-url-other-directory", name: "archive.zip",
			target: "https://example.com/archive.zip?token=old",
			final:  filepath.Join(otherDirectory, "archive.zip"), size: 100, state: "paused", addedAt: now.Add(-time.Minute),
		},
		"same-name-different-url": {
			id: "same-name-different-url", name: "archive.zip",
			target: "https://mirror.example/archive.zip?token=new",
			final:  filepath.Join(directory, "archive.zip"), size: 100, state: "paused", addedAt: now.Add(time.Minute),
		},
	}}

	duplicates := manager.FindDuplicates(
		"https://example.com/archive.zip?token=old#new-fragment",
		"incoming.zip",
		"",
	)
	if len(duplicates) != 2 || duplicates[0].ID != "same-url" || duplicates[1].ID != "same-url-other-directory" {
		t.Fatalf("FindDuplicates() = %+v, want both matching normalized URLs regardless of destination", duplicates)
	}

	duplicates = manager.FindDuplicates("https://mirror.example/new", "archive.zip", "")
	if len(duplicates) != 2 {
		t.Fatalf("FindDuplicates() by filename = %+v, want both existing archive.zip transfers", duplicates)
	}
}

func TestScreenshotSameFilenameDifferentURLsAreDuplicates(t *testing.T) {
	directory := t.TempDir()
	manager := &DownloadManager{tasks: map[string]*downloadTask{
		"active-1": {
			id: "active-1", name: "Hit - Drugs.7z", target: "https://mirror-a.example/archive?token=one",
			final: filepath.Join(directory, "Hit - Drugs.7z"), size: 100, state: "downloading",
		},
		"active-2": {
			id: "active-2", name: "Hit - Drugs.7z", target: "https://mirror-b.example/archive?token=two",
			final: filepath.Join(directory, "Hit - Drugs.7z"), size: 100, state: "downloading",
		},
		"active-3": {
			id: "active-3", name: "Hit - Drugs.7z", target: "https://mirror-c.example/archive?token=three",
			final: filepath.Join(directory, "Hit - Drugs.7z"), size: 100, state: "downloading",
		},
		"completed": {
			id: "completed", name: "Hit - Drugs.7z", target: "https://mirror-d.example/archive?token=four",
			final: filepath.Join(directory, "Hit - Drugs.7z"), size: 100, state: "completed",
		},
	}}

	if duplicates := manager.FindDuplicates("https://mirror-e.example/archive?token=five", "Hit - Drugs.7z", ""); len(duplicates) != 4 {
		t.Fatalf("same-name downloads from different URLs = %+v; want all 4 existing transfers", duplicates)
	}
}

func TestConcurrentTransferCreationAllowsOnlyOneMatchingDownload(t *testing.T) {
	directory := t.TempDir()
	manager := &DownloadManager{tasks: make(map[string]*downloadTask)}
	const requestCount = 24
	var created atomic.Int64
	var duplicates atomic.Int64
	var wait sync.WaitGroup

	for index := 0; index < requestCount; index++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			id := fmt.Sprintf("request-%02d", index)
			source := fmt.Sprintf("https://mirror-%02d.example/archive.zip", index)
			err := withUniqueTransferCreate(
				&manager.createLocks,
				source,
				"Hit - Drugs.7z",
				"",
				false,
				manager.FindDuplicates,
				func() error {
					manager.mu.Lock()
					manager.tasks[id] = &downloadTask{
						id: id, name: "Hit - Drugs.7z", target: source,
						final: filepath.Join(directory, "Hit - Drugs.7z"), state: "downloading", addedAt: time.Now(),
					}
					manager.mu.Unlock()
					created.Add(1)
					return nil
				},
			)
			if err != nil {
				if _, ok := err.(*duplicateTransferConflict); !ok {
					t.Errorf("create transfer: %v", err)
					return
				}
				duplicates.Add(1)
			}
		}(index)
	}
	wait.Wait()

	if created.Load() != 1 || duplicates.Load() != requestCount-1 || len(manager.List()) != 1 {
		t.Fatalf("created=%d duplicate conflicts=%d queued=%d; want 1, %d, 1",
			created.Load(), duplicates.Load(), len(manager.List()), requestCount-1)
	}
}

func TestExplicitReaddAndChangedURLRefreshAreNotSuppressed(t *testing.T) {
	directory := t.TempDir()
	manager := &DownloadManager{tasks: map[string]*downloadTask{
		"existing": {
			id: "existing", name: "archive.zip", target: "https://example.com/old",
			final: filepath.Join(directory, "archive.zip"), size: 100, state: "paused",
		},
	}}

	err := withUniqueTransferCreate(
		&manager.createLocks,
		"https://example.com/old",
		directory,
		"",
		true,
		manager.FindDuplicates,
		func() error {
			manager.mu.Lock()
			manager.tasks["another-copy"] = &downloadTask{
				id: "another-copy", name: "archive-copy.zip", target: "https://example.com/old",
				final: filepath.Join(directory, "archive-copy.zip"), size: 100, state: "downloading",
			}
			manager.mu.Unlock()
			return nil
		},
	)
	if err != nil {
		t.Fatalf("explicitly allowed re-add was rejected: %v", err)
	}

	err = withUniqueTransferCreate(
		&manager.createLocks,
		"https://example.com/new",
		directory,
		"existing",
		false,
		manager.FindDuplicates,
		func() error {
			manager.mu.Lock()
			task := manager.tasks["existing"]
			manager.mu.Unlock()
			task.mu.Lock()
			task.target = "https://example.com/new"
			task.mu.Unlock()
			return nil
		},
	)
	if err != nil {
		t.Fatalf("changed-URL refresh was rejected as its own duplicate: %v", err)
	}
}

func TestRestoredDownloadKeepsPartialStateAndIsExcludedFromItself(t *testing.T) {
	directory := t.TempDir()
	resumeDirectory := filepath.Join(t.TempDir(), "resume")
	if err := os.MkdirAll(resumeDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	const id = "0123456789abcdef"
	finalPath := filepath.Join(directory, "partial.bin")
	partPath := finalPath + "." + id + ".part"
	part, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := part.Truncate(8); err != nil {
		_ = part.Close()
		t.Fatal(err)
	}
	if err := part.Close(); err != nil {
		t.Fatal(err)
	}

	resumePath := filepath.Join(resumeDirectory, id+".json")
	record := downloadResumeRecord{
		Version: 1, ID: id, URL: "https://example.com/partial.bin", Name: "partial.bin",
		TargetPath: finalPath, Size: 8, ChunkSize: 4, Completed: []bool{true, false},
	}
	manager := &DownloadManager{
		tasks: make(map[string]*downloadTask), reserved: make(map[string]struct{}),
		outputDir: directory, resumeDir: resumeDirectory,
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close restored download manager: %v", err)
		}
	})
	if err := manager.restoreRecord(resumePath, record); err != nil {
		t.Fatalf("restore saved partial transfer: %v", err)
	}
	restored, ok := manager.tasks[id]
	if !ok {
		t.Fatal("restored transfer is missing")
	}
	snapshot := restored.snapshot()
	if snapshot.State != "paused" || snapshot.Downloaded != 4 || snapshot.Source != record.URL {
		t.Fatalf("restored snapshot = %+v; want paused with 4 completed bytes", snapshot)
	}
	if matches := manager.FindDuplicates(record.URL, record.Name, id); len(matches) != 0 {
		t.Fatalf("restored transfer matched itself: %+v", matches)
	}
	if matches := manager.FindDuplicates(record.URL, record.Name, ""); len(matches) != 1 || matches[0].ID != id {
		t.Fatalf("restored transfer was not registered for future duplicate checks: %+v", matches)
	}
}
