package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestDialBoundWithAccessFallbackNeverUnbinds(t *testing.T) {
	for _, testErr := range []error{
		syscall.Errno(10013),
		errors.New("An attempt was made to access a socket in a way forbidden by its access permissions."),
	} {
		fallbackCalled := false
		conn, err := dialBoundWithAccessFallback(
			context.Background(),
			"tcp4",
			"example.test:443",
			func(context.Context, string, string) (net.Conn, error) {
				return nil, testErr
			},
			func(context.Context, string, string) (net.Conn, error) {
				fallbackCalled = true
				left, _ := net.Pipe()
				return left, nil
			},
		)
		if conn != nil {
			_ = conn.Close()
			t.Fatal("unexpected connection after binding failed")
		}
		if !errors.Is(err, testErr) {
			t.Fatalf("bound dial error = %v, want %v", err, testErr)
		}
		if fallbackCalled {
			t.Fatal("adapter-bound dial fell back to an unbound socket")
		}
	}
}

func TestDialBoundWithAccessFallbackPreservesOtherErrors(t *testing.T) {
	wantErr := errors.New("connection refused")
	fallbackCalled := false
	_, err := dialBoundWithAccessFallback(
		context.Background(),
		"tcp4",
		"example.test:443",
		func(context.Context, string, string) (net.Conn, error) {
			return nil, wantErr
		},
		func(context.Context, string, string) (net.Conn, error) {
			fallbackCalled = true
			return nil, nil
		},
	)
	if !errors.Is(err, wantErr) {
		t.Fatalf("dial error = %v, want %v", err, wantErr)
	}
	if fallbackCalled {
		t.Fatal("fallback ran for a non-access error")
	}
}

func TestUserFacingDownloadError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "Windows access denied",
			err:  fmt.Errorf("dial tcp4 192.0.2.1:0->198.51.100.2:443: %w", syscall.Errno(10013)),
			want: "Blocked by Windows Firewall or security software. Use Options > Network / Diagnostics > Allow in Windows Firewall.",
		},
		{
			name: "socket permissions message",
			err:  errors.New("dial tcp4: access permissions"),
			want: "Blocked by Windows Firewall or security software. Use Options > Network / Diagnostics > Allow in Windows Firewall.",
		},
		{name: "unrelated error", err: errors.New("connection refused"), want: "connection refused"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := userFacingDownloadError(test.err); got != test.want {
				t.Fatalf("userFacingDownloadError() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestDownloadRangeFallsBackToAnotherAdapter(t *testing.T) {
	payload := []byte("ethifi-range-fallback-payload")
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "adapter unavailable", http.StatusServiceUnavailable)
	}))
	defer failing.Close()

	working := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload)
	}))
	defer working.Close()

	workingURL, err := url.Parse(working.URL)
	if err != nil {
		t.Fatal(err)
	}

	file, err := os.CreateTemp(t.TempDir(), "ethifi-fallback-*.part")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Errorf("close test file: %v", err)
		}
	})
	if err := file.Truncate(int64(len(payload))); err != nil {
		t.Fatal(err)
	}

	task := &downloadTask{
		ctx:       context.Background(),
		target:    workingURL.String(),
		size:      int64(len(payload)),
		file:      file,
		chunkSize: int64(len(payload)),
		completed: []bool{false},
	}
	routes := []downloadRangeRoute{
		{
			client: failing.Client(),
			meter: &downloadNetworkMeter{
				network: DownloadNetwork{InterfaceIndex: 6, Name: "Ethernet"},
			},
		},
		{
			client: working.Client(),
			meter: &downloadNetworkMeter{
				network: DownloadNetwork{InterfaceIndex: 14, Name: "Wi-Fi"},
			},
		},
	}
	if err := task.fetchRangeWithFallback(routes, 0, workingURL, 0, int64(len(payload)-1)); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, len(payload))
	if _, err := file.ReadAt(buffer, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buffer, payload) {
		t.Fatalf("fallback payload = %q, want %q", buffer, payload)
	}
}

func TestDownloadRangeRetriesTransientConnectionFailure(t *testing.T) {
	payload := []byte("ethifi-range-retry-payload")
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			connection, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack first range request: %v", err)
				return
			}
			_ = connection.Close()
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(t.TempDir(), "ethifi-retry-*.part")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Errorf("close test file: %v", err)
		}
	})
	if err := file.Truncate(int64(len(payload))); err != nil {
		t.Fatal(err)
	}
	task := &downloadTask{
		ctx:       context.Background(),
		size:      int64(len(payload)),
		file:      file,
		completed: []bool{false},
	}
	routes := []downloadRangeRoute{{
		client: server.Client(),
		meter: &downloadNetworkMeter{
			network: DownloadNetwork{InterfaceIndex: 6, Name: "Wi-Fi"},
		},
	}}

	if err := task.fetchRangeWithFallback(routes, 0, target, 0, int64(len(payload)-1)); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("range requests = %d, want one retry after transient failure", got)
	}
	buffer := make([]byte, len(payload))
	if _, err := file.ReadAt(buffer, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buffer, payload) {
		t.Fatalf("retried payload = %q, want %q", buffer, payload)
	}
}

func TestDownloadManagerAcceptsSingleAdapterForManagedDownloads(t *testing.T) {
	payload := []byte("single-adapter-download")
	loopbackIndex := testLoopbackInterfaceIndex(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bounds := strings.Split(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-")
		if len(bounds) != 2 {
			http.Error(w, "invalid range", http.StatusBadRequest)
			return
		}
		start, err := strconv.Atoi(bounds[0])
		if err != nil {
			http.Error(w, "invalid range start", http.StatusBadRequest)
			return
		}
		end, err := strconv.Atoi(bounds[1])
		if err != nil || start < 0 || end < start || end >= len(payload) {
			http.Error(w, "invalid range end", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer server.Close()

	target, err := url.Parse(server.URL + "/file.bin")
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(t.TempDir(), "Downloads")
	manager := NewDownloadManager(directory)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})
	if _, err := manager.startWithNetworks(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "loopback", Address: "127.0.0.1"},
	}); err != nil {
		t.Fatalf("start single-adapter download: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snapshots := manager.List()
		if len(snapshots) == 1 && snapshots[0].State == "completed" {
			actual, err := os.ReadFile(filepath.Join(directory, snapshots[0].Name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(actual, payload) {
				t.Fatalf("downloaded file = %q, want %q", actual, payload)
			}
			if info, err := os.Stat(directory); err != nil || !info.IsDir() {
				t.Fatalf("download directory was not created: info=%v err=%v", info, err)
			}
			return
		}
		if len(snapshots) == 1 && snapshots[0].State == "failed" {
			t.Fatalf("single-adapter download failed: %s", snapshots[0].Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("single-adapter download did not complete")
}

func TestDownloadManagerUsesConfiguredFilenameAndDirectory(t *testing.T) {
	payload := []byte("download-to-selected-folder")
	loopbackIndex := testLoopbackInterfaceIndex(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHeader := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		if rangeHeader == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			_, _ = w.Write(payload)
			return
		}
		bounds := strings.Split(rangeHeader, "-")
		start, startErr := strconv.Atoi(bounds[0])
		end, endErr := strconv.Atoi(bounds[1])
		if startErr != nil || endErr != nil || start < 0 || end < start || end >= len(payload) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer server.Close()

	target, err := url.Parse(server.URL + "/original.bin")
	if err != nil {
		t.Fatal(err)
	}
	defaultDirectory := filepath.Join(t.TempDir(), "default")
	selectedDirectory := filepath.Join(t.TempDir(), "selected", "Compressed")
	manager := NewDownloadManager(defaultDirectory)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})
	initial, err := manager.startWithNetworksAndHeadersAndOptions(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "loopback", Address: "127.0.0.1"},
	}, nil, DownloadStartOptions{
		Filename:        "renamed archive.zip",
		OutputDirectory: selectedDirectory,
	})
	if err != nil {
		t.Fatalf("start configured download: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snapshots := manager.List()
		if len(snapshots) == 1 && snapshots[0].State == "completed" {
			wantPath := filepath.Join(selectedDirectory, "renamed archive.zip")
			if snapshots[0].Name != "renamed archive.zip" || snapshots[0].Location != wantPath {
				t.Fatalf("download name/location = %q / %q, want %q / %q", snapshots[0].Name, snapshots[0].Location, "renamed archive.zip", wantPath)
			}
			actual, err := os.ReadFile(wantPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(actual, payload) {
				t.Fatalf("downloaded file = %q, want %q", actual, payload)
			}
			if _, err := os.Stat(filepath.Join(defaultDirectory, "renamed archive.zip")); !os.IsNotExist(err) {
				t.Fatalf("download unexpectedly appeared in the default folder: %v", err)
			}
			return
		}
		if len(snapshots) == 1 && snapshots[0].State == "failed" {
			t.Fatalf("configured download failed: %s", snapshots[0].Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("configured download did not complete; initial state %q", initial.State)
}

func TestNormalizeDownloadStartOptionsValidatesDestinationAndFilename(t *testing.T) {
	defaultDirectory := t.TempDir()
	options, err := normalizeDownloadStartOptions(DownloadStartOptions{}, defaultDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if options.OutputDirectory != defaultDirectory {
		t.Fatalf("default output directory = %q, want %q", options.OutputDirectory, defaultDirectory)
	}

	for _, invalid := range []DownloadStartOptions{
		{Filename: "file.bin", OutputDirectory: "relative-folder"},
		{Filename: "../outside.bin", OutputDirectory: defaultDirectory},
	} {
		if _, err := normalizeDownloadStartOptions(invalid, defaultDirectory); err == nil {
			t.Errorf("normalizeDownloadStartOptions(%+v) unexpectedly succeeded", invalid)
		}
	}
}

func TestDownloadManagerForwardsValidatedBrowserHeaders(t *testing.T) {
	payload := []byte("authenticated-browser-download")
	loopbackIndex := testLoopbackInterfaceIndex(t)
	var invalidHeader atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "session=valid" ||
			r.Header.Get("User-Agent") != "Splixo browser test" ||
			r.Header.Get("Authorization") != "Bearer short-lived-token" ||
			(r.URL.Path == "/redirect" && r.Header.Get("Referer") != "https://example.test/page") ||
			(r.URL.Path != "/redirect" && r.Referer() == "") {
			invalidHeader.Store(true)
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/protected.bin", http.StatusFound)
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="server-name.bin"`)
		rangeHeader := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		bounds := strings.Split(rangeHeader, "-")
		start, startErr := strconv.Atoi(bounds[0])
		end, endErr := strconv.Atoi(bounds[1])
		if startErr != nil || endErr != nil || start < 0 || end < start || end >= len(payload) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer server.Close()

	headers, err := validateDownloadHeaders(map[string]string{
		"cookie":        "session=valid",
		"user-agent":    "Splixo browser test",
		"referer":       "https://example.test/page",
		"authorization": "Bearer short-lived-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validateDownloadHeaders(map[string]string{"Authorization": "secret\r\nInjected: true"}); err == nil {
		t.Fatal("authorization header line break was accepted")
	}
	if _, err := validateDownloadHeaders(map[string]string{"Cookie": "x\r\nInjected: true"}); err == nil {
		t.Fatal("header line break was accepted")
	}
	if _, err := validateDownloadHeaders(map[string]string{"Cookie": "one", "cookie": "two"}); err == nil {
		t.Fatal("duplicate case-insensitive header was accepted")
	}

	target, err := url.Parse(server.URL + "/redirect")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	manager := NewDownloadManager(directory)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})
	initial, err := manager.startWithNetworksAndHeaders(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "loopback", Address: "127.0.0.1"},
	}, headers)
	if err != nil {
		t.Fatalf("start authenticated download: %v", err)
	}
	if initial.Name != "server-name.bin" {
		t.Fatalf("download name = %q, want Content-Disposition filename", initial.Name)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snapshots := manager.List()
		if len(snapshots) == 1 && snapshots[0].State == "completed" {
			actual, err := os.ReadFile(filepath.Join(directory, snapshots[0].Name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(actual, payload) {
				t.Fatalf("downloaded file = %q, want %q", actual, payload)
			}
			if invalidHeader.Load() {
				t.Fatal("a download request omitted or altered a browser header")
			}
			return
		}
		if len(snapshots) == 1 && snapshots[0].State == "failed" {
			t.Fatalf("authenticated download failed: %s", snapshots[0].Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("authenticated download did not complete; initial state %q", initial.State)
}

func TestDownloadManagerFallsBackToSingleAdapterGetOnRange416(t *testing.T) {
	payload := []byte("complete-download-without-range-support")
	loopbackIndex := testLoopbackInterfaceIndex(t)
	var rangeRequests, fullRequests int
	var requestsMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestsMu.Lock()
		if r.Header.Get("Range") != "" {
			rangeRequests++
			requestsMu.Unlock()
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		fullRequests++
		requestsMu.Unlock()
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	target, err := url.Parse(server.URL + "/unranged.bin")
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(t.TempDir(), "Downloads")
	manager := NewDownloadManager(directory)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})
	initial, err := manager.startWithNetworks(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "loopback", Address: "127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("start fallback download: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snapshots := manager.List()
		if len(snapshots) == 1 && snapshots[0].State == "completed" {
			actual, err := os.ReadFile(filepath.Join(directory, snapshots[0].Name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(actual, payload) {
				t.Fatalf("downloaded file = %q, want %q", actual, payload)
			}
			if snapshots[0].CanResume {
				t.Fatal("single-request fallback unexpectedly reports resumability")
			}
			requestsMu.Lock()
			defer requestsMu.Unlock()
			if rangeRequests != 1 || fullRequests != 1 {
				t.Fatalf("server saw %d range and %d full requests, want 1 each", rangeRequests, fullRequests)
			}
			return
		}
		if len(snapshots) == 1 && snapshots[0].State == "failed" {
			t.Fatalf("fallback download failed: %s", snapshots[0].Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("single-adapter fallback did not complete; initial state %q", initial.State)
}

func TestDownloadManagerFallsBackWhenAllAdaptersReturnRange416(t *testing.T) {
	payload := []byte("multi-adapter-range-fallback")
	loopbackIndex := testLoopbackInterfaceIndex(t)
	var rangeRequests, fullRequests int
	var requestsMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestsMu.Lock()
		if r.Header.Get("Range") != "" {
			rangeRequests++
			requestsMu.Unlock()
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		fullRequests++
		requestsMu.Unlock()
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	target, err := url.Parse(server.URL + "/unranged.bin")
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(t.TempDir(), "Downloads")
	manager := NewDownloadManager(directory)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})
	initial, err := manager.startWithNetworks(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "loopback A", Address: "127.0.0.1"},
		{InterfaceIndex: loopbackIndex, Name: "loopback B", Address: "127.0.0.2"},
	})
	if err != nil {
		t.Fatalf("start multi-adapter fallback download: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snapshots := manager.List()
		if len(snapshots) == 1 && snapshots[0].State == "completed" {
			actual, err := os.ReadFile(filepath.Join(directory, snapshots[0].Name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(actual, payload) {
				t.Fatalf("downloaded file = %q, want %q", actual, payload)
			}
			requestsMu.Lock()
			defer requestsMu.Unlock()
			if rangeRequests != 2 || fullRequests != 1 {
				t.Fatalf("server saw %d range and %d full requests, want 2 and 1", rangeRequests, fullRequests)
			}
			if len(snapshots[0].Networks) != 1 {
				t.Fatalf("fallback networks = %v, want one selected adapter", snapshots[0].Networks)
			}
			return
		}
		if len(snapshots) == 1 && snapshots[0].State == "failed" {
			t.Fatalf("multi-adapter fallback download failed: %s", snapshots[0].Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("multi-adapter fallback did not complete; initial state %q", initial.State)
}

func TestDownloadManagerRecoversWhenRangeGets416MidTransfer(t *testing.T) {
	payload := bytes.Repeat([]byte("recover-range-"), (maxDownloadChunkSize+128)/len("recover-range-")+1)
	payload = payload[:maxDownloadChunkSize+128]
	loopbackIndex := testLoopbackInterfaceIndex(t)
	var fullRequests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHeader := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		if rangeHeader == "" {
			fullRequests.Add(1)
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			_, _ = w.Write(payload)
			return
		}
		bounds := strings.Split(rangeHeader, "-")
		start, startErr := strconv.Atoi(bounds[0])
		end, endErr := strconv.Atoi(bounds[1])
		if startErr != nil || endErr != nil || start < 0 || end < start || end >= len(payload) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if start > 0 {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer server.Close()

	target, err := url.Parse(server.URL + "/range-drop.bin")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	manager := NewDownloadManager(directory)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})
	initial, err := manager.startWithNetworks(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "loopback", Address: "127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("start range-drop download: %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		snapshots := manager.List()
		if len(snapshots) == 1 && snapshots[0].State == "completed" {
			actual, err := os.ReadFile(filepath.Join(directory, snapshots[0].Name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(actual, payload) {
				t.Fatal("recovered file does not match server content")
			}
			if fullRequests.Load() != 1 {
				t.Fatalf("server received %d recovery streams, want 1", fullRequests.Load())
			}
			return
		}
		if len(snapshots) == 1 && snapshots[0].State == "failed" {
			t.Fatalf("range-drop recovery failed: %s; full streams %d", snapshots[0].Error, fullRequests.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("range-drop recovery did not complete; initial state %q", initial.State)
}

func TestDownloadManagerCombinesBoundInterfaces(t *testing.T) {
	payload := bytes.Repeat([]byte("ethifi-range-data-"), 16384)
	loopbackIndex := testLoopbackInterfaceIndex(t)
	var seen sync.Map
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err == nil {
			seen.Store(host, struct{}{})
		}
		rangeHeader := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		bounds := strings.Split(rangeHeader, "-")
		if len(bounds) != 2 {
			http.Error(w, "range required", http.StatusBadRequest)
			return
		}
		start, err := strconv.Atoi(bounds[0])
		if err != nil {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		end, err := strconv.Atoi(bounds[1])
		if err != nil || start < 0 || end < start || end >= len(payload) {
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer server.Close()

	target, err := url.Parse(server.URL + "/sample.bin")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	manager := NewDownloadManager(directory)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})
	initial, err := manager.startWithNetworks(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "Wi-Fi test", Address: "127.0.0.1"},
		{InterfaceIndex: loopbackIndex, Name: "Ethernet test", Address: "127.0.0.2"},
	})
	if err != nil {
		t.Fatalf("start combined download: %v", err)
	}

	var completed DownloadSnapshot
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		snapshots := manager.List()
		if len(snapshots) == 1 && snapshots[0].State == "completed" {
			completed = snapshots[0]
			break
		}
		if len(snapshots) == 1 && snapshots[0].State == "failed" {
			t.Fatalf("download failed: %s", snapshots[0].Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if completed.State != "completed" {
		t.Fatalf("download did not complete; initial state %q", initial.State)
	}

	actual, err := os.ReadFile(filepath.Join(directory, completed.Name))
	if err != nil {
		t.Fatalf("read completed file: %v", err)
	}
	if !bytes.Equal(actual, payload) {
		t.Fatal("downloaded file does not match server content")
	}
	seenCount := 0
	seen.Range(func(_, _ any) bool {
		seenCount++
		return true
	})
	if seenCount < 2 {
		t.Fatalf("server observed %d source addresses, want both bound interfaces", seenCount)
	}
	if completed.Downloaded != int64(len(payload)) || completed.Progress != 100 {
		t.Fatalf("download stats = %d bytes, %.1f%%; want %d bytes, 100%%", completed.Downloaded, completed.Progress, len(payload))
	}
}

func TestDownloadManagerRetriesStalledRangeOnAnotherAdapter(t *testing.T) {
	previousIdleTimeout := downloadReadIdleTimeout
	downloadReadIdleTimeout = 100 * time.Millisecond
	t.Cleanup(func() {
		downloadReadIdleTimeout = previousIdleTimeout
	})

	payload := bytes.Repeat([]byte("stalled-range-retry-"), 4096)
	var stalledRanges sync.Map
	var completedRanges sync.Map
	var stalledRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			http.Error(w, "invalid source address", http.StatusBadRequest)
			return
		}
		rangeHeader := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		bounds := strings.Split(rangeHeader, "-")
		if len(bounds) != 2 {
			http.Error(w, "range required", http.StatusBadRequest)
			return
		}
		start, err := strconv.Atoi(bounds[0])
		if err != nil {
			http.Error(w, "invalid range start", http.StatusBadRequest)
			return
		}
		end, err := strconv.Atoi(bounds[1])
		if err != nil || start < 0 || end < start || end >= len(payload) {
			http.Error(w, "invalid range end", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if start == 0 && end == 0 {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(payload)))
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[:1])
			return
		}

		key := fmt.Sprintf("%d-%d", start, end)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		if host == "127.0.0.1" {
			stalledRequests.Add(1)
			stalledRanges.Store(key, struct{}{})
			_, _ = w.Write(payload[start : start+1])
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			<-r.Context().Done()
			return
		}
		if host == "127.0.0.2" {
			completedRanges.Store(key, struct{}{})
		}
		_, _ = w.Write(payload[start : end+1])
	}))
	defer server.Close()

	target, err := url.Parse(server.URL + "/stalled.bin")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	manager := NewDownloadManager(directory)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})
	loopbackIndex := testLoopbackInterfaceIndex(t)
	initial, err := manager.startWithNetworks(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "Stalled adapter", Address: "127.0.0.1"},
		{InterfaceIndex: loopbackIndex, Name: "Available adapter", Address: "127.0.0.2"},
	})
	if err != nil {
		t.Fatalf("start download: %v", err)
	}
	waitForDownloadState(t, manager, initial.ID, "completed")

	if got := stalledRequests.Load(); got == 0 {
		t.Fatal("server did not observe a stalled range request")
	}
	reassigned := false
	stalledRanges.Range(func(key, _ any) bool {
		if _, ok := completedRanges.Load(key); ok {
			reassigned = true
			return false
		}
		return true
	})
	if !reassigned {
		t.Fatal("no stalled range was completed through the other adapter")
	}
	actual, err := os.ReadFile(filepath.Join(directory, initial.Name))
	if err != nil {
		t.Fatalf("read completed download: %v", err)
	}
	if !bytes.Equal(actual, payload) {
		t.Fatal("downloaded file does not match server content")
	}
}

func TestUsableDownloadAddressAcceptsPrivateAndLinkLocalIPv4(t *testing.T) {
	tests := []struct {
		address string
		want    bool
	}{
		{address: "192.168.1.20", want: true},
		{address: "10.0.0.12", want: true},
		{address: "169.254.1.4", want: true},
		{address: "127.0.0.1", want: false},
		{address: "0.0.0.0", want: false},
		{address: "224.0.0.1", want: false},
		{address: "255.255.255.255", want: false},
		{address: "2001:db8::1", want: false},
	}
	for _, test := range tests {
		t.Run(test.address, func(t *testing.T) {
			address, err := netip.ParseAddr(test.address)
			if err != nil {
				t.Fatal(err)
			}
			if got := isUsableDownloadAddress(address); got != test.want {
				t.Fatalf("isUsableDownloadAddress(%s) = %v, want %v", address, got, test.want)
			}
		})
	}
}

func TestListDownloadNetworksReturnsActiveIPv4Interfaces(t *testing.T) {
	networks, err := ListDownloadNetworks()
	if err != nil {
		t.Fatalf("list download networks: %v", err)
	}
	seen := make(map[int]struct{}, len(networks))
	for _, network := range networks {
		if network.InterfaceIndex <= 0 || network.Name == "" {
			t.Fatalf("network has no stable interface identity: %+v", network)
		}
		if _, exists := seen[network.InterfaceIndex]; exists {
			t.Fatalf("interface %d was listed more than once", network.InterfaceIndex)
		}
		seen[network.InterfaceIndex] = struct{}{}
		address, err := netip.ParseAddr(network.Address)
		if err != nil || !isUsableDownloadAddress(address) {
			t.Fatalf("network has unusable address %q: %v", network.Address, err)
		}
		iface, err := net.InterfaceByIndex(network.InterfaceIndex)
		if err != nil {
			t.Fatalf("interface %d disappeared during enumeration: %v", network.InterfaceIndex, err)
		}
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			t.Fatalf("reported interface is not active and non-loopback: %+v", iface)
		}
	}
}

func TestDownloadManagerFallsBackToSingleAdapterWithoutRangeSupport(t *testing.T) {
	loopbackIndex := testLoopbackInterfaceIndex(t)
	const contents = "not ranged"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, contents)
	}))
	defer server.Close()
	target, err := url.Parse(server.URL + "/sample.bin")
	if err != nil {
		t.Fatal(err)
	}

	manager := NewDownloadManager(t.TempDir())
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})
	snapshot, err := manager.startWithNetworks(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "Wi-Fi test", Address: "127.0.0.1"},
		{InterfaceIndex: loopbackIndex, Name: "Ethernet test", Address: "127.0.0.2"},
	})
	if err != nil {
		t.Fatalf("start download: %v", err)
	}
	manager.mu.RLock()
	streaming := manager.tasks[snapshot.ID].streaming
	manager.mu.RUnlock()
	if !streaming {
		t.Fatal("snapshot.Streaming = false, want single-adapter fallback")
	}
	waitForDownloadState(t, manager, snapshot.ID, "completed")
	got, err := os.ReadFile(filepath.Join(manager.outputDir, snapshot.Name))
	if err != nil {
		t.Fatalf("read completed download: %v", err)
	}
	if string(got) != contents {
		t.Fatalf("download contents = %q, want %q", got, contents)
	}
}

func TestSelectDownloadProbeAllowsUnknownSizeStreamFallback(t *testing.T) {
	probe, err := selectDownloadProbe([]downloadNetworkProbe{
		{
			network: DownloadNetwork{Name: "stream adapter"},
			probe:   downloadProbe{filename: "stream.bin"},
			err:     errDownloadRangeUnsupported,
		},
	})
	if err != nil {
		t.Fatalf("select non-range probe: %v", err)
	}
	if probe.supportsRange || probe.filename != "stream.bin" {
		t.Fatalf("selected probe = %+v, want unknown-size single-stream fallback", probe)
	}
}

func TestSingleAdapterFallbackResumesAfterRestart(t *testing.T) {
	payload := bytes.Repeat([]byte("resume-stream-"), 8192)
	loopbackIndex := testLoopbackInterfaceIndex(t)
	started := make(chan struct{}, 1)
	var pauseInitial atomic.Bool
	pauseInitial.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		if r.Header.Get("Range") != "" {
			_, _ = w.Write(payload)
			return
		}
		if pauseInitial.CompareAndSwap(true, false) {
			_, _ = w.Write(payload[:16*1024])
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			started <- struct{}{}
			<-r.Context().Done()
			return
		}
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	target, err := url.Parse(server.URL + "/stream-resume.bin")
	if err != nil {
		t.Fatal(err)
	}
	network := []DownloadNetwork{{InterfaceIndex: loopbackIndex, Name: "loopback", Address: "127.0.0.1"}}
	directory := t.TempDir()
	manager := NewDownloadManager(directory)
	created, err := manager.startWithNetworks(context.Background(), target, network)
	if err != nil {
		t.Fatalf("start fallback download: %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("single-adapter stream did not start")
	}
	if err := manager.Cancel(created.ID); err != nil {
		t.Fatalf("pause stream: %v", err)
	}
	waitForDownloadState(t, manager, created.ID, "paused")
	if err := manager.Close(); err != nil {
		t.Fatalf("close first manager: %v", err)
	}

	manager = NewDownloadManager(directory)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close resumed manager: %v", err)
		}
	})
	recovered := manager.List()
	if len(recovered) != 1 || recovered[0].ID != created.ID || !recovered[0].CanResume {
		t.Fatalf("recovered streaming downloads = %+v, want one resumable task", recovered)
	}
	if _, err := manager.resumeWithNetworks(context.Background(), created.ID, network); err != nil {
		t.Fatalf("resume streaming download: %v", err)
	}
	waitForDownloadState(t, manager, created.ID, "completed")
	actual, err := os.ReadFile(filepath.Join(directory, created.Name))
	if err != nil {
		t.Fatalf("read resumed stream: %v", err)
	}
	if !bytes.Equal(actual, payload) {
		t.Fatal("resumed streaming download does not match server content")
	}
}

func TestDownloadManagerSkipsUnreachableAdapterWhenAnotherProbeSucceeds(t *testing.T) {
	payload := []byte("working adapter")
	loopbackIndex := testLoopbackInterfaceIndex(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bounds := strings.Split(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-")
		if len(bounds) != 2 {
			http.Error(w, "invalid range", http.StatusBadRequest)
			return
		}
		start, err := strconv.Atoi(bounds[0])
		if err != nil {
			http.Error(w, "invalid range start", http.StatusBadRequest)
			return
		}
		end, err := strconv.Atoi(bounds[1])
		if err != nil || start < 0 || end < start || end >= len(payload) {
			http.Error(w, "invalid range end", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer server.Close()
	target, err := url.Parse(server.URL + "/fallback.bin")
	if err != nil {
		t.Fatal(err)
	}

	manager := NewDownloadManager(t.TempDir())
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close download manager: %v", err)
		}
	})
	snapshot, err := manager.startWithNetworks(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "unreachable adapter", Address: "192.0.2.1"},
		{InterfaceIndex: loopbackIndex, Name: "working adapter", Address: "127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("start download with one reachable adapter: %v", err)
	}
	waitForDownloadState(t, manager, snapshot.ID, "completed")
	manager.mu.RLock()
	task := manager.tasks[snapshot.ID]
	manager.mu.RUnlock()
	download := task.snapshot()
	if len(download.Networks) != 1 || download.Networks[0].Name != "working adapter" {
		t.Fatalf("download networks = %+v, want only working adapter", download.Networks)
	}
	actual, err := os.ReadFile(download.Location)
	if err != nil {
		t.Fatalf("read downloaded file: %v", err)
	}
	if !bytes.Equal(actual, payload) {
		t.Fatalf("downloaded file = %q, want %q", actual, payload)
	}
}

func TestDownloadCompletionReportsSHA256AndMatchesPayload(t *testing.T) {
	payload := []byte("splixo-integrity-test-payload")
	loopbackIndex := testLoopbackInterfaceIndex(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-0" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(payload)))
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[:1])
			return
		}
		rangeHeader := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		bounds := strings.Split(rangeHeader, "-")
		if len(bounds) != 2 {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		start, _ := strconv.Atoi(bounds[0])
		end, _ := strconv.Atoi(bounds[1])
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer server.Close()
	target, err := url.Parse(server.URL + "/hash.bin")
	if err != nil {
		t.Fatal(err)
	}
	manager := NewDownloadManager(t.TempDir())
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close hash download manager: %v", err)
		}
	})
	network := []DownloadNetwork{{InterfaceIndex: loopbackIndex, Name: "loopback", Address: "127.0.0.1"}}
	snapshot, err := manager.startWithNetworks(context.Background(), target, network)
	if err != nil {
		t.Fatal(err)
	}
	waitForDownloadState(t, manager, snapshot.ID, "completed")
	completed := manager.List()[0]
	sum := sha256.Sum256(payload)
	want := hex.EncodeToString(sum[:])
	if completed.SHA256 != want {
		t.Fatalf("reported SHA256 = %q, want %q", completed.SHA256, want)
	}
	actual, err := os.ReadFile(completed.Location)
	if err != nil {
		t.Fatal(err)
	}
	actualSum := sha256.Sum256(actual)
	if hex.EncodeToString(actualSum[:]) != want {
		t.Fatal("completed file hash does not match downloaded payload")
	}
}

func TestDownloadLinkCutPausesWithoutCorruptingFinalFile(t *testing.T) {
	payload := bytes.Repeat([]byte("link-cut-payload"), 4096)
	loopbackIndex := testLoopbackInterfaceIndex(t)
	requestStarted := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-0" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(payload)))
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[:1])
			return
		}
		select {
		case requestStarted <- struct{}{}:
		default:
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijacking unavailable", http.StatusInternalServerError)
			return
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	defer server.Close()
	target, err := url.Parse(server.URL + "/link-cut.bin")
	if err != nil {
		t.Fatal(err)
	}
	manager := NewDownloadManager(t.TempDir())
	t.Cleanup(func() { _ = manager.Close() })
	snapshot, err := manager.startWithNetworks(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "loopback", Address: "127.0.0.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-requestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("link-cut range request did not start")
	}
	deadline := time.Now().Add(10 * time.Second)
	var recovered *DownloadSnapshot
	for time.Now().Before(deadline) {
		for _, task := range manager.List() {
			if task.ID != snapshot.ID {
				continue
			}
			if task.State == "paused" || task.State == "failed" {
				copy := task
				recovered = &copy
			}
		}
		if recovered != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if recovered == nil {
		t.Fatal("link-cut download did not settle cleanly")
	}
	if !recovered.CanResume {
		t.Fatal("link-cut download should remain resumable")
	}
	if _, err := os.Stat(recovered.Location); err == nil {
		t.Fatal("completed destination should not exist after a link cut")
	}
}

func TestDownloadManagerCancelPreservesPartialFileForResume(t *testing.T) {
	loopbackIndex := testLoopbackInterfaceIndex(t)
	requestStarted := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-0" {
			w.Header().Set("Content-Range", "bytes 0-0/1048576")
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("x"))
			return
		}
		select {
		case requestStarted <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	target, err := url.Parse(server.URL + "/slow.bin")
	if err != nil {
		t.Fatal(err)
	}

	directory := t.TempDir()
	manager := NewDownloadManager(directory)
	download, err := manager.startWithNetworks(context.Background(), target, []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "Wi-Fi test", Address: "127.0.0.1"},
		{InterfaceIndex: loopbackIndex, Name: "Ethernet test", Address: "127.0.0.2"},
	})
	if err != nil {
		t.Fatalf("start download: %v", err)
	}
	select {
	case <-requestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("download workers did not start")
	}
	if err := manager.Cancel(download.ID); err != nil {
		t.Fatalf("cancel download: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snapshots := manager.List()
		if len(snapshots) == 1 && snapshots[0].State == "paused" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	snapshots := manager.List()
	if len(snapshots) != 1 || snapshots[0].State != "paused" || !snapshots[0].CanResume {
		t.Fatalf("download state = %v, want resumable pause", snapshots)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("saved resume files = %v, want partial file and checkpoint", entries)
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("close manager: %v", err)
	}
}

func TestDownloadManagerResumesAfterRestart(t *testing.T) {
	payload := bytes.Repeat([]byte("resume-after-restart-"), 16384)
	loopbackIndex := testLoopbackInterfaceIndex(t)
	requestStarted := make(chan struct{}, 1)
	var block sync.Mutex
	blockRequests := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-0" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(payload)))
			w.Header().Set("Content-Length", "1")
			w.Header().Set("ETag", `"stable-version"`)
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[:1])
			return
		}
		block.Lock()
		shouldBlock := blockRequests
		block.Unlock()
		if shouldBlock {
			select {
			case requestStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		rangeHeader := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		bounds := strings.Split(rangeHeader, "-")
		if len(bounds) != 2 {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		start, err := strconv.Atoi(bounds[0])
		if err != nil {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		end, err := strconv.Atoi(bounds[1])
		if err != nil || start < 0 || end < start || end >= len(payload) {
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.Header().Set("ETag", `"stable-version"`)
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer server.Close()
	target, err := url.Parse(server.URL + "/resume.bin")
	if err != nil {
		t.Fatal(err)
	}
	networks := []DownloadNetwork{
		{InterfaceIndex: loopbackIndex, Name: "Wi-Fi test", Address: "127.0.0.1"},
		{InterfaceIndex: loopbackIndex, Name: "Ethernet test", Address: "127.0.0.2"},
	}
	directory := t.TempDir()
	manager := NewDownloadManager(directory)
	created, err := manager.startWithNetworks(context.Background(), target, networks)
	if err != nil {
		t.Fatalf("start download: %v", err)
	}
	select {
	case <-requestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("download workers did not start")
	}
	if err := manager.Cancel(created.ID); err != nil {
		t.Fatalf("pause download: %v", err)
	}
	waitForDownloadState(t, manager, created.ID, "paused")
	if err := manager.Close(); err != nil {
		t.Fatalf("close first manager: %v", err)
	}

	manager = NewDownloadManager(directory)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close resumed manager: %v", err)
		}
	})
	recovered := manager.List()
	if len(recovered) != 1 || recovered[0].ID != created.ID || recovered[0].State != "paused" || !recovered[0].CanResume {
		t.Fatalf("recovered downloads = %+v, want original paused download", recovered)
	}
	block.Lock()
	blockRequests = false
	block.Unlock()
	if _, err := manager.resumeWithNetworks(context.Background(), created.ID, networks); err != nil {
		t.Fatalf("resume recovered download: %v", err)
	}
	waitForDownloadState(t, manager, created.ID, "completed")
	actual, err := os.ReadFile(filepath.Join(directory, created.Name))
	if err != nil {
		t.Fatalf("read resumed file: %v", err)
	}
	if !bytes.Equal(actual, payload) {
		t.Fatal("resumed file does not match server content")
	}
}

func waitForDownloadState(t *testing.T, manager *DownloadManager, id, state string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, snapshot := range manager.List() {
			if snapshot.ID != id {
				continue
			}
			if snapshot.State == "failed" {
				t.Fatalf("download failed while waiting for %s: %s", state, snapshot.Error)
			}
			if snapshot.State == state {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("download did not reach state %q", state)
}

func testLoopbackInterfaceIndex(t *testing.T) int {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatalf("list interfaces: %v", err)
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback != 0 {
			return iface.Index
		}
	}
	t.Skip("loopback interface is unavailable")
	return 0
}
