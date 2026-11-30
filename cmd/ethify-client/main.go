package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/aa13244296-ux/ethify/pkg/client"
	"github.com/aa13244296-ux/ethify/pkg/profiles"
)

var (
	version = "1.2.0"
)

func main() {
	if hasArgument(os.Args[1:], "--firewall-setup") {
		if err := client.InstallWindowsFirewallRules(); err != nil {
			showFirewallSetupError(err.Error())
			log.Printf("Windows Firewall setup failed: %v", err)
			os.Exit(1)
		}
		return
	}

	if nativeMessagingHostRequested(os.Args[1:]) {
		if err := runNativeMessagingHost(); err != nil {
			log.Printf("Native Messaging host failed: %v", err)
			os.Exit(1)
		}
		return
	}

	attachParentConsole()

	profileFlag := flag.String("profiles", "", "Path to profiles.json")
	httpFlag := flag.String("http", "127.0.0.1:18889", "HTTP address for Web UI Dashboard")
	noBrowserFlag := flag.Bool("no-browser", false, "Do not auto-open browser on startup")
	daemonFlag := flag.Bool("daemon", false, "Run Ethify in the background")
	daemonShortFlag := flag.Bool("d", false, "Run Ethify in the background (alias for -daemon)")
	restartAsAdminFlag := flag.Bool("restart-as-admin", false, "Restart after the current instance exits for Windows elevation")
	serviceModeFlag := flag.Bool("service", false, "Run a dedicated local service without attaching to an existing instance")

	// Direct CLI connection flags
	connectFlag := flag.Bool("connect", false, "Directly initiate tunnel from CLI")
	relayFlag := flag.String("relay", "", "Relay server endpoint (host:port)")
	pskFlag := flag.String("psk", "", "Pre-shared key")
	gameFlag := flag.String("game", "", "Target game ID (e.g. valorant, cs2, pubg)")
	regionFlag := flag.String("region", "asia-sg", "Target server region ID (e.g. asia-sg)")
	forceFlag := flag.Bool("force", false, "Force install routes immediately without waiting for game process")
	versionFlag := flag.Bool("version", false, "Print version")

	flag.Parse()
	transferSource := transferSourceArgument(flag.Args())

	if *versionFlag {
		fmt.Printf("Ethify v%s\n", version)
		return
	}
	if *restartAsAdminFlag {
		if err := waitForExistingInstanceShutdown(*httpFlag); err != nil {
			log.Fatalf("Elevated restart could not take over the existing Ethify instance: %v", err)
		}
	}

	// Detached background daemon mode
	if *daemonFlag || *daemonShortFlag {
		var filteredArgs []string
		for _, arg := range os.Args[1:] {
			if arg != "-daemon" && arg != "--daemon" && arg != "-d" && arg != "--d" {
				filteredArgs = append(filteredArgs, arg)
			}
		}
		exe, err := os.Executable()
		if err != nil {
			log.Fatalf("Failed to resolve executable path: %v", err)
		}
		cmd := exec.Command(exe, filteredArgs...)
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = nil
		if err := cmd.Start(); err != nil {
			log.Fatalf("Failed to start daemon: %v", err)
		}
		fmt.Printf("Ethify started in background (PID: %d)\n", cmd.Process.Pid)
		return
	}

	// Reuse a running service on any Ethify dashboard port, preferring elevated instances.
	if !*connectFlag && !*restartAsAdminFlag && !*serviceModeFlag {
		checkClient := &http.Client{Timeout: 400 * time.Millisecond}
		if serviceURL := findExistingEthifyDashboard(checkClient); serviceURL != "" {
			address := strings.TrimPrefix(serviceURL, "http://")
			log.Printf("[Ethify] Instance already running on %s. Opening dashboard...", serviceURL)
			if transferSource != "" {
				if err := forwardTorrentSource(address, transferSource); err != nil {
					log.Printf("[Ethify] Could not open torrent: %v", err)
				}
			}
			if !*noBrowserFlag {
				openDesktopWindow(serviceURL, false)
			}
			return
		}
	}

	// Locate profiles.json
	profilePath := *profileFlag
	if profilePath == "" {
		exe, _ := os.Executable()
		candidates := []string{
			filepath.Join(filepath.Dir(exe), "configs", "profiles.json"),
			"configs/profiles.json",
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				profilePath = c
				break
			}
		}
	}

	pm, err := profiles.NewManager(profilePath)
	if err != nil {
		log.Printf("[Warning] Failed loading profiles: %v", err)
	} else {
		cat := pm.Catalog()
		modeStr := "custom disk config"
		if profilePath == "" {
			modeStr = "embedded zero-config"
		}
		log.Printf("[Profiles] Loaded %d game profiles & %d configured relays (%s)", len(cat.Games), len(cat.Relays), modeStr)
	}

	engine, err := client.NewEngine(pm)
	if err != nil {
		log.Fatalf("Failed to initialize client engine: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigChan)

	// CLI Direct Mode
	if *connectFlag {
		if *relayFlag == "" || *pskFlag == "" {
			log.Fatalf("Error: -relay and -psk are required when using -connect")
		}
		log.Printf("Connecting via CLI to %s for game %s (%s)...", *relayFlag, *gameFlag, *regionFlag)
		if err := engine.Connect(*relayFlag, []byte(*pskFlag), *gameFlag, *regionFlag, *forceFlag); err != nil {
			log.Fatalf("Connection failed: %v", err)
		}

		go func() {
			sig := <-sigChan
			log.Printf("[Client] Received signal %v, disconnecting...", sig)
			_ = engine.Disconnect()
			cancel()
		}()
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				stats := engine.Stats()
				log.Printf("[Status] %s | Ping: %d ms | Up: %d KB/s | Down: %d KB/s | Routes: %d | GameActive: %v",
					stats.State, stats.PingMs, stats.UpRateBps/1024, stats.DownRateBps/1024, stats.RouteCount, stats.GameRunning)
			}
		}
	}

	// Web Dashboard Mode
	uiServer := client.NewUIServer(engine, pm, "")
	if transferSource != "" {
		forwardTorrentWhenReady(*httpFlag, transferSource)
	}

	serverErr := make(chan error, 1)
	if err := writeEthifyServiceAddress(*httpFlag); err != nil {
		log.Printf("[Ethify] Could not save local service address: %v", err)
	}
	go func() {
		serverErr <- uiServer.Start(*httpFlag)
	}()

	serverStopped := false
	if !*noBrowserFlag {
		time.Sleep(800 * time.Millisecond)
		openDesktopWindow(fmt.Sprintf("http://%s", *httpFlag), *restartAsAdminFlag, sigChan)
	} else {
		select {
		case sig := <-sigChan:
			log.Printf("[Client] Received signal %v, disconnecting...", sig)
		case err := <-serverErr:
			serverStopped = true
			if err != nil {
				log.Printf("[Client] Dashboard server failed: %v", err)
			}
		}
	}

	if err := engine.Disconnect(); err != nil {
		log.Printf("[Client] Disconnect on shutdown failed: %v", err)
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	if err := uiServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("[Client] Dashboard shutdown failed: %v", err)
	}
	cancel()
	if !serverStopped {
		if err := <-serverErr; err != nil {
			log.Printf("UI server failed: %v", err)
		}
	}
	log.Printf("==================================================")
	log.Printf("  Ethify v%s", version)
	log.Printf("  Dashboard: http://%s", *httpFlag)
	log.Printf("  [Notice] Educational & network research use only.")
	log.Printf("==================================================")

}

func hasArgument(args []string, target string) bool {
	for _, arg := range args {
		if arg == target {
			return true
		}
	}
	return false
}

func waitForExistingInstanceShutdown(address string) error {
	client := &http.Client{Timeout: 400 * time.Millisecond}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(fmt.Sprintf("http://%s/api/status", address))
		if err != nil {
			return nil
		}
		_ = response.Body.Close()
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("the existing instance did not release %s", address)
}
