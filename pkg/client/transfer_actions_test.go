package client

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDownloadManagerMovePreservesPartialResumeData(t *testing.T) {
	root := t.TempDir()
	manager := NewDownloadManager(root)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})

	id := "0123456789abcdef"
	name := "movie.bin"
	oldPath := filepath.Join(root, name)
	partPath := oldPath + "." + id + ".part"
	if err := os.WriteFile(partPath, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	task := &downloadTask{
		id:         id,
		name:       name,
		state:      "paused",
		size:       7,
		partPath:   partPath,
		final:      oldPath,
		target:     "https://example.test/movie.bin",
		resumePath: filepath.Join(manager.resumeDir, id+".json"),
		chunkSize:  7,
		completed:  []bool{true},
	}
	if err := task.persistResumeState(); err != nil {
		t.Fatal(err)
	}
	manager.tasks[id] = task
	manager.reserved[oldPath] = struct{}{}

	destination := filepath.Join(root, "moved")
	snapshot, err := manager.Move(id, destination)
	if err != nil {
		t.Fatalf("move paused download: %v", err)
	}
	expectedPath := filepath.Join(destination, name)
	if snapshot.Location != expectedPath {
		t.Fatalf("location = %q, want %q", snapshot.Location, expectedPath)
	}
	if _, err := os.Stat(expectedPath + "." + id + ".part"); err != nil {
		t.Fatalf("moved partial file is missing: %v", err)
	}
	var record downloadResumeRecord
	if err := readResumeState(task.resumePath, &record); err != nil {
		t.Fatalf("read moved resume record: %v", err)
	}
	if record.TargetPath != expectedPath {
		t.Fatalf("saved target path = %q, want %q", record.TargetPath, expectedPath)
	}

	restarted := NewDownloadManager(root)
	t.Cleanup(func() {
		if err := restarted.Close(); err != nil {
			t.Errorf("close restarted download manager: %v", err)
		}
	})
	restored, ok := restarted.tasks[id]
	if !ok {
		t.Fatal("moved paused download was not restored")
	}
	if got := restored.snapshot().Location; got != expectedPath {
		t.Fatalf("restored location = %q, want %q", got, expectedPath)
	}
}

func TestDownloadManagerDiscardOptionallyDeletesCompletedFile(t *testing.T) {
	for _, deleteFiles := range []bool{false, true} {
		t.Run(map[bool]string{false: "keep completed file", true: "delete completed file"}[deleteFiles], func(t *testing.T) {
			root := t.TempDir()
			manager := NewDownloadManager(root)
			t.Cleanup(func() {
				if err := manager.Close(); err != nil {
					t.Errorf("close download manager: %v", err)
				}
			})

			id := "0123456789abcdef"
			finalPath := filepath.Join(root, "completed.bin")
			partPath := finalPath + "." + id + ".part"
			resumePath := filepath.Join(manager.resumeDir, id+".json")
			for path, content := range map[string]string{
				finalPath: "completed data",
				partPath:  "partial data",
			} {
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			task := &downloadTask{
				id:         id,
				name:       filepath.Base(finalPath),
				state:      "completed",
				final:      finalPath,
				partPath:   partPath,
				resumePath: resumePath,
			}
			manager.reserved[finalPath] = struct{}{}
			if err := writeResumeState(resumePath, map[string]string{"id": id}); err != nil {
				t.Fatal(err)
			}
			manager.tasks[id] = task

			if err := manager.Discard(id, deleteFiles); err != nil {
				t.Fatalf("discard download: %v", err)
			}
			_, err := os.Stat(finalPath)
			if deleteFiles && !os.IsNotExist(err) {
				t.Fatalf("completed file remains after delete request, stat error = %v", err)
			}
			if !deleteFiles && err != nil {
				t.Fatalf("completed file should be preserved, stat error = %v", err)
			}
			for _, path := range []string{partPath, resumePath} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("discarded file %q still exists, stat error = %v", path, err)
				}
			}
		})
	}
}

func TestDownloadManagerDiscardClosesPausedPartialFileBeforeRemoving(t *testing.T) {
	root := t.TempDir()
	manager := NewDownloadManager(root)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})

	id := "0123456789abcdef"
	finalPath := filepath.Join(root, "paused.bin")
	partPath := finalPath + "." + id + ".part"
	resumePath := filepath.Join(manager.resumeDir, id+".json")
	if err := os.WriteFile(partPath, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	partFile, err := os.OpenFile(partPath, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	task := &downloadTask{
		id:         id,
		name:       filepath.Base(finalPath),
		state:      "paused",
		file:       partFile,
		partPath:   partPath,
		final:      finalPath,
		resumePath: resumePath,
	}
	if err := writeResumeState(resumePath, map[string]string{"id": id}); err != nil {
		_ = partFile.Close()
		t.Fatal(err)
	}
	manager.tasks[id] = task
	manager.reserved[finalPath] = struct{}{}

	if err := manager.Discard(id); err != nil {
		t.Fatalf("discard paused download with an open partial file: %v", err)
	}
	if _, err := partFile.Stat(); err == nil {
		t.Fatal("partial file handle remains open after discard")
	}
	for _, path := range []string{partPath, resumePath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("discarded file %q still exists, stat error = %v", path, err)
		}
	}
	if _, ok := manager.tasks[id]; ok {
		t.Fatal("discarded download remains in the manager")
	}
}

func TestTorrentManagerMovePausedDataAndPersistLocation(t *testing.T) {
	root := t.TempDir()
	manager := NewTorrentManager(root)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close torrent manager: %v", err)
		}
	})

	id := "torrent-move-test"
	name := "release"
	oldDataPath := filepath.Join(root, name)
	if err := os.MkdirAll(oldDataPath, 0755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(oldDataPath, "file.bin"), []byte("torrent data"), 0644); err != nil {
		t.Fatal(err)
	}
	task := &torrentTask{
		id:         id,
		name:       name,
		state:      "paused",
		source:     "magnet:?xt=urn:btih:0123456789012345678901234567890123456789",
		outputDir:  root,
		resumePath: filepath.Join(manager.resumeDir, id+".json"),
	}
	manager.tasks[id] = task

	destination := filepath.Join(root, "new-location")
	snapshot, err := manager.Move(id, destination)
	if err != nil {
		t.Fatalf("move paused torrent: %v", err)
	}
	expectedPath := filepath.Join(destination, name)
	if snapshot.Location != expectedPath {
		t.Fatalf("location = %q, want %q", snapshot.Location, expectedPath)
	}
	if _, err := os.Stat(filepath.Join(expectedPath, "file.bin")); err != nil {
		t.Fatalf("moved torrent data is missing: %v", err)
	}
	var record torrentResumeRecord
	if err := readResumeState(task.resumePath, &record); err != nil {
		t.Fatalf("read moved torrent resume record: %v", err)
	}
	if record.OutputDir != destination {
		t.Fatalf("saved output directory = %q, want %q", record.OutputDir, destination)
	}

	restarted := NewTorrentManager(root)
	t.Cleanup(func() {
		if err := restarted.Close(); err != nil {
			t.Errorf("close restarted torrent manager: %v", err)
		}
	})
	restored, ok := restarted.tasks[id]
	if !ok {
		t.Fatal("moved paused torrent was not restored")
	}
	if got := restored.snapshot().Location; got != expectedPath {
		t.Fatalf("restored location = %q, want %q", got, expectedPath)
	}
}

func TestTorrentDataPathRejectsUnsafeNames(t *testing.T) {
	for _, name := range []string{"../outside", `..\outside`, `C:\outside`, ""} {
		if path, err := torrentDataPath(t.TempDir(), name); err == nil {
			t.Errorf("torrentDataPath(%q) = %q, want an error", name, path)
		}
	}
}
