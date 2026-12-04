package client

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	downloadWorkersPerNetwork = 4
	downloadRangeRetries      = 2
	maxDownloadChunkSize      = 8 << 20
)

var errDownloadRangeUnsupported = errors.New("server stopped honoring byte-range requests")
var (
	downloadReadIdleTimeout = 30 * time.Second
	errDownloadReadIdle     = fmt.Errorf("download response stalled: %w", context.DeadlineExceeded)
)

func calculateDownloadSHA256(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

// DownloadNetwork identifies one active IPv4 interface that can be bound for
// an independent ranged HTTP request.
type DownloadNetwork struct {
	InterfaceIndex int    `json:"interfaceIndex"`
	Name           string `json:"name"`
	Address        string `json:"address"`
	MTU            int    `json:"mtu,omitempty"`
	subnet         netip.Prefix
}

type DownloadNetworkSnapshot struct {
	InterfaceIndex int    `json:"interfaceIndex"`
	Name           string `json:"name"`
	Address        string `json:"address"`
	Downloaded     int64  `json:"downloaded"`
	SpeedBps       int64  `json:"speedBps"`
}

type downloadProbe struct {
	size          int64
	filename      string
	etag          string
	lastModified  string
	supportsRange bool
}

type downloadNetworkProbe struct {
	network DownloadNetwork
	probe   downloadProbe
	err     error
}

type DownloadSnapshot struct {
	ID         string                    `json:"id"`
	Name       string                    `json:"name"`
	AddedAt    time.Time                 `json:"addedAt"`
	State      string                    `json:"state"`
	Source     string                    `json:"source"`
	Location   string                    `json:"location"`
	Size       int64                     `json:"size"`
	Downloaded int64                     `json:"downloaded"`
	SpeedBps   int64                     `json:"speedBps"`
	Progress   float64                   `json:"progress"`
	Error      string                    `json:"error,omitempty"`
	CanResume  bool                      `json:"canResume"`
	SHA256     string                    `json:"sha256,omitempty"`
	Networks   []DownloadNetworkSnapshot `json:"networks"`
}

type DownloadStartOptions struct {
	Filename        string
	OutputDirectory string
}

type downloadNetworkMeter struct {
	network    DownloadNetwork
	bytes      atomic.Int64
	last       int64
	lastSample time.Time
}

type downloadTask struct {
	mu         sync.Mutex
	id         string
	name       string
	addedAt    time.Time
	state      string
	size       int64
	err        string
	file       *os.File
	partPath   string
	final      string
	target     string
	etag       string
	modified   string
	headers    http.Header
	resumePath string
	streaming  bool
	ctx        context.Context
	cancel     context.CancelFunc
	rangeCtx   context.Context

	checkpointMu sync.Mutex
	completed    []bool
	nextChunk    atomic.Int64
	downloaded   atomic.Int64
	chunkSize    int64
	networks     []*downloadNetworkMeter

	lastSample time.Time
	lastBytes  int64
	speedBps   int64
	sha256     string
}

type DownloadManager struct {
	mu        sync.RWMutex
	tasks     map[string]*downloadTask
	reserved  map[string]struct{}
	outputDir string
	resumeDir string
	wg        sync.WaitGroup
	closed    bool
}

func NewDownloadManager(outputDir string) *DownloadManager {
	if outputDir == "" {
		outputDir = defaultDownloadDirectory()
	}
	guardFilesystemPath(outputDir)
	resumeDir := filepath.Join(resumeStateDirectory(outputDir), "downloads")
	guardFilesystemPath(resumeDir)
	manager := &DownloadManager{
		tasks:     make(map[string]*downloadTask),
		reserved:  make(map[string]struct{}),
		outputDir: outputDir,
		resumeDir: resumeDir,
	}
	if err := manager.restore(); err != nil {
		log.Printf("[Downloads] Resume recovery encountered errors: %v", err)
	}
	return manager
}

func (m *DownloadManager) autoResumePaused(ctx context.Context) {
	m.mu.RLock()
	ids := make([]string, 0, len(m.tasks))
	for id, task := range m.tasks {
		task.mu.Lock()
		paused := task.state == "paused" || task.state == "failed"
		task.mu.Unlock()
		if paused {
			ids = append(ids, id)
		}
	}
	m.mu.RUnlock()
	if len(ids) == 0 {
		return
	}
	networks, err := ListDownloadNetworks()
	if err != nil || len(networks) == 0 {
		log.Printf("[Downloads] Paused downloads remain paused because no active network is available")
		return
	}
	for _, id := range ids {
		if _, err := m.resumeWithNetworks(ctx, id, networks); err != nil {
			log.Printf("[Downloads] Could not auto-resume %s: %v", id, err)
		}
	}
}

// ListDownloadNetworks returns active interfaces with a usable IPv4 address.
// Windows download sockets are pinned by both source address and interface index.
func ListDownloadNetworks() ([]DownloadNetwork, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list network interfaces: %w", err)
	}
	eligible, err := eligibleDownloadInterfaceIndices()
	if err != nil {
		return nil, err
	}

	var networks []DownloadNetwork
	for _, iface := range interfaces {
		if iface.Index <= 0 || iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if eligible != nil {
			if _, ok := eligible[iface.Index]; !ok {
				continue
			}
		}
		if strings.Contains(strings.ToLower(iface.Name), "ethify") {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, raw := range addresses {
			var address netip.Addr
			var subnet netip.Prefix
			switch value := raw.(type) {
			case *net.IPNet:
				address, _ = netip.ParseAddr(value.IP.String())
				if value.Mask != nil {
					prefixLength, _ := value.Mask.Size()
					if prefixLength >= 0 && address.Is4() {
						subnet = netip.PrefixFrom(address, prefixLength).Masked()
					}
				}
			case *net.IPAddr:
				address, _ = netip.ParseAddr(value.IP.String())
			}
			if !isUsableDownloadAddress(address) {
				continue
			}
			networks = append(networks, DownloadNetwork{
				InterfaceIndex: iface.Index,
				Name:           iface.Name,
				Address:        address.String(),
				MTU:            iface.MTU,
				subnet:         subnet,
			})
			break
		}
	}
	sort.Slice(networks, func(i, j int) bool {
		return networks[i].InterfaceIndex < networks[j].InterfaceIndex
	})
	return networks, nil
}

func isUsableDownloadAddress(address netip.Addr) bool {
	return address.IsValid() && address.Is4() && !address.IsLoopback() &&
		(address.IsGlobalUnicast() || address.IsLinkLocalUnicast())
}

func (m *DownloadManager) Start(ctx context.Context, rawURL string, interfaceIndices []int) (DownloadSnapshot, error) {
	return m.StartWithHeaders(ctx, rawURL, interfaceIndices, nil)
}

func (m *DownloadManager) Probe(ctx context.Context, rawURL string, interfaceIndices []int) (downloadProbe, error) {
	parsed, err := url.ParseRequestURI(strings.TrimSpace(rawURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return downloadProbe{}, errors.New("enter a valid HTTP or HTTPS download URL")
	}
	if len(interfaceIndices) < 1 {
		return downloadProbe{}, errors.New("select at least one active network")
	}
	networks, err := resolveDownloadNetworks(interfaceIndices)
	if err != nil {
		return downloadProbe{}, err
	}
	results := probeDownloadNetworks(ctx, parsed, networks, nil)
	return selectDownloadProbe(results)
}

func selectDownloadProbe(results []downloadNetworkProbe) (downloadProbe, error) {
	var fallback *downloadProbe
	var probeErrors []error
	for _, result := range results {
		if result.err == nil {
			if result.probe.supportsRange {
				return result.probe, nil
			}
			if fallback == nil {
				fallback = &result.probe
			}
			continue
		}
		if errors.Is(result.err, errDownloadRangeUnsupported) {
			if fallback == nil {
				fallback = &result.probe
			}
			continue
		}
		probeErrors = append(probeErrors, fmt.Errorf("%s: %w", result.network.Name, result.err))
	}
	if fallback != nil {
		return *fallback, nil
	}
	if len(probeErrors) == 0 {
		return downloadProbe{}, errors.New("no selected adapter supports a usable HTTP download response")
	}
	return downloadProbe{}, fmt.Errorf("no selected adapter could probe this download: %w", errors.Join(probeErrors...))
}

func (m *DownloadManager) StartWithHeaders(ctx context.Context, rawURL string, interfaceIndices []int, rawHeaders map[string]string) (DownloadSnapshot, error) {
	return m.StartWithOptions(ctx, rawURL, interfaceIndices, rawHeaders, DownloadStartOptions{})
}

func (m *DownloadManager) StartWithOptions(ctx context.Context, rawURL string, interfaceIndices []int, rawHeaders map[string]string, options DownloadStartOptions) (DownloadSnapshot, error) {
	m.mu.RLock()
	closed := m.closed
	m.mu.RUnlock()
	if closed {
		return DownloadSnapshot{}, errors.New("download manager is closed")
	}
	parsed, err := url.ParseRequestURI(strings.TrimSpace(rawURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return DownloadSnapshot{}, errors.New("enter a valid HTTP or HTTPS download URL")
	}
	if len(interfaceIndices) < 1 {
		return DownloadSnapshot{}, errors.New("select at least one active network")
	}
	headers, err := validateDownloadHeaders(rawHeaders)
	if err != nil {
		return DownloadSnapshot{}, err
	}

	available, err := ListDownloadNetworks()
	if err != nil {
		return DownloadSnapshot{}, err
	}
	wanted := make(map[int]struct{}, len(interfaceIndices))
	for _, index := range interfaceIndices {
		if _, exists := wanted[index]; exists {
			return DownloadSnapshot{}, fmt.Errorf("network interface %d is selected more than once", index)
		}
		wanted[index] = struct{}{}
	}
	var selected []DownloadNetwork
	seenAddresses := make(map[string]struct{}, len(interfaceIndices))
	for _, network := range available {
		if _, ok := wanted[network.InterfaceIndex]; ok {
			if _, duplicate := seenAddresses[network.Address]; duplicate {
				return DownloadSnapshot{}, errors.New("selected adapters have the same IPv4 address")
			}
			seenAddresses[network.Address] = struct{}{}
			selected = append(selected, network)
			delete(wanted, network.InterfaceIndex)
		}
	}
	if len(wanted) != 0 {
		return DownloadSnapshot{}, errors.New("one or more selected networks are no longer active")
	}
	return m.startWithNetworksAndHeadersAndOptions(ctx, parsed, selected, headers, options)
}

func (m *DownloadManager) StartPaused(ctx context.Context, rawURL string, interfaceIndices []int, rawHeaders map[string]string) (DownloadSnapshot, error) {
	return m.StartPausedWithOptions(ctx, rawURL, interfaceIndices, rawHeaders, DownloadStartOptions{})
}

func (m *DownloadManager) StartPausedWithOptions(ctx context.Context, rawURL string, interfaceIndices []int, rawHeaders map[string]string, options DownloadStartOptions) (DownloadSnapshot, error) {
	snapshot, err := m.StartWithOptions(ctx, rawURL, interfaceIndices, rawHeaders, options)
	if err != nil {
		return snapshot, err
	}
	if err := m.Cancel(snapshot.ID); err != nil {
		return DownloadSnapshot{}, err
	}
	for _, task := range m.List() {
		if task.ID == snapshot.ID {
			return task, nil
		}
	}
	return snapshot, nil
}

func (m *DownloadManager) startWithNetworks(ctx context.Context, target *url.URL, networks []DownloadNetwork) (DownloadSnapshot, error) {
	return m.startWithNetworksAndHeaders(ctx, target, networks, nil)
}

func (m *DownloadManager) startWithNetworksAndHeaders(ctx context.Context, target *url.URL, networks []DownloadNetwork, headers http.Header) (DownloadSnapshot, error) {
	return m.startWithNetworksAndHeadersAndOptions(ctx, target, networks, headers, DownloadStartOptions{})
}

func (m *DownloadManager) startWithNetworksAndHeadersAndOptions(ctx context.Context, target *url.URL, networks []DownloadNetwork, headers http.Header, options DownloadStartOptions) (DownloadSnapshot, error) {
	var err error
	options, err = normalizeDownloadStartOptions(options, m.outputDir)
	if err != nil {
		return DownloadSnapshot{}, err
	}
	if len(networks) < 1 {
		return DownloadSnapshot{}, errors.New("at least one active network is required")
	}
	seenAddresses := make(map[string]struct{}, len(networks))
	for _, network := range networks {
		address, err := netip.ParseAddr(network.Address)
		if err != nil || !address.Is4() || address.IsUnspecified() {
			return DownloadSnapshot{}, fmt.Errorf("network %q has no usable IPv4 address", network.Name)
		}
		if _, duplicate := seenAddresses[address.String()]; duplicate {
			return DownloadSnapshot{}, errors.New("selected adapters have the same IPv4 address")
		}
		seenAddresses[address.String()] = struct{}{}
	}

	rangedNetworks := make([]DownloadNetwork, 0, len(networks))
	rangedResults := make([]downloadNetworkProbe, 0, len(networks))
	streamNetworks := make([]downloadNetworkProbe, 0, len(networks))
	var probeErrors []error
	for _, result := range probeDownloadNetworks(ctx, target, networks, headers) {
		if errors.Is(result.err, errDownloadRangeUnsupported) {
			streamNetworks = append(streamNetworks, result)
			continue
		}
		if result.err != nil {
			probeErrors = append(probeErrors, fmt.Errorf("%s cannot reach this download: %w", result.network.Name, result.err))
			continue
		}
		rangedNetworks = append(rangedNetworks, result.network)
		rangedResults = append(rangedResults, result)
	}
	if len(rangedNetworks) == 0 {
		if len(streamNetworks) > 0 {
			return m.startSingleAdapterFallback(target, streamNetworks[0].network, headers, streamNetworks[0].probe, options)
		}
		if len(probeErrors) == 0 {
			return DownloadSnapshot{}, errors.New("no selected adapter supports a usable HTTP download response")
		}
		return DownloadSnapshot{}, fmt.Errorf("no selected adapter can reach this download: %w", errors.Join(probeErrors...))
	}
	size := rangedResults[0].probe.size
	filename := rangedResults[0].probe.filename
	etag := rangedResults[0].probe.etag
	lastModified := rangedResults[0].probe.lastModified
	compatibleNetworks := []DownloadNetwork{rangedResults[0].network}
	for _, result := range rangedResults[1:] {
		if result.probe.size != size {
			continue
		}
		if !sameDownloadRepresentation(etag, lastModified, result.probe.etag, result.probe.lastModified) {
			continue
		}
		if filename == "" && result.probe.filename != "" {
			filename = result.probe.filename
		}
		compatibleNetworks = append(compatibleNetworks, result.network)
	}
	networks = compatibleNetworks
	if size <= 0 {
		return DownloadSnapshot{}, errors.New("download server did not report a positive file size")
	}
	if filename == "" {
		filename = safeDownloadFilename(target)
	}
	if options.Filename != "" {
		filename = options.Filename
	}
	filename = sanitizeDownloadFilename(filename)

	if err := os.MkdirAll(options.OutputDirectory, 0755); err != nil {
		return DownloadSnapshot{}, fmt.Errorf("create download folder: %w", err)
	}
	id, err := newDownloadID()
	if err != nil {
		return DownloadSnapshot{}, fmt.Errorf("create download ID: %w", err)
	}
	finalPath, err := m.reserveOutputPath(options.OutputDirectory, filename)
	if err != nil {
		return DownloadSnapshot{}, err
	}
	partPath := finalPath + "." + id + ".part"
	file, err := os.OpenFile(partPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		m.releaseOutputPath(finalPath)
		return DownloadSnapshot{}, fmt.Errorf("create partial download: %w", err)
	}
	if err := file.Truncate(size); err != nil {
		_ = file.Close()
		_ = os.Remove(partPath)
		m.releaseOutputPath(finalPath)
		return DownloadSnapshot{}, fmt.Errorf("prepare download file: %w", err)
	}

	taskCtx, cancel := context.WithCancel(context.Background())
	chunkSize := max(int64(1), min(int64(maxDownloadChunkSize), (size+int64(len(networks)*downloadWorkersPerNetwork)-1)/int64(len(networks)*downloadWorkersPerNetwork)))
	task := &downloadTask{
		id:         id,
		name:       filename,
		addedAt:    time.Now(),
		state:      "downloading",
		size:       size,
		file:       file,
		partPath:   partPath,
		final:      finalPath,
		target:     target.String(),
		etag:       etag,
		modified:   lastModified,
		headers:    headers.Clone(),
		resumePath: filepath.Join(m.resumeDir, id+".json"),
		ctx:        taskCtx,
		cancel:     cancel,
		chunkSize:  chunkSize,
		completed:  make([]bool, (size+chunkSize-1)/chunkSize),
		lastSample: time.Now(),
		networks:   make([]*downloadNetworkMeter, len(networks)),
	}
	for i, network := range networks {
		task.networks[i] = &downloadNetworkMeter{network: network, lastSample: task.lastSample}
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		_ = file.Close()
		_ = os.Remove(partPath)
		m.releaseOutputPath(finalPath)
		return DownloadSnapshot{}, errors.New("download manager is closed")
	}
	if err := task.persistResumeState(); err != nil {
		m.mu.Unlock()
		cancel()
		_ = file.Close()
		_ = os.Remove(partPath)
		m.releaseOutputPath(finalPath)
		return DownloadSnapshot{}, err
	}
	m.tasks[id] = task
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		m.run(task, target)
	}()
	return task.snapshot(), nil
}

func sameDownloadRepresentation(leftETag, leftModified, rightETag, rightModified string) bool {
	if leftETag != "" || rightETag != "" {
		if leftETag == rightETag && leftETag != "" {
			return leftModified == "" || rightModified == "" || leftModified == rightModified
		}
		return leftModified != "" && leftModified == rightModified
	}
	if leftModified != "" || rightModified != "" {
		return leftModified == rightModified
	}
	return true
}

func probeRangedURL(ctx context.Context, target *url.URL, network DownloadNetwork, headers http.Header) (downloadProbe, error) {
	client, err := newBoundHTTPClient(network)
	if err != nil {
		return downloadProbe{}, err
	}
	defer client.CloseIdleConnections()

	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, target.String(), nil)
	if err != nil {
		return downloadProbe{}, err
	}
	request.Header.Set("Range", "bytes=0-0")
	setDownloadRequestHeaders(request, headers)
	request.Header.Set("Accept-Encoding", "identity")
	response, err := doDownloadRequest(client, request)
	if err != nil {
		return downloadProbe{}, err
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			log.Printf("[Downloads] Close range probe response: %v", err)
		}
	}()
	if response.StatusCode != http.StatusPartialContent {
		if response.StatusCode == http.StatusRequestedRangeNotSatisfiable || response.StatusCode == http.StatusOK {
			size := response.ContentLength
			if response.StatusCode == http.StatusRequestedRangeNotSatisfiable {
				if total, ok := parseUnsatisfiedContentRange(response.Header.Get("Content-Range")); ok {
					size = total
				}
			}
			return downloadProbe{
				size:         size,
				filename:     responseFilename(response.Header, target),
				etag:         response.Header.Get("ETag"),
				lastModified: response.Header.Get("Last-Modified"),
			}, errDownloadRangeUnsupported
		}
		return downloadProbe{}, fmt.Errorf("server did not honor byte ranges (HTTP %d)", response.StatusCode)
	}
	size, err := parseContentRange(response.Header.Get("Content-Range"), 0, 0)
	if err != nil {
		return downloadProbe{}, err
	}
	if response.ContentLength >= 0 && response.ContentLength != 1 {
		return downloadProbe{}, errors.New("server returned an invalid one-byte range probe")
	}
	var probe [1]byte
	if _, err := io.ReadFull(response.Body, probe[:]); err != nil {
		return downloadProbe{}, err
	}
	return downloadProbe{
		size:          size,
		filename:      responseFilename(response.Header, target),
		etag:          response.Header.Get("ETag"),
		lastModified:  response.Header.Get("Last-Modified"),
		supportsRange: true,
	}, nil
}

func probeDownloadNetworks(ctx context.Context, target *url.URL, networks []DownloadNetwork, headers http.Header) []downloadNetworkProbe {
	results := make([]downloadNetworkProbe, len(networks))
	var probes sync.WaitGroup
	for index, network := range networks {
		probes.Add(1)
		go func(index int, network DownloadNetwork) {
			defer probes.Done()
			probe, err := probeRangedURL(ctx, target, network, headers)
			results[index] = downloadNetworkProbe{network: network, probe: probe, err: err}
		}(index, network)
	}
	probes.Wait()
	return results
}

func parseUnsatisfiedContentRange(value string) (int64, bool) {
	const prefix = "bytes */"
	if !strings.HasPrefix(value, prefix) {
		return 0, false
	}
	total, err := strconv.ParseInt(strings.TrimPrefix(value, prefix), 10, 64)
	return total, err == nil && total > 0
}

func validateDownloadHeaders(raw map[string]string) (http.Header, error) {
	headers := make(http.Header)
	for name, value := range raw {
		canonicalName := ""
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "cookie":
			if len(value) > 8192 {
				return nil, errors.New("browser cookie header exceeds the 8 KiB limit")
			}
			canonicalName = "Cookie"
		case "user-agent":
			if len(value) > 1024 {
				return nil, errors.New("browser user-agent exceeds the 1 KiB limit")
			}
			canonicalName = "User-Agent"
		case "referer":
			if len(value) > 4096 {
				return nil, errors.New("browser referer exceeds the 4 KiB limit")
			}
			canonicalName = "Referer"
		case "authorization":
			if len(value) > 8192 {
				return nil, errors.New("browser authorization header exceeds the 8 KiB limit")
			}
			canonicalName = "Authorization"
		default:
			return nil, fmt.Errorf("browser download header %q is not allowed", name)
		}
		if strings.ContainsAny(value, "\r\n") {
			return nil, fmt.Errorf("browser download header %q contains invalid line breaks", name)
		}
		for _, character := range value {
			if (character < 0x20 && character != '\t') || character == 0x7f {
				return nil, fmt.Errorf("browser download header %q contains invalid control characters", name)
			}
		}
		if _, exists := headers[canonicalName]; exists {
			return nil, fmt.Errorf("browser download header %q was provided more than once", canonicalName)
		}
		headers.Set(canonicalName, value)
	}
	return headers, nil
}

func setDownloadRequestHeaders(request *http.Request, headers http.Header) {
	request.Header.Set("User-Agent", "Splixo/1.0")
	for _, name := range []string{"Cookie", "User-Agent", "Referer", "Authorization"} {
		if value := headers.Get(name); value != "" {
			request.Header.Set(name, value)
		}
	}
}

func dialBoundWithAccessFallback(
	ctx context.Context,
	network, address string,
	boundDial func(context.Context, string, string) (net.Conn, error),
	fallbackDial func(context.Context, string, string) (net.Conn, error),
) (net.Conn, error) {
	conn, err := boundDial(ctx, network, address)
	if err == nil || !isSocketAccessDenied(err) {
		return conn, err
	}
	_ = fallbackDial
	// Access-denied socket binding must never fall back to an unbound dial:
	// doing so can silently route the request over a different physical link.
	return nil, err
}

func isSocketAccessDenied(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EACCES) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) && errno == syscall.Errno(10013) {
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "access permissions") || strings.Contains(message, "wsaeacces")
}

func userFacingDownloadError(err error) string {
	if err == nil {
		return ""
	}
	if isSocketAccessDenied(err) {
		return "Blocked by Windows Firewall or security software. Use Options > Network / Diagnostics > Allow in Windows Firewall."
	}
	return err.Error()
}

func newBoundHTTPClient(network DownloadNetwork) (*http.Client, error) {
	address, err := netip.ParseAddr(network.Address)
	if err != nil || !address.Is4() || address.IsUnspecified() {
		return nil, fmt.Errorf("invalid local IPv4 address %q", network.Address)
	}
	if network.InterfaceIndex <= 0 {
		return nil, fmt.Errorf("invalid interface index %d for network %q", network.InterfaceIndex, network.Name)
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		LocalAddr: &net.TCPAddr{IP: net.IP(address.AsSlice())},
		Control: func(_, _ string, raw syscall.RawConn) error {
			return bindTCPInterface(raw, network.InterfaceIndex)
		},
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, remoteAddress string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp4", remoteAddress)
		},
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   downloadWorkersPerNetwork,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 45 * time.Second,
	}
	return &http.Client{Transport: transport}, nil
}

type downloadIdleTimeoutBody struct {
	io.ReadCloser
	ctx     context.Context
	cancel  context.CancelCauseFunc
	timer   *time.Timer
	timeout time.Duration
}

func doDownloadRequest(client *http.Client, request *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(request.Context())
	response, err := client.Do(request.WithContext(ctx))
	if err != nil {
		cancel(nil)
		return nil, err
	}
	idleTimeout := downloadReadIdleTimeout
	response.Body = &downloadIdleTimeoutBody{
		ReadCloser: response.Body,
		ctx:        ctx,
		cancel:     cancel,
		timeout:    idleTimeout,
		timer: time.AfterFunc(idleTimeout, func() {
			cancel(errDownloadReadIdle)
		}),
	}
	return response, nil
}

func (body *downloadIdleTimeoutBody) Read(buffer []byte) (int, error) {
	n, err := body.ReadCloser.Read(buffer)
	if n > 0 && context.Cause(body.ctx) == nil {
		body.timer.Reset(body.timeout)
	}
	if errors.Is(context.Cause(body.ctx), errDownloadReadIdle) {
		return n, errDownloadReadIdle
	}
	return n, err
}

func (body *downloadIdleTimeoutBody) Close() error {
	body.timer.Stop()
	body.cancel(nil)
	return body.ReadCloser.Close()
}

func (m *DownloadManager) run(task *downloadTask, target *url.URL) {
	defer m.releaseOutputPath(task.final)
	if task.streaming {
		m.runSingleAdapterFallback(task, target)
		return
	}
	rangeCtx, cancelRanges := context.WithCancel(task.ctx)
	task.rangeCtx = rangeCtx
	defer cancelRanges()

	var workers sync.WaitGroup
	var failureOnce sync.Once
	failure := make(chan error, 1)

	fail := func(err error) {
		failureOnce.Do(func() {
			failure <- err
			if errors.Is(err, errDownloadRangeUnsupported) {
				cancelRanges()
			} else {
				task.cancel()
			}
		})
	}

	routes := make([]downloadRangeRoute, 0, len(task.networks))
	for _, meter := range task.networks {
		client, err := newBoundHTTPClient(meter.network)
		if err != nil {
			fail(err)
			continue
		}
		routes = append(routes, downloadRangeRoute{client: client, meter: meter})
	}
	defer func() {
		for _, route := range routes {
			route.client.CloseIdleConnections()
		}
	}()

	for routeIndex := range routes {
		for i := 0; i < downloadWorkersPerNetwork; i++ {
			workers.Add(1)
			go func(primaryIndex int) {
				defer workers.Done()
				for {
					if rangeCtx.Err() != nil {
						return
					}
					chunk := task.nextChunk.Add(1) - 1
					start := chunk * task.chunkSize
					if start >= task.size {
						return
					}
					task.mu.Lock()
					completed := task.completed[chunk]
					task.mu.Unlock()
					if completed {
						continue
					}
					end := min(start+task.chunkSize-1, task.size-1)
					if err := task.fetchRangeWithFallback(routes, primaryIndex, target, start, end); err != nil {
						if rangeCtx.Err() == nil {
							fail(err)
						}
						return
					}
					if err := task.completeChunk(chunk); err != nil {
						fail(err)
						return
					}
				}

			}(routeIndex)
		}
	}

	workers.Wait()
	task.downloaded.Store(task.completedBytes())
	if len(failure) > 0 {
		err := <-failure
		if !errors.Is(err, errDownloadRangeUnsupported) {
			m.finish(task, "failed", err)
			return
		}
		task.downloaded.Store(task.completedBytes())
		err = m.recoverDownloadWithStream(task, target, task.networks[0])
		if err != nil {
			if task.ctx.Err() != nil {
				m.finish(task, "paused", nil)
			} else {
				m.finish(task, "failed", err)
			}
			return
		}
	}
	if task.ctx.Err() != nil {
		m.finish(task, "paused", nil)
		return
	}
	if task.downloaded.Load() != task.size {
		m.finish(task, "failed", fmt.Errorf("download incomplete: received %d of %d bytes", task.downloaded.Load(), task.size))
		return
	}
	if err := task.file.Sync(); err != nil {
		m.finish(task, "failed", fmt.Errorf("flush download: %w", err))
		return
	}
	sha256sum, actualSize, err := calculateDownloadSHA256(task.partPath)
	if err != nil {
		m.finish(task, "failed", fmt.Errorf("verify downloaded file: %w", err))
		return
	}
	if actualSize != task.size {
		m.finish(task, "failed", fmt.Errorf("download size mismatch after verification: got %d, want %d", actualSize, task.size))
		return
	}
	task.mu.Lock()
	task.sha256 = sha256sum
	task.mu.Unlock()
	if err := task.file.Close(); err != nil {
		m.finish(task, "failed", fmt.Errorf("close download: %w", err))
		return
	}
	if err := os.Rename(task.partPath, task.final); err != nil {
		m.finish(task, "failed", fmt.Errorf("save completed download: %w", err))
		return
	}
	task.mu.Lock()
	task.file = nil
	task.mu.Unlock()
	m.finish(task, "completed", nil)
}

func (m *DownloadManager) startSingleAdapterFallback(target *url.URL, network DownloadNetwork, headers http.Header, probe downloadProbe, options DownloadStartOptions) (DownloadSnapshot, error) {
	if err := os.MkdirAll(options.OutputDirectory, 0755); err != nil {
		return DownloadSnapshot{}, fmt.Errorf("create download folder: %w", err)
	}
	id, err := newDownloadID()
	if err != nil {
		return DownloadSnapshot{}, fmt.Errorf("create download ID: %w", err)
	}
	filename := probe.filename
	if filename == "" {
		filename = safeDownloadFilename(target)
	}
	if options.Filename != "" {
		filename = options.Filename
	}
	filename = sanitizeDownloadFilename(filename)
	finalPath, err := m.reserveOutputPath(options.OutputDirectory, filename)
	if err != nil {
		return DownloadSnapshot{}, err
	}
	partPath := finalPath + "." + id + ".part"
	file, err := os.OpenFile(partPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		m.releaseOutputPath(finalPath)
		return DownloadSnapshot{}, fmt.Errorf("create partial download: %w", err)
	}

	taskCtx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	var resumePath string
	if probe.size > 0 {
		resumePath = filepath.Join(m.resumeDir, id+".json")
	}
	task := &downloadTask{
		id:         id,
		name:       filename,
		addedAt:    now,
		state:      "downloading",
		size:       probe.size,
		file:       file,
		partPath:   partPath,
		final:      finalPath,
		target:     target.String(),
		etag:       probe.etag,
		modified:   probe.lastModified,
		headers:    headers.Clone(),
		resumePath: resumePath,
		ctx:        taskCtx,
		cancel:     cancel,
		streaming:  true,
		chunkSize:  maxDownloadChunkSize,
		lastSample: now,
		networks: []*downloadNetworkMeter{
			{network: network, lastSample: now},
		},
	}
	if probe.size > 0 {
		task.completed = make([]bool, (probe.size+task.chunkSize-1)/task.chunkSize)
		if err := file.Truncate(probe.size); err != nil {
			cancel()
			_ = file.Close()
			_ = os.Remove(partPath)
			m.releaseOutputPath(finalPath)
			return DownloadSnapshot{}, fmt.Errorf("prepare streamed download: %w", err)
		}
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		_ = file.Close()
		_ = os.Remove(partPath)
		m.releaseOutputPath(finalPath)
		return DownloadSnapshot{}, errors.New("download manager is closed")
	}
	if probe.size > 0 {
		if err := task.persistResumeState(); err != nil {
			m.mu.Unlock()
			cancel()
			_ = file.Close()
			_ = os.Remove(partPath)
			m.releaseOutputPath(finalPath)
			return DownloadSnapshot{}, err
		}
	}
	m.tasks[id] = task
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		m.run(task, target)
	}()
	return task.snapshot(), nil
}

func (m *DownloadManager) runSingleAdapterFallback(task *downloadTask, target *url.URL) {
	client, err := newBoundHTTPClient(task.networks[0].network)
	if err != nil {
		m.finish(task, "failed", err)
		return
	}
	defer client.CloseIdleConnections()

	request, err := http.NewRequestWithContext(task.ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		m.finish(task, "failed", err)
		return
	}
	setDownloadRequestHeaders(request, task.headers)
	request.Header.Set("Accept-Encoding", "identity")
	response, err := doDownloadRequest(client, request)
	if err != nil {
		if task.ctx.Err() != nil {
			m.finish(task, "paused", nil)
		} else {
			m.finish(task, "failed", fmt.Errorf("start single-adapter download: %w", err))
		}
		return
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			log.Printf("[Downloads] Close single-adapter response: %v", err)
		}
	}()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		m.finish(task, "failed", fmt.Errorf("server rejected the single-adapter download (HTTP %d)", response.StatusCode))
		return
	}
	expectedSize := response.ContentLength
	task.mu.Lock()
	if task.size > 0 && expectedSize >= 0 && task.size != expectedSize {
		task.mu.Unlock()
		m.finish(task, "failed", errors.New("server changed the file size after the download probe"))
		return
	}
	if expectedSize < 0 {
		expectedSize = task.size
	} else {
		task.size = expectedSize
	}
	if task.size > 0 {
		if err := task.file.Truncate(task.size); err != nil {
			task.mu.Unlock()
			m.finish(task, "failed", fmt.Errorf("prepare streamed download: %w", err))
			return
		}
		if task.chunkSize <= 0 {
			task.chunkSize = maxDownloadChunkSize
		}
		if task.resumePath == "" {
			task.resumePath = filepath.Join(m.resumeDir, task.id+".json")
		}
		chunkCount := (task.size + task.chunkSize - 1) / task.chunkSize
		if int64(len(task.completed)) != chunkCount {
			task.completed = make([]bool, chunkCount)
		}
	}
	task.mu.Unlock()
	if task.size > 0 && task.resumePath != "" {
		if err := task.persistResumeState(); err != nil {
			m.finish(task, "failed", err)
			return
		}
	}

	writer := &downloadStreamWriter{file: task.file, task: task, meter: task.networks[0]}
	if _, err := io.Copy(writer, response.Body); err != nil {
		if task.ctx.Err() != nil {
			m.finish(task, "paused", nil)
		} else {
			m.finish(task, "failed", fmt.Errorf("read single-adapter download: %w", err))
		}
		return
	}
	if expectedSize > 0 && task.downloaded.Load() != expectedSize {
		m.finish(task, "failed", fmt.Errorf("download ended at %d of %d bytes", task.downloaded.Load(), expectedSize))
		return
	}
	if task.ctx.Err() != nil {
		m.finish(task, "paused", nil)
		return
	}
	task.mu.Lock()
	if task.size <= 0 {
		task.size = task.downloaded.Load()
	}
	task.mu.Unlock()
	if err := task.file.Sync(); err != nil {
		m.finish(task, "failed", fmt.Errorf("flush download: %w", err))
		return
	}
	sha256sum, actualSize, err := calculateDownloadSHA256(task.partPath)
	if err != nil {
		m.finish(task, "failed", fmt.Errorf("verify downloaded file: %w", err))
		return
	}
	if actualSize != task.size {
		m.finish(task, "failed", fmt.Errorf("download size mismatch after verification: got %d, want %d", actualSize, task.size))
		return
	}
	task.mu.Lock()
	task.sha256 = sha256sum
	task.mu.Unlock()
	if err := task.file.Close(); err != nil {
		m.finish(task, "failed", fmt.Errorf("close download: %w", err))
		return
	}
	task.mu.Lock()
	task.file = nil
	task.mu.Unlock()
	if err := os.Rename(task.partPath, task.final); err != nil {
		m.finish(task, "failed", fmt.Errorf("save completed download: %w", err))
		return
	}
	m.finish(task, "completed", nil)
}

func (m *DownloadManager) recoverDownloadWithStream(task *downloadTask, target *url.URL, network *downloadNetworkMeter) error {
	client, err := newBoundHTTPClient(network.network)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()

	request, err := http.NewRequestWithContext(task.ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return err
	}
	setDownloadRequestHeaders(request, task.headers)
	request.Header.Set("Accept-Encoding", "identity")
	response, err := doDownloadRequest(client, request)
	if err != nil {
		return fmt.Errorf("restart download as a single-adapter stream: %w", err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			log.Printf("[Downloads] Close recovery response: %v", err)
		}
	}()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("server rejected the single-adapter recovery stream (HTTP %d)", response.StatusCode)
	}
	if response.ContentLength >= 0 && response.ContentLength != task.size {
		return errors.New("server changed the file size during the download")
	}
	if task.etag != "" && response.Header.Get("ETag") != "" && task.etag != response.Header.Get("ETag") {
		return errors.New("server changed the file ETag during the download")
	}
	if task.modified != "" && response.Header.Get("Last-Modified") != "" && task.modified != response.Header.Get("Last-Modified") {
		return errors.New("server changed the file timestamp during the download")
	}
	writer := &downloadRecoveryWriter{file: task.file, task: task, meter: network}
	written, err := io.Copy(writer, response.Body)
	if err != nil {
		return fmt.Errorf("read recovery stream: %w", err)
	}
	if written != task.size {
		return fmt.Errorf("recovery stream ended at %d of %d bytes", written, task.size)
	}
	return nil
}

type downloadStreamWriter struct {
	file  *os.File
	task  *downloadTask
	meter *downloadNetworkMeter
}

func (writer *downloadStreamWriter) Write(data []byte) (int, error) {
	written, err := writer.file.Write(data)
	if written > 0 {
		writer.task.downloaded.Add(int64(written))
		writer.meter.bytes.Add(int64(written))
	}
	return written, err
}

type downloadRecoveryWriter struct {
	file   *os.File
	task   *downloadTask
	meter  *downloadNetworkMeter
	offset int64
}

func (writer *downloadRecoveryWriter) Write(data []byte) (int, error) {
	written := 0
	for written < len(data) {
		chunk := writer.offset / writer.task.chunkSize
		chunkEnd := min((chunk+1)*writer.task.chunkSize, writer.task.size)
		count := min(int64(len(data)-written), chunkEnd-writer.offset)

		writer.task.mu.Lock()
		completed := writer.task.completed[chunk]
		writer.task.mu.Unlock()
		if !completed {
			n, err := writer.file.WriteAt(data[written:written+int(count)], writer.offset)
			if n > 0 {
				writer.meter.bytes.Add(int64(n))
			}
			if err != nil {
				return written + n, err
			}
			if int64(n) != count {
				return written + n, io.ErrShortWrite
			}
			if writer.offset+count == chunkEnd {
				if err := writer.task.completeChunk(chunk); err != nil {
					return written, err
				}
				writer.task.downloaded.Store(writer.task.completedBytes())
			}
		}
		writer.offset += count
		written += int(count)
	}
	return written, nil
}

func (task *downloadTask) fetchRange(client *http.Client, target *url.URL, meter *downloadNetworkMeter, start, end int64) error {
	ctx := task.rangeCtx
	if ctx == nil {
		ctx = task.ctx
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	if task.etag != "" && !strings.HasPrefix(strings.TrimSpace(task.etag), "W/") {
		request.Header.Set("If-Range", task.etag)
	} else if task.modified != "" {
		request.Header.Set("If-Range", task.modified)
	}
	setDownloadRequestHeaders(request, task.headers)
	request.Header.Set("Accept-Encoding", "identity")
	response, err := doDownloadRequest(client, request)
	if err != nil {
		return err
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			log.Printf("[Downloads] Close ranged response: %v", err)
		}
	}()

	if response.StatusCode != http.StatusPartialContent {
		if response.StatusCode == http.StatusRequestedRangeNotSatisfiable || response.StatusCode == http.StatusOK {
			return errDownloadRangeUnsupported
		}
		return fmt.Errorf("server stopped honoring byte ranges (HTTP %d)", response.StatusCode)
	}
	if task.etag != "" && response.Header.Get("ETag") != "" && task.etag != response.Header.Get("ETag") {
		return errors.New("server changed the file ETag during the download")
	}
	if task.modified != "" && response.Header.Get("Last-Modified") != "" && task.modified != response.Header.Get("Last-Modified") {
		return errors.New("server changed the file timestamp during the download")
	}
	total, err := parseContentRange(response.Header.Get("Content-Range"), start, end)
	if err != nil {
		return err
	}
	if total != task.size {
		return errors.New("server changed the file size during the download")
	}

	expected := end - start + 1
	if response.ContentLength >= 0 && response.ContentLength != expected {
		return fmt.Errorf("server returned %d bytes for a %d-byte range", response.ContentLength, expected)
	}
	writer := &downloadChunkWriter{file: task.file, offset: start, task: task, meter: meter}
	written, err := io.CopyN(writer, response.Body, expected)
	if err != nil {
		return fmt.Errorf("read range: %w", err)
	}
	if written != expected {
		return fmt.Errorf("short range: received %d of %d bytes", written, expected)
	}
	return nil
}

type downloadRangeRoute struct {
	client *http.Client
	meter  *downloadNetworkMeter
}

func (task *downloadTask) fetchRangeWithFallback(routes []downloadRangeRoute, primaryIndex int, target *url.URL, start, end int64) error {
	var errs []error
	ctx := task.rangeCtx
	if ctx == nil {
		ctx = task.ctx
	}
	for offset := 0; offset < len(routes); offset++ {
		index := (primaryIndex + offset) % len(routes)
		route := routes[index]
		for attempt := 0; attempt <= downloadRangeRetries; attempt++ {
			err := task.fetchRange(route.client, target, route.meter, start, end)
			if err == nil {
				return nil
			}
			errs = append(errs, fmt.Errorf("%s (attempt %d): %w", route.meter.network.Name, attempt+1, err))
			if errors.Is(err, errDownloadRangeUnsupported) || !isRetryableDownloadRangeError(err) ||
				attempt == downloadRangeRetries {
				break
			}
			timer := time.NewTimer(time.Duration(attempt+1) * 200 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if offset+1 < len(routes) {
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
			timer.Stop()
		}
	}
	return fmt.Errorf("all selected adapters failed this range: %w", errors.Join(errs...))
}

func isRetryableDownloadRangeError(err error) bool {
	if err == nil || errors.Is(err, errDownloadRangeUnsupported) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var networkErr net.Error
	if errors.As(err, &networkErr) && networkErr.Timeout() {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "timeout")
}

type downloadChunkWriter struct {
	file   *os.File
	offset int64
	task   *downloadTask
	meter  *downloadNetworkMeter
}

func (w *downloadChunkWriter) Write(data []byte) (int, error) {
	n, err := w.file.WriteAt(data, w.offset)
	w.offset += int64(n)
	w.task.downloaded.Add(int64(n))
	w.meter.bytes.Add(int64(n))
	return n, err
}

func parseContentRange(value string, wantStart, wantEnd int64) (int64, error) {
	if !strings.HasPrefix(value, "bytes ") {
		return 0, errors.New("server returned an invalid Content-Range")
	}
	parts := strings.Split(strings.TrimPrefix(value, "bytes "), "/")
	if len(parts) != 2 {
		return 0, errors.New("server returned an invalid Content-Range")
	}
	bounds := strings.Split(parts[0], "-")
	if len(bounds) != 2 {
		return 0, errors.New("server returned an invalid Content-Range")
	}
	start, err := strconv.ParseInt(bounds[0], 10, 64)
	if err != nil {
		return 0, errors.New("server returned an invalid Content-Range start")
	}
	end, err := strconv.ParseInt(bounds[1], 10, 64)
	if err != nil {
		return 0, errors.New("server returned an invalid Content-Range end")
	}
	total, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || total <= end || start != wantStart || end != wantEnd {
		return 0, errors.New("server returned a mismatched Content-Range")
	}
	return total, nil
}

func responseFilename(header http.Header, target *url.URL) string {
	if disposition := header.Get("Content-Disposition"); disposition != "" {
		_, params, err := mime.ParseMediaType(disposition)
		if err == nil && params["filename"] != "" {
			return params["filename"]
		}
	}
	return safeDownloadFilename(target)
}

func safeDownloadFilename(target *url.URL) string {
	name, err := url.PathUnescape(filepath.Base(target.Path))
	if err != nil || name == "." || name == string(filepath.Separator) || name == "" {
		return "download.bin"
	}
	return name
}

func sanitizeDownloadFilename(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	if name == "" || name == "." || name == ".." {
		return "download.bin"
	}
	return name
}

func normalizeDownloadStartOptions(options DownloadStartOptions, defaultDirectory string) (DownloadStartOptions, error) {
	directory := strings.TrimSpace(options.OutputDirectory)
	if directory == "" {
		directory = defaultDirectory
	}
	if !filepath.IsAbs(directory) {
		return DownloadStartOptions{}, errors.New("download destination must be an absolute folder path")
	}
	directory = filepath.Clean(directory)

	filename := strings.TrimSpace(options.Filename)
	if options.Filename != "" && filename == "" {
		return DownloadStartOptions{}, errors.New("download filename cannot be empty")
	}
	if filename != "" && sanitizeDownloadFilename(filename) != filename {
		return DownloadStartOptions{}, errors.New("download filename contains invalid characters or path separators")
	}
	options.OutputDirectory = directory
	options.Filename = filename
	return options, nil
}

func newDownloadID() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func (m *DownloadManager) reserveOutputPath(directory, name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for suffix := 0; ; suffix++ {
		candidate := name
		if suffix > 0 {
			ext := filepath.Ext(name)
			base := strings.TrimSuffix(name, ext)
			candidate = fmt.Sprintf("%s (%d)%s", base, suffix, ext)
		}
		final := filepath.Join(directory, candidate)
		if _, ok := m.reserved[final]; ok {
			continue
		}
		if _, err := os.Lstat(final); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("check download destination: %w", err)
		}
		m.reserved[final] = struct{}{}
		return final, nil
	}
}

func (m *DownloadManager) releaseOutputPath(path string) {
	m.mu.Lock()
	delete(m.reserved, path)
	m.mu.Unlock()
}

func (m *DownloadManager) finish(task *downloadTask, state string, err error) {
	task.cancel()
	if task.file != nil {
		if syncErr := task.file.Sync(); syncErr != nil && err == nil {
			err = fmt.Errorf("flush partial download: %w", syncErr)
		}
		if closeErr := task.file.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close partial download: %w", closeErr)
		}
		task.mu.Lock()
		task.file = nil
		task.mu.Unlock()
	}
	if state == "completed" {
		if removeErr := task.removeResumeState(); removeErr != nil {
			log.Printf("[Downloads] Completed %q but could not remove its checkpoint: %v", task.name, removeErr)
		}
	} else if !task.streaming {
		task.downloaded.Store(task.completedBytes())
	}
	task.mu.Lock()
	task.state = state
	if err != nil {
		task.err = userFacingDownloadError(err)
	}
	task.mu.Unlock()
}

func (m *DownloadManager) List() []DownloadSnapshot {
	m.mu.RLock()
	tasks := make([]*downloadTask, 0, len(m.tasks))
	for _, task := range m.tasks {
		tasks = append(tasks, task)
	}
	m.mu.RUnlock()

	snapshots := make([]DownloadSnapshot, 0, len(tasks))
	for _, task := range tasks {
		snapshots = append(snapshots, task.snapshot())
	}
	sort.Slice(snapshots, func(i, j int) bool { return snapshots[i].ID < snapshots[j].ID })
	return snapshots
}

func (m *DownloadManager) FindDuplicates(rawURL, filename string, size int64) []DownloadSnapshot {
	source := normalizedDownloadURL(rawURL)
	if source == "" {
		return nil
	}
	filename = sanitizeDownloadFilename(filename)

	m.mu.RLock()
	tasks := make([]*downloadTask, 0, len(m.tasks))
	for _, task := range m.tasks {
		tasks = append(tasks, task)
	}
	m.mu.RUnlock()

	var duplicates []DownloadSnapshot
	for _, task := range tasks {
		snapshot := task.snapshot()
		sameSource := normalizedDownloadURL(snapshot.Source) == source
		sameFile := size > 0 && snapshot.Size == size && strings.EqualFold(snapshot.Name, filename)
		if sameSource || sameFile {
			duplicates = append(duplicates, snapshot)
		}
	}
	sort.Slice(duplicates, func(i, j int) bool {
		return duplicates[i].AddedAt.After(duplicates[j].AddedAt)
	})
	return duplicates
}

func normalizedDownloadURL(rawURL string) string {
	target, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !target.IsAbs() || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return ""
	}
	target.Fragment = ""
	target.RawFragment = ""
	target.Scheme = strings.ToLower(target.Scheme)
	target.Host = strings.ToLower(target.Host)
	return target.String()
}

func (m *DownloadManager) Cancel(id string) error {
	m.mu.RLock()
	task := m.tasks[id]
	m.mu.RUnlock()
	if task == nil {
		return errors.New("download not found")
	}
	task.mu.Lock()
	if task.state != "downloading" {
		state := task.state
		task.mu.Unlock()
		return fmt.Errorf("download is %s and cannot be cancelled", state)
	}
	task.state = "cancelling"
	task.cancel()
	task.mu.Unlock()
	return nil
}

func (m *DownloadManager) Resume(ctx context.Context, id string, interfaceIndices []int) (DownloadSnapshot, error) {
	networks, err := resolveDownloadNetworks(interfaceIndices)
	if err != nil {
		return DownloadSnapshot{}, err
	}
	return m.resumeWithNetworks(ctx, id, networks)
}

func (m *DownloadManager) RefreshAddress(ctx context.Context, id, rawURL string, interfaceIndices []int) (DownloadSnapshot, error) {
	target, err := url.ParseRequestURI(strings.TrimSpace(rawURL))
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return DownloadSnapshot{}, errors.New("enter a valid HTTP or HTTPS download URL")
	}
	networks, err := resolveDownloadNetworks(interfaceIndices)
	if err != nil {
		return DownloadSnapshot{}, err
	}
	m.mu.RLock()
	task := m.tasks[id]
	closed := m.closed
	m.mu.RUnlock()
	if closed {
		return DownloadSnapshot{}, errors.New("download manager is closed")
	}
	if task == nil {
		return DownloadSnapshot{}, errors.New("download not found")
	}
	task.mu.Lock()
	if task.state != "paused" && task.state != "failed" {
		state := task.state
		task.mu.Unlock()
		return DownloadSnapshot{}, fmt.Errorf("download is %s; pause it before refreshing its address", state)
	}
	oldTarget, oldETag, oldModified := task.target, task.etag, task.modified
	headers := task.headers.Clone()
	size := task.size
	task.mu.Unlock()

	probe, err := probeRangedURL(ctx, target, networks[0], headers)
	if err != nil {
		return DownloadSnapshot{}, fmt.Errorf("check refreshed address: %w", err)
	}
	if probe.size != size || !sameDownloadRepresentation(oldETag, oldModified, probe.etag, probe.lastModified) {
		return DownloadSnapshot{}, errors.New("the refreshed address does not match the paused download")
	}

	task.mu.Lock()
	if task.state != "paused" && task.state != "failed" {
		state := task.state
		task.mu.Unlock()
		return DownloadSnapshot{}, fmt.Errorf("download changed to %s while refreshing its address", state)
	}
	task.target = target.String()
	task.etag = probe.etag
	task.modified = probe.lastModified
	task.err = ""
	task.mu.Unlock()
	if err := task.persistResumeState(); err != nil {
		task.mu.Lock()
		task.target, task.etag, task.modified = oldTarget, oldETag, oldModified
		task.mu.Unlock()
		return DownloadSnapshot{}, err
	}
	return m.resumeWithNetworks(ctx, id, networks)
}

func (m *DownloadManager) resumeWithNetworks(ctx context.Context, id string, networks []DownloadNetwork) (DownloadSnapshot, error) {
	m.mu.RLock()
	task := m.tasks[id]
	closed := m.closed
	m.mu.RUnlock()
	if closed {
		return DownloadSnapshot{}, errors.New("download manager is closed")
	}
	if task == nil {
		return DownloadSnapshot{}, errors.New("download not found")
	}
	task.mu.Lock()
	if task.state != "paused" && task.state != "failed" {
		state := task.state
		task.mu.Unlock()
		return DownloadSnapshot{}, fmt.Errorf("download is %s and cannot be resumed", state)
	}
	if task.file == nil {
		file, err := os.OpenFile(task.partPath, os.O_RDWR, 0600)
		if err != nil {
			task.mu.Unlock()
			return DownloadSnapshot{}, fmt.Errorf("open partial download: %w", err)
		}
		task.file = file
	}
	task.state = "resuming"
	task.err = ""
	targetString := task.target
	task.mu.Unlock()

	failResume := func(err error) (DownloadSnapshot, error) {
		task.mu.Lock()
		task.state = "paused"
		task.err = userFacingDownloadError(err)
		task.mu.Unlock()
		return DownloadSnapshot{}, err
	}
	target, err := url.ParseRequestURI(targetString)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return failResume(errors.New("saved download URL is invalid"))
	}
	if len(networks) < 1 {
		return failResume(errors.New("select at least one active network to resume this download"))
	}
	var rangedNetworks []DownloadNetwork
	var streamNetworks []DownloadNetwork
	var probeErrors []error
	for _, result := range probeDownloadNetworks(ctx, target, networks, task.headers) {
		if result.probe.size != task.size ||
			!sameDownloadRepresentation(task.etag, task.modified, result.probe.etag, result.probe.lastModified) {
			continue
		}
		if result.err == nil {
			rangedNetworks = append(rangedNetworks, result.network)
		} else if errors.Is(result.err, errDownloadRangeUnsupported) {
			streamNetworks = append(streamNetworks, result.network)
		} else {
			probeErrors = append(probeErrors, fmt.Errorf("%s cannot resume this download: %w", result.network.Name, result.err))
		}
	}
	selectedNetworks := rangedNetworks
	if task.streaming {
		selectedNetworks = append(rangedNetworks, streamNetworks...)
		if len(selectedNetworks) > 0 {
			selectedNetworks = selectedNetworks[:1]
		}
	} else if len(selectedNetworks) == 0 && len(streamNetworks) > 0 {
		selectedNetworks = streamNetworks[:1]
	}
	if len(selectedNetworks) == 0 {
		if len(probeErrors) == 0 {
			return failResume(errors.New("the server file changed since this download was paused"))
		}
		return failResume(fmt.Errorf("no selected adapter can resume this download: %w", errors.Join(probeErrors...)))
	}

	task.mu.Lock()
	if task.streaming {
		if err := task.file.Truncate(0); err != nil {
			task.mu.Unlock()
			return failResume(fmt.Errorf("restart non-range download from the beginning: %w", err))
		}
		if _, err := task.file.Seek(0, io.SeekStart); err != nil {
			task.mu.Unlock()
			return failResume(fmt.Errorf("restart non-range download from the beginning: %w", err))
		}
		task.downloaded.Store(0)
		for index := range task.completed {
			task.completed[index] = false
		}
	}
	task.networks = make([]*downloadNetworkMeter, len(selectedNetworks))
	now := time.Now()
	for index, network := range selectedNetworks {
		task.networks[index] = &downloadNetworkMeter{network: network, lastSample: now}
	}
	task.nextChunk.Store(0)
	task.lastSample = now
	task.lastBytes = task.downloaded.Load()
	task.ctx, task.cancel = context.WithCancel(context.Background())
	task.state = "downloading"
	task.mu.Unlock()
	if task.streaming && task.resumePath != "" {
		if err := task.persistResumeState(); err != nil {
			return failResume(err)
		}
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		task.cancel()
		return failResume(errors.New("download manager is closed"))
	}
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		m.run(task, target)
	}()
	return task.snapshot(), nil
}

func resolveDownloadNetworks(interfaceIndices []int) ([]DownloadNetwork, error) {
	if len(interfaceIndices) < 1 {
		return nil, errors.New("select at least one active network")
	}
	available, err := ListDownloadNetworks()
	if err != nil {
		return nil, err
	}
	wanted := make(map[int]struct{}, len(interfaceIndices))
	for _, index := range interfaceIndices {
		if _, exists := wanted[index]; exists {
			return nil, fmt.Errorf("network interface %d is selected more than once", index)
		}
		wanted[index] = struct{}{}
	}
	var selected []DownloadNetwork
	addresses := make(map[string]struct{}, len(interfaceIndices))
	for _, network := range available {
		if _, ok := wanted[network.InterfaceIndex]; !ok {
			continue
		}
		if _, duplicate := addresses[network.Address]; duplicate {
			return nil, errors.New("selected adapters have the same IPv4 address")
		}
		addresses[network.Address] = struct{}{}
		selected = append(selected, network)
		delete(wanted, network.InterfaceIndex)
	}
	if len(wanted) > 0 {
		return nil, errors.New("one or more selected networks are no longer active")
	}
	return selected, nil
}

func (m *DownloadManager) Discard(id string, deleteFiles ...bool) error {
	m.mu.Lock()
	task := m.tasks[id]
	if task == nil {
		m.mu.Unlock()
		return errors.New("download not found")
	}
	task.mu.Lock()
	if task.state == "downloading" || task.state == "cancelling" || task.state == "resuming" {
		state := task.state
		task.mu.Unlock()
		m.mu.Unlock()
		return fmt.Errorf("download is %s; pause it before discarding", state)
	}
	if task.file != nil {
		closeErr := task.file.Close()
		task.file = nil
		if closeErr != nil {
			task.mu.Unlock()
			m.mu.Unlock()
			return fmt.Errorf("close partial download: %w", closeErr)
		}
	}
	task.mu.Unlock()
	if len(deleteFiles) > 0 && deleteFiles[0] {
		if err := os.Remove(task.final); err != nil && !errors.Is(err, os.ErrNotExist) {
			m.mu.Unlock()
			return fmt.Errorf("remove downloaded file: %w", err)
		}
	}
	if err := os.Remove(task.partPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		m.mu.Unlock()
		return fmt.Errorf("remove partial download: %w", err)
	}
	if err := task.removeResumeState(); err != nil {
		m.mu.Unlock()
		return err
	}
	delete(m.tasks, id)
	delete(m.reserved, task.final)
	m.mu.Unlock()
	return nil
}

func (m *DownloadManager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	tasks := make([]*downloadTask, 0, len(m.tasks))
	for _, task := range m.tasks {
		tasks = append(tasks, task)
	}
	for _, task := range tasks {
		task.mu.Lock()
		if task.state == "downloading" || task.state == "resuming" {
			task.state = "cancelling"
			task.cancel()
		}
		task.mu.Unlock()
	}
	m.mu.Unlock()
	m.wg.Wait()
	var closeErrors []error
	for _, task := range tasks {
		task.mu.Lock()
		if task.file != nil {
			if err := task.file.Sync(); err != nil {
				closeErrors = append(closeErrors, fmt.Errorf("flush %q: %w", task.name, err))
			}
			if err := task.file.Close(); err != nil {
				closeErrors = append(closeErrors, fmt.Errorf("close %q: %w", task.name, err))
			}
			task.file = nil
		}
		task.mu.Unlock()
	}
	return errors.Join(closeErrors...)
}

func (task *downloadTask) snapshot() DownloadSnapshot {
	task.mu.Lock()
	defer task.mu.Unlock()
	now := time.Now()
	downloaded := task.downloaded.Load()
	if elapsed := now.Sub(task.lastSample); elapsed > 0 {
		task.speedBps = int64(float64(downloaded-task.lastBytes) / elapsed.Seconds())
		task.lastBytes = downloaded
		task.lastSample = now
	}
	if task.state == "completed" || task.state == "failed" || task.state == "paused" {
		task.speedBps = 0
	}
	snapshot := DownloadSnapshot{
		ID:         task.id,
		Name:       task.name,
		AddedAt:    task.addedAt,
		State:      task.state,
		Source:     task.target,
		Location:   task.final,
		Size:       task.size,
		Downloaded: downloaded,
		SpeedBps:   task.speedBps,
		Error:      task.err,
		CanResume:  (task.state == "paused" || task.state == "failed") && task.resumePath != "",
		SHA256:     task.sha256,
		Networks:   make([]DownloadNetworkSnapshot, 0, len(task.networks)),
	}
	if task.size > 0 {
		snapshot.Progress = float64(downloaded) * 100 / float64(task.size)
	}
	for _, meter := range task.networks {
		current := meter.bytes.Load()
		elapsed := now.Sub(meter.lastSample).Seconds()
		if elapsed <= 0 {
			elapsed = 0.001
		}
		rate := int64(float64(current-meter.last) / elapsed)
		if task.state == "completed" || task.state == "failed" || task.state == "cancelled" {
			rate = 0
		}
		meter.last = current
		meter.lastSample = now
		snapshot.Networks = append(snapshot.Networks, DownloadNetworkSnapshot{
			InterfaceIndex: meter.network.InterfaceIndex,
			Name:           meter.network.Name,
			Address:        meter.network.Address,
			Downloaded:     current,
			SpeedBps:       rate,
		})
	}
	return snapshot
}

func defaultDownloadDirectory() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "Downloads")
	}
	if current, err := user.Current(); err == nil && current.HomeDir != "" {
		return filepath.Join(current.HomeDir, "Downloads")
	}
	return filepath.Join(os.TempDir(), "Ethifi Downloads")
}
