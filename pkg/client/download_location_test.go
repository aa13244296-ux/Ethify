package client

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDownloadLocationHandlerPersistsConfiguredDirectory(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "user_config.json")
	store := NewConfigStore(configPath)
	torrentManager := NewTorrentManager(filepath.Join(t.TempDir(), "initial-torrents"))
	defer func() {
		if err := torrentManager.Close(); err != nil {
			t.Errorf("close torrent manager: %v", err)
		}
	}()
	resumeDirectory := torrentManager.resumeDir
	server := &UIServer{configStore: store, torrents: torrentManager}
	directory := filepath.Join(t.TempDir(), "custom-downloads")

	request := httptest.NewRequest(http.MethodPost, "/api/download-location", jsonBody(t, map[string]string{
		"directory": directory,
	}))
	response := httptest.NewRecorder()
	server.handleDownloadLocation(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("POST status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}

	var result map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if result["directory"] != directory {
		t.Fatalf("response directory = %q, want %q", result["directory"], directory)
	}
	if got := server.downloadLocation(); got != directory {
		t.Fatalf("downloadLocation() = %q, want %q", got, directory)
	}
	if got := torrentManager.outputDir; got != directory {
		t.Fatalf("torrent output directory = %q, want %q", got, directory)
	}
	if torrentManager.resumeDir != resumeDirectory {
		t.Fatalf("changing output directory changed resume directory from %q to %q", resumeDirectory, torrentManager.resumeDir)
	}
	if info, err := os.Stat(directory); err != nil || !info.IsDir() {
		t.Fatalf("configured download directory was not created: info=%v err=%v", info, err)
	}

	reloaded := NewConfigStore(configPath)
	if got := reloaded.Get().DownloadDirectory; got != directory {
		t.Fatalf("persisted directory = %q, want %q", got, directory)
	}

	getRequest := httptest.NewRequest(http.MethodGet, "/api/download-location", nil)
	getResponse := httptest.NewRecorder()
	server.handleDownloadLocation(getResponse, getRequest)
	if getResponse.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want %d", getResponse.Code, http.StatusOK)
	}
	result = nil
	if err := json.Unmarshal(getResponse.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode GET response: %v", err)
	}
	if result["directory"] != directory {
		t.Fatalf("GET directory = %q, want %q", result["directory"], directory)
	}
}

func TestSetDownloadDirectoryRejectsRelativePath(t *testing.T) {
	store := NewConfigStore(filepath.Join(t.TempDir(), "user_config.json"))
	if err := store.SetDownloadDirectory("relative-downloads"); err == nil {
		t.Fatal("SetDownloadDirectory accepted a relative path")
	}
	if got := store.Get().DownloadDirectory; got != "" {
		t.Fatalf("invalid path changed configuration to %q", got)
	}
}

func jsonBody(t *testing.T, value any) *bytes.Reader {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return bytes.NewReader(data)
}
