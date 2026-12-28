package adminindex

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	w "golang.org/x/sys/windows"
)

// SHELLEXECUTEINFOW. We need hProcess to authenticate the connecting client
// and detect an early exit. No shell, user paths or file names in parameters.
type executeInfo struct {
	Size, Mask                        uint32
	Owner                             w.HWND
	Verb, File, Parameters, Directory *uint16
	Show                              int32
	Instance                          w.Handle
	IDList                            uintptr
	Class                             *uint16
	ClassKey                          w.Handle
	HotKey                            uint32
	Icon, Process                     w.Handle
}

var shellExecuteEx = w.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

func runAs(args []string) (w.Handle, error) {
	return launchSelf("runas", args)
}

func launchSelf(verb string, args []string) (w.Handle, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if e := w.CoInitializeEx(0, w.COINIT_APARTMENTTHREADED); e == nil || errors.Is(e, w.Errno(1)) {
		defer w.CoUninitialize()
	}
	const keepProcess = 0x40
	const noAsync = 0x100
	const noErrorUI = 0x400
	info := executeInfo{
		Mask: keepProcess | noAsync | noErrorUI,
		Verb: w.StringToUTF16Ptr(verb), File: w.StringToUTF16Ptr(exe),
		Parameters: w.StringToUTF16Ptr(strings.Join(args, " ")),
		Directory:  w.StringToUTF16Ptr(filepath.Dir(exe)), Show: w.SW_HIDE,
	}
	info.Size = uint32(unsafe.Sizeof(info))
	ok, _, e := shellExecuteEx.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 || info.Process == 0 {
		if errors.Is(e, w.ERROR_CANCELLED) {
			return 0, ErrCancelled
		}
		return 0, errExchange
	}
	return info.Process, nil
}
