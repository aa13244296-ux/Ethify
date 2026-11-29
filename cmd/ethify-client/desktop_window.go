//go:build cgo || windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/gen2brain/beeep"
	"github.com/getlantern/systray"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type DesktopBridge struct {
	ctx          context.Context
	ctxReady     chan struct{}
	dashboardURL string
	httpAddress  string
	quitting     atomic.Bool
}

func (b *DesktopBridge) runtimeContext() context.Context {
	if b.ctxReady != nil {
		<-b.ctxReady
	}
	return b.ctx
}

func (b *DesktopBridge) Minimize() {
	wailsruntime.WindowMinimise(b.runtimeContext())
}

func (b *DesktopBridge) ToggleMaximize() {
	wailsruntime.WindowToggleMaximise(b.runtimeContext())
}

func (b *DesktopBridge) Hide() {
	wailsruntime.WindowHide(b.runtimeContext())
}

func (b *DesktopBridge) Quit() {
	b.quitting.Store(true)
	wailsruntime.Quit(b.runtimeContext())
}

func (b *DesktopBridge) RestartAsAdministrator() error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if err := restartAsAdministrator(executable, b.httpAddress); err != nil {
		return err
	}
	request, err := http.NewRequest(http.MethodPost, b.dashboardURL+"/api/shutdown", nil)
	if err != nil {
		return err
	}
	request.Header.Set("X-Ethify-Request", "1")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("request existing Ethify instance to shut down: %s", response.Status)
	}
	b.quitting.Store(true)
	wailsruntime.Quit(b.runtimeContext())
	return nil
}

func (b *DesktopBridge) PickDirectory() (string, error) {
	return wailsruntime.OpenDirectoryDialog(b.runtimeContext(), wailsruntime.OpenDialogOptions{
		Title:                "Choose download folder",
		CanCreateDirectories: true,
	})
}

func (b *DesktopBridge) PickTorrentFile() (string, error) {
	return wailsruntime.OpenFileDialog(b.runtimeContext(), wailsruntime.OpenDialogOptions{
		Title:   "Open torrent file",
		Filters: []wailsruntime.FileFilter{{DisplayName: "Torrent files (*.torrent)", Pattern: "*.torrent"}},
	})
}

func (b *DesktopBridge) Notify(title, message string) error {
	return beeep.Notify(title, message, nil)
}

func openDesktopWindow(dashboardURL string, skipSingleInstance bool, shutdownSignals ...<-chan os.Signal) {
	target, err := url.Parse(dashboardURL)
	if err != nil {
		log.Printf("[Desktop] Invalid dashboard URL: %v", err)
		return
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		log.Printf("[Desktop] Dashboard request failed: %v", err)
		w.WriteHeader(502)
	}

	bridge := &DesktopBridge{
		ctxReady:     make(chan struct{}),
		dashboardURL: strings.TrimRight(target.String(), "/"),
		httpAddress:  target.Host,
	}
	var singleInstanceLock *options.SingleInstanceLock
	if !skipSingleInstance {
		singleInstanceLock = &options.SingleInstanceLock{
			UniqueId: "org.ethify.desktop",
			OnSecondInstanceLaunch: func(data options.SecondInstanceData) {
				go func() {
					ctx := bridge.runtimeContext()
					wailsruntime.WindowShow(ctx)
					if source := transferSourceArgument(data.Args); source != "" {
						if err := forwardTorrentSource(target.Host, source); err != nil {
							log.Printf("[Desktop] Could not open torrent from second launch: %v", err)
						}
					}
				}()
			},
		}
	}
	err = wails.Run(&options.App{
		Title:              "Ethify",
		Width:              1280,
		Height:             820,
		MinWidth:           840,
		MinHeight:          560,
		Frameless:          true,
		HideWindowOnClose:  true,
		BackgroundColour:   options.NewRGB(7, 11, 20),
		AssetServer:        &assetserver.Options{Handler: proxy},
		Bind:               []interface{}{bridge},
		SingleInstanceLock: singleInstanceLock,
		OnStartup: func(ctx context.Context) {
			bridge.ctx = ctx
			close(bridge.ctxReady)
			startTray(bridge)
			if len(shutdownSignals) > 0 && shutdownSignals[0] != nil {
				go func() {
					select {
					case <-ctx.Done():
					case <-shutdownSignals[0]:
						bridge.Quit()
					}
				}()
			}
		},
		OnBeforeClose: func(ctx context.Context) bool {
			if bridge.quitting.Load() {
				return false
			}
			wailsruntime.WindowHide(ctx)
			return true
		},
		OnShutdown: func(context.Context) {
			systray.Quit()
		},
	})
	if err != nil {
		log.Printf("[Desktop] Could not start native window: %v", err)
	}
}

func startTray(bridge *DesktopBridge) {
	systray.Register(func() {
		systray.SetIcon(trayIcon())
		systray.SetTitle("Ethify")
		systray.SetTooltip("Ethify download manager")
		openItem := systray.AddMenuItem("Open Ethify", "Show the Ethify window")
		systray.AddSeparator()
		resumeItem := systray.AddMenuItem("Resume All", "Resume paused transfers")
		pauseItem := systray.AddMenuItem("Pause All", "Pause active transfers")
		systray.AddSeparator()
		quitItem := systray.AddMenuItem("Quit", "Close Ethify")
		go func() {
			for {
				select {
				case <-openItem.ClickedCh:
					wailsruntime.WindowShow(bridge.runtimeContext())
				case <-resumeItem.ClickedCh:
					ctx := bridge.runtimeContext()
					wailsruntime.EventsEmit(ctx, "ethify:tray-action", "resume-all")
					wailsruntime.WindowShow(ctx)
				case <-pauseItem.ClickedCh:
					wailsruntime.EventsEmit(bridge.runtimeContext(), "ethify:tray-action", "pause-all")
				case <-quitItem.ClickedCh:
					bridge.Quit()
				}
			}
		}()
	}, func() {})
}

func trayIcon() []byte {
	if runtime.GOOS == "windows" {
		if executable, err := os.Executable(); err == nil {
			for _, path := range []string{
				filepath.Join(filepath.Dir(executable), "icon.ico"),
				filepath.Join(filepath.Dir(executable), "assets", "icon.ico"),
				filepath.Join("assets", "icon.ico"),
			} {
				if icon, err := os.ReadFile(path); err == nil {
					return icon
				}
			}
		}
	}
	const size = 32
	icon := image.NewRGBA(image.Rect(0, 0, size, size))
	drawRect(icon, 0, 0, size, size, color.RGBA{R: 13, G: 28, B: 40, A: 255})
	drawRect(icon, 7, 7, 22, 10, color.RGBA{R: 91, G: 222, B: 208, A: 255})
	drawRect(icon, 7, 14, 19, 17, color.RGBA{R: 91, G: 222, B: 208, A: 255})
	drawRect(icon, 7, 22, 22, 25, color.RGBA{R: 91, G: 222, B: 208, A: 255})
	drawRect(icon, 21, 13, 26, 19, color.RGBA{R: 105, G: 237, B: 176, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, icon); err != nil {
		log.Printf("[Tray] Could not encode icon: %v", err)
		return nil
	}
	return encoded.Bytes()
}

func drawRect(img *image.RGBA, left, top, right, bottom int, fill color.RGBA) {
	for y := top; y < bottom; y++ {
		for x := left; x < right; x++ {
			img.SetRGBA(x, y, fill)
		}
	}
}
