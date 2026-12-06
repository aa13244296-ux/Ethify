package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTorrentManagerDiscardOptionallyDeletesDataFiles(t *testing.T) {
	for _, deleteFiles := range []bool{false, true} {
		t.Run(map[bool]string{false: "keep data", true: "delete data"}[deleteFiles], func(t *testing.T) {
			root := t.TempDir()
			manager := NewTorrentManager(root)
			t.Cleanup(func() {
				if err := manager.Close(); err != nil {
					t.Errorf("close torrent manager: %v", err)
				}
			})

			id := "delete-data-test"
			name := "release"
			dataPath := filepath.Join(root, name)
			if err := os.MkdirAll(dataPath, 0700); err != nil {
				t.Fatal(err)
			}
			filePath := filepath.Join(dataPath, "payload.bin")
			if err := os.WriteFile(filePath, []byte("torrent data"), 0600); err != nil {
				t.Fatal(err)
			}
			task := &torrentTask{
				id:           id,
				name:         name,
				state:        "paused",
				source:       "magnet:?xt=urn:btih:0123456789012345678901234567890123456789",
				outputDir:    root,
				resumePath:   filepath.Join(manager.resumeDir, id+".json"),
				metainfoPath: filepath.Join(manager.resumeDir, id+".torrent"),
			}
			if err := task.persistRecord(); err != nil {
				t.Fatalf("persist torrent resume record: %v", err)
			}
			manager.tasks[id] = task

			if err := manager.Discard(id, deleteFiles); err != nil {
				t.Fatalf("discard torrent: %v", err)
			}
			_, err := os.Stat(dataPath)
			if deleteFiles && !os.IsNotExist(err) {
				t.Fatalf("torrent data remains after delete request, stat error = %v", err)
			}
			if !deleteFiles && err != nil {
				t.Fatalf("torrent data should be preserved, stat error = %v", err)
			}
		})
	}
}

func TestTorrentManagerDeleteFilesRejectsUnsafeSavedName(t *testing.T) {
	root := t.TempDir()
	manager := NewTorrentManager(root)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close torrent manager: %v", err)
		}
	})
	id := "unsafe-delete-name"
	task := &torrentTask{
		id:           id,
		name:         "..",
		state:        "paused",
		source:       "magnet:?xt=urn:btih:0123456789012345678901234567890123456789",
		outputDir:    root,
		resumePath:   filepath.Join(manager.resumeDir, id+".json"),
		metainfoPath: filepath.Join(manager.resumeDir, id+".torrent"),
	}
	if err := task.persistRecord(); err != nil {
		t.Fatalf("persist torrent resume record: %v", err)
	}
	manager.tasks[id] = task

	if err := manager.Discard(id, true); err == nil {
		t.Fatal("delete request with unsafe torrent name unexpectedly succeeded")
	}
	if _, err := os.Stat(task.resumePath); err != nil {
		t.Fatalf("failed deletion should retain resume state, stat error = %v", err)
	}
	if task.state != "paused" {
		t.Fatalf("torrent state after rejected delete = %q, want paused", task.state)
	}
}

func TestTorrentManagerValidatesSourceAndNetworkCount(t *testing.T) {
	manager := NewTorrentManager(t.TempDir())
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close torrent manager: %v", err)
		}
	})
	if _, err := manager.Start(context.Background(), "file:///private/file.torrent", []int{1, 2}); err == nil {
		t.Fatal("local file URL unexpectedly accepted")
	}
	if _, err := manager.Start(context.Background(), "magnet:?xt=urn:btih:example", nil); err == nil || !strings.Contains(err.Error(), "at least one active network") {
		t.Fatalf("empty-network torrent error = %v, want at-least-one-network error", err)
	}
	if _, err := resolveTorrentNetworks([]int{1, 1}); err == nil || !strings.Contains(err.Error(), "selected more than once") {
		t.Fatalf("duplicate-network error = %v, want duplicate-selection error", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("close torrent manager: %v", err)
	}
	if _, err := manager.Start(context.Background(), "magnet:?xt=urn:btih:example", []int{1, 2}); err == nil || !strings.Contains(err.Error(), "manager is closed") {
		t.Fatalf("closed manager error = %v, want closed-manager error", err)
	}
}

func TestTorrentManagerFindDuplicatesByNormalizedURLOrFilename(t *testing.T) {
	now := time.Now()
	infoHashes := torrentInfoHashesFromInfoBytes([]byte("d4:infod4:name4:testee"))
	manager := &TorrentManager{tasks: map[string]*torrentTask{
		"existing": {
			id: "existing", name: "shared-release", source: "MAGNET:?tr=udp%3A%2F%2Ftracker.example&xt=urn%3Abtih%3Aabc",
			outputDir: t.TempDir(), state: "paused", addedAt: now, infoHashes: infoHashes,
		},
	}}

	matches := manager.FindDuplicates(
		"magnet:?xt=urn%3Abtih%3Aabc&tr=udp%3A%2F%2Ftracker.example",
		"another-name",
		"",
	)
	if len(matches) != 1 || matches[0].ID != "existing" {
		t.Fatalf("normalized URL matches = %+v, want existing torrent", matches)
	}

	matches = manager.FindDuplicates("magnet:?xt=urn:btih:different", "shared-release", "")
	if len(matches) != 1 || matches[0].ID != "existing" {
		t.Fatalf("same-name matches = %+v, want existing torrent", matches)
	}

	matches = manager.FindDuplicates("magnet:?xt="+url.QueryEscape("urn:btih:"+strings.TrimPrefix(infoHashes[0], "btih:")), "different-name", "")
	if len(matches) != 1 || matches[0].ID != "existing" || matches[0].MatchReason != transferMatchTorrentHash {
		t.Fatalf("info-hash matches = %+v, want existing torrent matched by info hash", matches)
	}
	matches = manager.FindDuplicates("magnet:?xt=urn:btih:1111111111111111111111111111111111111111", "shared-release", "")
	if len(matches) != 0 {
		t.Fatalf("different info hash with generic same filename matched existing torrent: %+v", matches)
	}
}

func TestAddTorrentSourceForwardsBrowserHeaders(t *testing.T) {
	loopbackIndex := testLoopbackInterfaceIndex(t)
	var validHeaders bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		validHeaders = r.Header.Get("Cookie") == "session=valid" &&
			r.Header.Get("Referer") == "https://example.test/page" &&
			r.Header.Get("Authorization") == "Bearer short-lived-token" &&
			r.Header.Get("User-Agent") == "Splixo browser test"
		if !validHeaders {
			http.Error(w, "missing browser headers", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("not torrent metadata"))
	}))
	defer server.Close()
	headers, err := validateDownloadHeaders(map[string]string{
		"Cookie":        "session=valid",
		"Referer":       "https://example.test/page",
		"Authorization": "Bearer short-lived-token",
		"User-Agent":    "Splixo browser test",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = addTorrentSource(context.Background(), nil, server.URL+"/protected.torrent",
		DownloadNetwork{InterfaceIndex: loopbackIndex, Name: "loopback", Address: "127.0.0.1"}, headers)
	if !validHeaders {
		t.Fatal("torrent metadata request omitted or altered browser headers")
	}
	if err == nil || !strings.Contains(err.Error(), "parse torrent metadata") {
		t.Fatalf("addTorrentSource error = %v, want metadata parse error after authenticated fetch", err)
	}
}

func TestTorrentManagerRestoresPausedTaskAndDiscardsResumeData(t *testing.T) {
	directory := t.TempDir()
	manager := NewTorrentManager(directory)
	id := "resume-test"
	headers, err := validateDownloadHeaders(map[string]string{
		"Authorization": "Bearer resume-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	task := &torrentTask{
		id:           id,
		name:         "Saved torrent",
		source:       "magnet:?xt=urn:btih:0123456789012345678901234567890123456789",
		resumePath:   filepath.Join(manager.resumeDir, id+".json"),
		metainfoPath: filepath.Join(manager.resumeDir, id+".torrent"),
		headers:      headers,
	}
	if err := task.persistRecord(); err != nil {
		t.Fatalf("persist torrent resume record: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("close initial manager: %v", err)
	}

	manager = NewTorrentManager(directory)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close recovered manager: %v", err)
		}
	})
	snapshots := manager.List()
	if len(snapshots) != 1 || snapshots[0].ID != id || snapshots[0].State != "paused" || !snapshots[0].CanResume {
		t.Fatalf("recovered torrents = %+v, want paused resumable torrent", snapshots)
	}
	if manager.tasks[id].headers.Get("Authorization") != "Bearer resume-token" {
		t.Fatal("torrent resume did not restore the forwarded Authorization header")
	}
	if err := manager.Discard(id); err != nil {
		t.Fatalf("discard recovered torrent: %v", err)
	}
	if _, err := os.Stat(task.resumePath); !os.IsNotExist(err) {
		t.Fatalf("torrent resume record still exists, stat error = %v", err)
	}
	snapshots = manager.List()
	if snapshots[0].State != "cancelled" || snapshots[0].CanResume {
		t.Fatalf("discarded torrent state = %+v, want cancelled and not resumable", snapshots[0])
	}
}
