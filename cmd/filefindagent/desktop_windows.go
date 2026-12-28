package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"filefindagent/internal/app"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func desktop(host *application.App, win *application.WebviewWindow, restore func()) app.Desktop {
	// File actions hold the application's command lock. Do not let teardown
	// wait for a command which itself is waiting for a stopped message loop.
	onUI := func(fn func() error) error {
		done := make(chan error, 1)
		application.InvokeAsync(func() {
			if host.Context().Err() == nil {
				done <- fn()
			}
		})
		select {
		case err := <-done:
			return err
		case <-host.Context().Done():
			return host.Context().Err()
		}
	}
	// Toast registration is optional. Initialise on the UI thread on first
	// use, without publishing the generic notification service to JavaScript.
	var toast *notifications.NotificationService
	notify := func(title, text string) {
		application.InvokeAsync(func() {
			if host.Context().Err() != nil {
				return
			}
			if toast == nil {
				n := notifications.New()
				if n.ServiceStartup(host.Context(), application.ServiceOptions{}) != nil {
					return
				}
				n.OnNotificationResponse(func(notifications.NotificationResult) { restore() })
				host.OnShutdown(func() { _ = n.ServiceShutdown() })
				toast = n
			}
			_ = toast.SendNotification(notifications.NotificationOptions{
				ID: fmt.Sprint(time.Now().UnixNano()), Title: title, Body: text,
			})
		})
	}
	return app.Desktop{
		PickFolder: func() (string, error) {
			return host.Dialog.OpenFile().AttachToWindow(win).SetTitle("选择本地文件夹").
				CanChooseFiles(false).CanChooseDirectories(true).PromptForSingleSelection()
		},
		Open: openFile, AutoStart: setAutoStart, Notify: notify,
		Reveal: func(path string) error {
			return onUI(func() error { return revealFile(path) })
		},
		Copy: func(path string) error {
			return onUI(func() error {
				if !host.Clipboard.SetText(path) {
					return errors.New("暂时无法使用剪贴板")
				}
				return nil
			})
		},
	}
}

func alert(text string) {
	_, _ = windows.MessageBox(0, windows.StringToUTF16Ptr(strings.ReplaceAll(text, "\x00", "")),
		windows.StringToUTF16Ptr(product), windows.MB_ICONERROR|windows.MB_OK)
}

func webViewInstalled() bool {
	const path = `SOFTWARE\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`
	for _, root := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER} {
		key, err := registry.OpenKey(root, path, registry.QUERY_VALUE|registry.WOW64_32KEY)
		if err != nil {
			continue
		}
		version, _, err := key.GetStringValue("pv")
		key.Close()
		if err == nil && version != "" && version != "0.0.0.0" {
			return true
		}
	}
	return false
}

func setAutoStart(enabled bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !enabled {
		if err := k.DeleteValue(product); !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue(product, `"`+exe+`"`)
}

// Desktop operations receive a verified, local path from App only, never a
// model-supplied command. Use the Windows shell's Unicode APIs and no shell
// command string, including for names with commas or whitespace.
func localPath(path string) bool {
	return filepath.IsAbs(path) && len(filepath.VolumeName(path)) == 2 &&
		!strings.ContainsAny(path[2:], ":\x00")
}

func openFile(path string) error {
	if !localPath(path) {
		return errors.New("仅允许打开本地文件")
	}
	return windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(path), nil, nil, windows.SW_SHOWNORMAL)
}

var (
	shell32    = windows.NewLazySystemDLL("shell32.dll")
	createPIDL = shell32.NewProc("ILCreateFromPathW")
	freePIDL   = shell32.NewProc("ILFree")
	selectPIDL = shell32.NewProc("SHOpenFolderAndSelectItems")
)

func revealFile(path string) error {
	if !localPath(path) {
		return errors.New("仅允许定位本地文件")
	}
	item, _, _ := createPIDL.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(path))))
	if item == 0 {
		return errors.New("找不到此文件")
	}
	defer freePIDL.Call(item)
	if hr, _, _ := selectPIDL.Call(item, 0, 0, 0); int32(hr) < 0 {
		return errors.New("无法在资源管理器中显示文件")
	}
	return nil
}
