package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

type downloadResumeRecord struct {
	Version                int               `json:"version"`
	ID                     string            `json:"id"`
	URL                    string            `json:"url"`
	Name                   string            `json:"name"`
	TargetPath             string            `json:"targetPath,omitempty"`
	Size                   int64             `json:"size"`
	AddedAt                time.Time         `json:"addedAt,omitempty"`
	ChunkSize              int64             `json:"chunkSize"`
	ETag                   string            `json:"etag,omitempty"`
	LastModified           string            `json:"lastModified,omitempty"`
	SHA256                 string            `json:"sha256,omitempty"`
	Completed              []bool            `json:"completed"`
	Headers                map[string]string `json:"headers,omitempty"`
	Streaming              bool              `json:"streaming,omitempty"`
	AutoRetry              bool              `json:"autoRetry,omitempty"`
	AddressRefreshRequired bool              `json:"addressRefreshRequired,omitempty"`
	RetryCount             int               `json:"retryCount,omitempty"`
	ReplaceID              string            `json:"replaceId,omitempty"`
	ReplaceTo              string            `json:"replaceTo,omitempty"`
}

func (m *DownloadManager) restore() error {
	entries, err := os.ReadDir(m.resumeDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list saved downloads: %w", err)
	}
	var restoreErrors []error
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		path := filepath.Join(m.resumeDir, entry.Name())
		var record downloadResumeRecord
		if err := readResumeState(path, &record); err != nil {
			restoreErrors = append(restoreErrors, fmt.Errorf("%s: %w", entry.Name(), err))
			continue
		}
		if err := m.restoreRecord(path, record); err != nil {
			restoreErrors = append(restoreErrors, fmt.Errorf("%s: %w", entry.Name(), err))
		}
	}
	return errors.Join(restoreErrors...)
}

func (m *DownloadManager) restoreRecord(path string, record downloadResumeRecord) error {
	if record.Version != 1 || !validDownloadID(record.ID) || filepath.Base(path) != record.ID+".json" {
		return errors.New("resume record has an invalid version or ID")
	}
	target, err := url.ParseRequestURI(record.URL)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return errors.New("resume record has an invalid download URL")
	}
	name := sanitizeDownloadFilename(record.Name)
	if name != record.Name || record.Size <= 0 || record.ChunkSize <= 0 || record.ChunkSize > maxDownloadChunkSize {
		return errors.New("resume record has invalid file details")
	}
	chunkCount := (record.Size + record.ChunkSize - 1) / record.ChunkSize
	if chunkCount <= 0 || chunkCount > 16<<20 || int64(len(record.Completed)) != chunkCount {
		return errors.New("resume record has an invalid completed-chunk map")
	}
	finalPath := record.TargetPath
	if finalPath == "" {
		finalPath = filepath.Join(m.outputDir, name)
	}
	if !filepath.IsAbs(finalPath) {
		return errors.New("resume record has an invalid destination path")
	}
	finalPath = filepath.Clean(finalPath)
	if record.ReplaceID != "" && !validDownloadID(record.ReplaceID) {
		return errors.New("resume record has an invalid replacement ID")
	}
	if record.ReplaceTo != "" {
		if !filepath.IsAbs(record.ReplaceTo) ||
			filepath.Base(filepath.Clean(record.ReplaceTo)) != name ||
			filepath.Clean(record.ReplaceTo) == finalPath ||
			filepath.Clean(filepath.Dir(record.ReplaceTo)) != filepath.Clean(filepath.Dir(finalPath)) ||
			filepath.Base(finalPath) != ".splixo-"+record.ID+".replacement" ||
			record.ReplaceID == "" {
			return errors.New("resume record has an invalid replacement path")
		}
	} else if filepath.Base(finalPath) != name || record.ReplaceID != "" {
		return errors.New("resume record has an invalid destination path")
	}
	if record.RetryCount < 0 {
		return errors.New("resume record has an invalid retry count")
	}
	partPath := finalPath + "." + record.ID + ".part"
	part, err := os.OpenFile(partPath, os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("open partial file: %w", err)
	}
	info, err := part.Stat()
	if err != nil {
		_ = part.Close()
		return fmt.Errorf("inspect partial file: %w", err)
	}
	if info.Size() != record.Size {
		_ = part.Close()
		return fmt.Errorf("partial file size is %d, expected %d", info.Size(), record.Size)
	}
	addedAt := record.AddedAt
	if addedAt.IsZero() {
		addedAt = info.ModTime()
	}
	if _, err := os.Stat(finalPath); err == nil {
		_ = part.Close()
		return errors.New("destination file already exists; refusing to overwrite it")
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = part.Close()
		return fmt.Errorf("check destination file: %w", err)
	}

	taskCtx, cancel := context.WithCancel(context.Background())
	task := &downloadTask{
		id:                     record.ID,
		name:                   name,
		addedAt:                addedAt,
		state:                  "paused",
		size:                   record.Size,
		file:                   part,
		partPath:               partPath,
		final:                  finalPath,
		target:                 target.String(),
		etag:                   record.ETag,
		modified:               record.LastModified,
		sha256:                 record.SHA256,
		resumePath:             path,
		ctx:                    taskCtx,
		cancel:                 cancel,
		streaming:              record.Streaming,
		replaceID:              record.ReplaceID,
		replaceTo:              record.ReplaceTo,
		autoRetry:              record.AutoRetry,
		addressRefreshRequired: record.AddressRefreshRequired,
		retryCount:             record.RetryCount,
		chunkSize:              record.ChunkSize,
		completed:              append([]bool(nil), record.Completed...),
		rangeProgress:          make(map[int64]int64),
		lastSample:             time.Now(),
	}
	if task.autoRetry || task.addressRefreshRequired {
		task.state = "failed"
		if task.autoRetry {
			task.retryAfter = time.Now().Add(time.Second)
		} else {
			task.err = "The server rejected this address or its file changed. Enter a fresh URL to verify and resume."
		}
	}
	if len(record.Headers) > 0 {
		task.headers = make(http.Header)
		for name, value := range record.Headers {
			task.headers.Set(name, value)
		}
	}
	for index, complete := range task.completed {
		if complete {
			bytes := task.chunkLength(int64(index))
			task.downloaded.Add(bytes)
		}
	}
	err = withUniqueTransferCreate(
		m.creationLocks(),
		task.target,
		task.name,
		task.id,
		true,
		m.FindDuplicates,
		func() error {
			m.mu.Lock()
			defer m.mu.Unlock()
			if _, exists := m.reserved[finalPath]; exists {
				return errors.New("another saved download uses this destination")
			}
			m.reserved[finalPath] = struct{}{}
			m.tasks[record.ID] = task
			return nil
		},
	)
	if err != nil {
		_ = part.Close()
		cancel()
		return err
	}
	return nil
}

func validDownloadID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for _, value := range id {
		if (value < '0' || value > '9') && (value < 'a' || value > 'f') {
			return false
		}
	}
	return true
}

func (task *downloadTask) chunkLength(index int64) int64 {
	start := index * task.chunkSize
	if start >= task.size {
		return 0
	}
	return min(task.chunkSize, task.size-start)
}

func (task *downloadTask) persistResumeState() error {
	task.checkpointMu.Lock()
	defer task.checkpointMu.Unlock()
	if task.file != nil {
		if err := task.file.Sync(); err != nil {
			return fmt.Errorf("flush partial download: %w", err)
		}
	}
	task.mu.Lock()
	headers := make(map[string]string)
	for _, name := range []string{"Cookie", "User-Agent", "Referer", "Authorization"} {
		if value := task.headers.Get(name); value != "" {
			headers[name] = value
		}
	}
	record := downloadResumeRecord{
		Version:                1,
		ID:                     task.id,
		URL:                    task.target,
		Name:                   task.name,
		TargetPath:             task.final,
		Size:                   task.size,
		AddedAt:                task.addedAt,
		ChunkSize:              task.chunkSize,
		ETag:                   task.etag,
		LastModified:           task.modified,
		SHA256:                 task.sha256,
		Completed:              append([]bool(nil), task.completed...),
		Headers:                headers,
		Streaming:              task.streaming,
		AutoRetry:              task.autoRetry,
		AddressRefreshRequired: task.addressRefreshRequired,
		RetryCount:             task.retryCount,
		ReplaceID:              task.replaceID,
		ReplaceTo:              task.replaceTo,
	}
	task.mu.Unlock()
	if err := writeResumeState(task.resumePath, record); err != nil {
		return fmt.Errorf("save download checkpoint: %w", err)
	}
	task.downloaded.Store(task.completedBytes())
	return nil
}

func (task *downloadTask) completeChunk(index int64) error {
	task.checkpointMu.Lock()
	defer task.checkpointMu.Unlock()
	if err := task.file.Sync(); err != nil {
		return fmt.Errorf("flush completed range: %w", err)
	}
	task.mu.Lock()
	if index < 0 || index >= int64(len(task.completed)) {
		task.mu.Unlock()
		return fmt.Errorf("download range index %d is out of bounds", index)
	}
	task.completed[index] = true
	headers := make(map[string]string)
	for _, name := range []string{"Cookie", "User-Agent", "Referer", "Authorization"} {
		if value := task.headers.Get(name); value != "" {
			headers[name] = value
		}
	}
	record := downloadResumeRecord{
		Version:                1,
		ID:                     task.id,
		URL:                    task.target,
		Name:                   task.name,
		TargetPath:             task.final,
		Size:                   task.size,
		AddedAt:                task.addedAt,
		ChunkSize:              task.chunkSize,
		ETag:                   task.etag,
		LastModified:           task.modified,
		SHA256:                 task.sha256,
		Completed:              append([]bool(nil), task.completed...),
		Headers:                headers,
		Streaming:              task.streaming,
		AutoRetry:              task.autoRetry,
		AddressRefreshRequired: task.addressRefreshRequired,
		RetryCount:             task.retryCount,
		ReplaceID:              task.replaceID,
		ReplaceTo:              task.replaceTo,
	}
	task.mu.Unlock()
	if err := writeResumeState(task.resumePath, record); err != nil {
		return fmt.Errorf("save download checkpoint: %w", err)
	}
	return nil
}

func (task *downloadTask) completedBytes() int64 {
	task.mu.Lock()
	defer task.mu.Unlock()
	var total int64
	for index, complete := range task.completed {
		if complete {
			total += task.chunkLength(int64(index))
		}
	}
	return total
}

func (task *downloadTask) removeResumeState() error {
	if task.resumePath == "" {
		return nil
	}
	if err := os.Remove(task.resumePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove download checkpoint: %w", err)
	}
	return nil
}
