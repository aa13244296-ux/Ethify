package client

import (
	"testing"
	"time"
)

func TestDownloadManagerFindDuplicatesByURLOrFileIdentity(t *testing.T) {
	newTask := func(id, name, source string, size int64, addedAt time.Time) *downloadTask {
		return &downloadTask{
			id:      id,
			name:    name,
			target:  source,
			size:    size,
			state:   "paused",
			addedAt: addedAt,
		}
	}
	now := time.Now()
	manager := &DownloadManager{tasks: map[string]*downloadTask{
		"same-url":       newTask("same-url", "old-name.zip", "https://EXAMPLE.com/archive.zip?token=old#fragment", 100, now.Add(-time.Minute)),
		"same-file":      newTask("same-file", "archive.zip", "https://mirror.example/archive.zip?token=new", 100, now),
		"different-size": newTask("different-size", "archive.zip", "https://mirror.example/archive.zip", 101, now.Add(time.Minute)),
		"different-file": newTask("different-file", "other.zip", "https://other.example/other.zip", 100, now.Add(2*time.Minute)),
	}}

	duplicates := manager.FindDuplicates("https://example.com/archive.zip?token=old#new-fragment", "archive.zip", 100)
	if len(duplicates) != 2 {
		t.Fatalf("FindDuplicates() returned %d entries; want 2: %+v", len(duplicates), duplicates)
	}
	if duplicates[0].ID != "same-file" || duplicates[1].ID != "same-url" {
		t.Fatalf("duplicate IDs = [%s, %s]; want newest-first [same-file, same-url]", duplicates[0].ID, duplicates[1].ID)
	}
}

func TestDownloadManagerFindDuplicatesRequiresKnownSizeForFilenameMatch(t *testing.T) {
	manager := &DownloadManager{tasks: map[string]*downloadTask{
		"existing": {
			id:     "existing",
			name:   "archive.zip",
			target: "https://example.com/old-address.zip",
			size:   100,
			state:  "completed",
		},
	}}

	if duplicates := manager.FindDuplicates("https://example.com/new-address.zip", "archive.zip", 0); len(duplicates) != 0 {
		t.Fatalf("unknown-size filename match returned duplicates: %+v", duplicates)
	}
	if duplicates := manager.FindDuplicates("https://example.com/old-address.zip#download", "renamed.zip", 0); len(duplicates) != 1 {
		t.Fatalf("same URL returned %d duplicates; want 1", len(duplicates))
	}
}
