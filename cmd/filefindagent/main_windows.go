package main

import (
	_ "embed"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"filefindagent"
	"filefindagent/internal/adminindex"
	"filefindagent/internal/app"
	"filefindagent/internal/file"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

const product = "FileFindAgent"

//go:embed icon.png
var icon []byte

//go:embed warning.png
var warningIcon []byte

func main() {
	// The one-shot helper runs before single-instance handling and never
	// starts a window, accesses credentials, or connects to Weixin.
	if len(os.Args) > 1 && os.Args[1] == adminindex.Mode {
		if adminindex.RunHelper(os.Args[1:], file.ScanSupplement) != nil {
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		alert(err.Error())
		os.Exit(1)
	}
}

func run() error {
	if !webViewInstalled() {
		return errors.New("缺少 Microsoft Edge WebView2 运行时。请安装微软 WebView2 Evergreen Runtime 后再启动。")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	// Never allow an inherited Wails development environment to replace
	// the packaged UI, even for a local source build.
	_ = os.Unsetenv("FRONTEND_DEVSERVER_URL")
	var current atomic.Pointer[application.WebviewWindow]
	restore := func() {
		if win := current.Load(); win != nil {
			application.InvokeAsync(func() {
				win.Show()
				if win.IsMinimised() {
					win.Restore()
				}
				win.Focus()
			})
		}
	}
	host := application.New(application.Options{
		Name: product, Icon: icon, LogLevel: slog.LevelError,
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:               "cc.filefindagent.desktop",
			OnSecondInstanceLaunch: func(application.SecondInstanceData) { restore() },
		},
		Windows: application.WindowsOptions{
			DisableQuitOnLastWindowClosed: true,
			WebviewUserDataPath:           filepath.Join(cache, product, "WebView2"),
		},
		Assets: application.AssetOptions{
			Handler:    application.AssetFileServerFS(filefindagent.Assets()),
			Middleware: localOnly, DisableLogging: true,
		},
	})
	// The single-instance lock must be held before we open the WeChat store.
	backend, err := app.New()
	if err != nil {
		return err
	}
	defer backend.Close()
	host.RegisterService(application.NewService(&app.Bridge{App: backend}))
	win := host.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: product, Name: "main", Width: 1050, Height: 720,
		MinWidth: 840, MinHeight: 600, URL: "/", Hidden: backend.StartHidden(),
		BackgroundColour: application.NewRGB(249, 251, 251),
		JS:               navigationGuard,
	})
	current.Store(win)
	win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if host.Context().Err() == nil {
			e.Cancel()
			win.Hide()
		}
	})
	backend.SetDesktop(desktop(host, win, restore))
	attachTray(host, backend, win, restore)
	host.OnShutdown(func() {
		current.Store(nil)
		backend.Close()
	})
	return host.Run()
}

// The UI has no links, popups, form submissions or file drop navigation.
// navigation.navigate also catches same-window location changes.
const navigationGuard = `
window.open = () => null;
for (const name of ["dragover", "drop", "submit"]) {
  window.addEventListener(name, event => event.preventDefault(), true);
}
for (const name of ["click", "auxclick"]) {
  window.addEventListener(name, event => {
    if (event.target.closest?.("a[href]")) event.preventDefault();
  }, true);
}
window.navigation?.addEventListener("navigate", event => {
  if (event.cancelable && new URL(event.destination.url).origin !== location.origin) {
    event.preventDefault();
  }
});
`

// Wails serves the embedded assets at http://wails.localhost in WebView2.
// Reject requests from other pages before they reach the runtime or bindings.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin, site := r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site")
		if r.Host != "wails.localhost" || (origin != "" && origin != "http://wails.localhost") ||
			(site != "" && site != "none" && site != "same-origin") {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; object-src 'none'; frame-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		next.ServeHTTP(w, r)
	})
}

func attachTray(host *application.App, backend *app.App, win *application.WebviewWindow, restore func()) {
	tray := host.SystemTray.New().SetIcon(icon).OnClick(restore)
	tray.SetTooltip(product)
	menu := host.NewMenu()
	menu.Add("打开主窗口").OnClick(func(*application.Context) { restore() })
	pause := menu.Add("暂停微信服务").OnClick(func(*application.Context) {
		go func() {
			if err := backend.TogglePause(); err != nil {
				alert("切换微信服务状态失败，请在概览中重试。")
			}
		}()
	})
	menu.Add("设置").OnClick(func(*application.Context) {
		restore()
		win.ExecJS("window.dispatchEvent(new Event('filefindagent:settings'))")
	})
	menu.AddSeparator()
	menu.Add("退出程序").OnClick(func(*application.Context) { host.Quit() })
	tray.SetMenu(menu)
	host.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			var last string
			for {
				status := backend.TrayStatus()
				if status != last {
					last = status
					paused := backend.Paused()
					application.InvokeAsync(func() {
						if host.Context().Err() != nil {
							return
						}
						tray.SetTooltip(product + " · " + status)
						if strings.Contains(status, "断线") || strings.Contains(status, "失效") || strings.Contains(status, "不可用") {
							tray.SetIcon(warningIcon)
						} else {
							tray.SetIcon(icon)
						}
						if paused {
							pause.SetLabel("恢复微信服务")
						} else {
							pause.SetLabel("暂停微信服务")
						}
					})
				}
				select {
				case <-host.Context().Done():
					return
				case <-ticker.C:
				}
			}
		}()
	})
}
