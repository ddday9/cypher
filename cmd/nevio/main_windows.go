package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"fyne.io/systray"
	"github.com/ddday9/cypher/internal/gui"
	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

var (
	//go:embed assets/tray_on.ico
	trayOn []byte
	//go:embed assets/tray_off.ico
	trayOff []byte
)

var (
	user32            = windows.NewLazySystemDLL("user32.dll")
	procShowWindow    = user32.NewProc("ShowWindow")
	procSetForeground = user32.NewProc("SetForegroundWindow")
	procMessageBoxW   = user32.NewProc("MessageBoxW")
)

const (
	swRestore = 9
	mbIconErr = 0x10
)

func showError(msg string) {
	t, _ := windows.UTF16PtrFromString("nevio")
	m, _ := windows.UTF16PtrFromString(msg)
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), mbIconErr)
}

func openBrowser(url string) {
	verb, _ := windows.UTF16PtrFromString("open")
	u, _ := windows.UTF16PtrFromString(url)
	windows.ShellExecute(0, verb, u, nil, nil, windows.SW_SHOWNORMAL)
}

// window manages the single WebView2 window; closing it hides the app to
// the tray, and it is recreated on demand.
type window struct {
	mu   sync.Mutex
	w    webview2.WebView
	srv  *gui.Server
	data string
}

func (win *window) open() {
	win.mu.Lock()
	if win.w != nil {
		w := win.w
		win.mu.Unlock()
		w.Dispatch(func() {
			hwnd := uintptr(w.Window())
			procShowWindow.Call(hwnd, swRestore)
			procSetForeground.Call(hwnd)
		})
		return
	}
	go func() {
		runtime.LockOSThread()
		w := webview2.NewWithOptions(webview2.WebViewOptions{
			AutoFocus: true,
			DataPath:  win.data,
			WindowOptions: webview2.WindowOptions{
				Title: "nevio", Width: 430, Height: 780, Center: true, IconId: 1,
			},
		})
		if w == nil {
			win.mu.Unlock()
			slog.Warn("WebView2 is not available, opening the browser")
			openBrowser(win.srv.URL())
			return
		}
		win.w = w
		win.mu.Unlock()
		hwnd := windows.HWND(uintptr(w.Window()))
		paintTitleBar(hwnd, "#20364a", true) // the night sky, until the page tells otherwise
		w.Bind("nevioBars", func(color string, dark bool) { paintTitleBar(hwnd, color, dark) })
		w.Navigate(win.srv.URL())
		w.Run()
		win.mu.Lock()
		win.w = nil
		win.mu.Unlock()
		w.Destroy()
	}()
}

func (win *window) close() {
	win.mu.Lock()
	w := win.w
	win.mu.Unlock()
	if w != nil {
		w.Dispatch(w.Terminate)
	}
}

// paintTitleBar gives the title bar the colour of the top of the page. The
// colour needs Windows 11, the dark variant Windows 10 20H1; older systems
// refuse the attribute and keep their own title bar.
func paintTitleBar(hwnd windows.HWND, color string, dark bool) {
	var r, g, b, on uint32
	if _, err := fmt.Sscanf(color, "#%02x%02x%02x", &r, &g, &b); err != nil {
		return
	}
	if dark {
		on = 1
	}
	bgr := b<<16 | g<<8 | r // COLORREF
	windows.DwmSetWindowAttribute(hwnd, windows.DWMWA_USE_IMMERSIVE_DARK_MODE, unsafe.Pointer(&on), 4)
	windows.DwmSetWindowAttribute(hwnd, windows.DWMWA_CAPTION_COLOR, unsafe.Pointer(&bgr), 4)
}

// setDPIAware keeps the window sharp on scaled displays even when the
// executable has no manifest (per-monitor v2, falling back to system aware).
func setDPIAware() {
	if p := user32.NewProc("SetProcessDpiAwarenessContext"); p.Find() == nil {
		const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
		if r, _, _ := p.Call(perMonitorV2); r != 0 {
			return
		}
	}
	if p := user32.NewProc("SetProcessDPIAware"); p.Find() == nil {
		p.Call()
	}
}

func runUI(app *gui.App, srv *gui.Server, minimized, browser bool) {
	runtime.LockOSThread()
	setDPIAware()
	// WebView2 is white until the page is drawn; this is the page's sky.
	os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", "FF20364A")
	win := &window{srv: srv, data: gui.DataDir() + `\webview2`}
	show := win.open
	if browser {
		show = func() { openBrowser(srv.URL()) }
	}
	srv.OnShow = show
	srv.OnQuit = systray.Quit

	systray.Run(func() {
		systray.SetIcon(trayOff)
		systray.SetTooltip("nevio: не подключено")
		systray.SetOnTapped(show)
		mOpen := systray.AddMenuItem("Открыть nevio", "")
		mToggle := systray.AddMenuItem("Подключить", "")
		mTUN := systray.AddMenuItemCheckbox("Весь трафик (TUN)", "", app.Settings().Mode == "tun")
		systray.AddSeparator()
		mQuit := systray.AddMenuItem("Выход", "")

		go func() {
			for {
				select {
				case <-mOpen.ClickedCh:
					show()
				case <-mToggle.ClickedCh:
					go func() {
						err := app.Toggle(context.Background())
						if err != nil && !errors.Is(err, context.Canceled) {
							slog.Error("tray toggle", "err", err)
							show() // the window explains what went wrong
						}
					}()
				case <-mTUN.ClickedCh:
					mode := "tun"
					if mTUN.Checked() {
						mode = "proxy"
					}
					app.SetMode(mode)
					go func() {
						err := app.Reconnect(context.Background())
						if err != nil && !errors.Is(err, context.Canceled) {
							slog.Error("tray mode", "err", err)
							show()
						}
					}()
				case <-mQuit.ClickedCh:
					systray.Quit()
					return
				}
			}
		}()
		go func() { // keep the tray in sync with the state
			last := ""
			for range time.Tick(time.Second) {
				on, tip := app.Connected(), "nevio: не подключено"
				works := on && !app.ServerProblem()
				switch {
				case on && !works:
					tip = "nevio: сервер не отвечает"
				case on:
					tip = "nevio: подключено"
				case errors.Is(app.LastError(), gui.ErrNeedElevation):
					tip = "nevio: нужны права администратора"
				case app.LastError() != nil:
					tip = "nevio: не получилось подключиться"
				}
				if app.Settings().Mode == "tun" {
					mTUN.Check()
				} else {
					mTUN.Uncheck()
				}
				if tip == last {
					continue
				}
				if last == "" && minimized && errors.Is(app.LastError(), gui.ErrNeedElevation) {
					// Started with Windows, which gives no administrator
					// rights: without the window nobody would notice that
					// the VPN is off.
					show()
				}
				last = tip
				systray.SetTooltip(tip)
				if works {
					systray.SetIcon(trayOn)
				} else {
					systray.SetIcon(trayOff)
				}
				if on {
					mToggle.SetTitle("Отключить")
				} else {
					mToggle.SetTitle("Подключить")
				}
			}
		}()
		if !minimized {
			show()
		}
	}, func() {
		win.close()
	})
}
