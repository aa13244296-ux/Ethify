package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	nativeHostMaxMessageSize = 1 << 20
	ethifyDashboardPortFirst = 18889
	ethifyDashboardPortLast  = 18899
)

func nativeMessagingHostRequested(args []string) bool {
	for _, arg := range args {
		if arg == "--native-host" || strings.HasPrefix(arg, "--parent-window=") {
			return true
		}
	}
	return false
}

type nativeHostRequest struct {
	Action string `json:"action"`
}

type nativeHostResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	URL   string `json:"url,omitempty"`
}

func runNativeMessagingHost() error {
	for {
		var size uint32
		if err := binary.Read(os.Stdin, binary.LittleEndian, &size); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read native message length: %w", err)
		}
		if size == 0 || size > nativeHostMaxMessageSize {
			return fmt.Errorf("native message size %d is invalid", size)
		}
		payload := make([]byte, size)
		if _, err := io.ReadFull(os.Stdin, payload); err != nil {
			return fmt.Errorf("read native message: %w", err)
		}
		var request nativeHostRequest
		if err := json.Unmarshal(payload, &request); err != nil {
			return writeNativeHostResponse(nativeHostResponse{Error: "invalid native-host request"})
		}
		if request.Action != "ensure-running" {
			if err := writeNativeHostResponse(nativeHostResponse{Error: "unsupported native-host action"}); err != nil {
				return err
			}
			continue
		}
		serviceURL, err := ensureEthifyService()
		if err != nil {
			if writeErr := writeNativeHostResponse(nativeHostResponse{Error: err.Error()}); writeErr != nil {
				return writeErr
			}
			continue
		}
		if err := writeNativeHostResponse(nativeHostResponse{OK: true, URL: serviceURL}); err != nil {
			return err
		}
	}
}

func writeNativeHostResponse(response nativeHostResponse) error {
	payload, err := json.Marshal(response)
	if err != nil {
		return fmt.Errorf("encode native-host response: %w", err)
	}
	if len(payload) > nativeHostMaxMessageSize {
		return errors.New("native-host response exceeds the message limit")
	}
	if err := binary.Write(os.Stdout, binary.LittleEndian, uint32(len(payload))); err != nil {
		return fmt.Errorf("write native-host response length: %w", err)
	}
	if _, err := os.Stdout.Write(payload); err != nil {
		return fmt.Errorf("write native-host response: %w", err)
	}
	return nil
}

func ensureEthifyService() (string, error) {
	client := &http.Client{Timeout: 250 * time.Millisecond}
	if serviceURL := findEthifyService(client); serviceURL != "" {
		return serviceURL, nil
	}
	address, err := availableEthifyAddress()
	if err != nil {
		return "", err
	}
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate Ethify executable: %w", err)
	}
	command := exec.Command(executable, "--daemon", "--no-browser", "--http", address)
	command.Stdin = nil
	command.Stdout = nil
	command.Stderr = nil
	if err := command.Start(); err != nil {
		return "", fmt.Errorf("start Ethify: %w", err)
	}
	if err := command.Process.Release(); err != nil {
		return "", fmt.Errorf("release Ethify process: %w", err)
	}

	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if ethifyServiceReady(client, ethifyDashboardURL(address)) {
			return ethifyDashboardURL(address), nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return "", errors.New("ethify did not start its local service")
}

func findEthifyService(client *http.Client) string {
	for port := ethifyDashboardPortFirst; port <= ethifyDashboardPortLast; port++ {
		serviceURL := ethifyDashboardURL(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if ethifyServiceReady(client, serviceURL) {
			return serviceURL
		}
	}
	return ""
}

func ethifyDashboardURL(address string) string {
	return "http://" + address
}

func availableEthifyAddress() (string, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("find a local Ethify port: %w", err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return "", fmt.Errorf("release local Ethify port: %w", err)
	}
	return address, nil
}

func ethifyServiceReady(client *http.Client, serviceURL string) bool {
	response, err := client.Get(serviceURL + "/api/browser-integration")
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}
