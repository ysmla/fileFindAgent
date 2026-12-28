package file

import (
	"context"
	w "golang.org/x/sys/windows"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"
)

type batch struct {
	sync.Mutex
	paths            map[string]bool
	overflow, failed bool
}

func (b *batch) drain() (map[string]bool, bool, bool) {
	b.Lock()
	defer b.Unlock()
	paths, overflow := b.paths, b.overflow
	b.paths = nil
	b.overflow = false
	return paths, overflow, b.failed
}
func (b *batch) notify(root string, data []byte, c Config) {
	b.Lock()
	defer b.Unlock()
	if len(data) == 0 {
		b.overflow = true
		return
	}
	if b.paths == nil {
		b.paths = map[string]bool{}
	}
	for {
		if len(data) < 12 {
			b.overflow = true
			return
		}
		next, n := int(le.Uint32(data)), int(le.Uint32(data[8:]))
		if n <= 0 || n%2 != 0 || 12+n > len(data) || next != 0 && (next < 12+n || next > len(data)) {
			b.overflow = true
			return
		}
		name := w.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&data[12])), n/2))
		path := filepath.Join(root, name)
		if !within(path, root) || len(b.paths) >= 4096 {
			b.overflow = true
			return
		}
		if !within(strings.ToLower(path), strings.ToLower(c.CacheDir)) {
			b.paths[path] = false
		}
		if next == 0 {
			return
		}
		data = data[next:]
	}
}
func watch(ctx context.Context, wg *sync.WaitGroup, root string, v volume, c Config, b *batch) error {
	h, e := handle(root, w.FILE_LIST_DIRECTORY, shared, w.FILE_FLAG_BACKUP_SEMANTICS|w.FILE_FLAG_OVERLAPPED)
	if e != nil {
		return e
	}
	if !trusted(h, v, root) {
		w.CloseHandle(h)
		return ErrDenied
	}
	event, e := w.CreateEvent(nil, 1, 0, nil)
	if e != nil {
		w.CloseHandle(h)
		return e
	}
	ov := &w.Overlapped{HEvent: event}
	buf := make([]byte, 64<<10)
	start := func() error {
		w.ResetEvent(event)
		return w.ReadDirectoryChanges(h, &buf[0], uint32(len(buf)), true, w.FILE_NOTIFY_CHANGE_FILE_NAME|w.FILE_NOTIFY_CHANGE_DIR_NAME|w.FILE_NOTIFY_CHANGE_LAST_WRITE|w.FILE_NOTIFY_CHANGE_SIZE|w.FILE_NOTIFY_CHANGE_ATTRIBUTES|w.FILE_NOTIFY_CHANGE_SECURITY, nil, ov, 0)
	}
	if e = start(); e != nil && e != w.ERROR_IO_PENDING {
		w.CloseHandle(h)
		w.CloseHandle(event)
		return e
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer w.CloseHandle(h)
		defer w.CloseHandle(event)
		defer func() { b.Lock(); b.failed = true; b.Unlock() }()
		for {
			var n uint32
			if ctx.Err() != nil {
				w.CancelIoEx(h, ov)
				w.GetOverlappedResult(h, ov, &n, true)
				return
			}
			state, err := w.WaitForSingleObject(event, 100)
			if err != nil {
				w.CancelIoEx(h, ov)
				w.GetOverlappedResult(h, ov, &n, true)
				return
			}
			if state == uint32(w.WAIT_TIMEOUT) {
				continue
			}
			err = w.GetOverlappedResult(h, ov, &n, true)
			if err != nil && err != w.ERROR_NOTIFY_ENUM_DIR {
				return
			}
			b.notify(root, buf[:n], c)
			if err = start(); err != nil && err != w.ERROR_IO_PENDING {
				return
			}
		}
	}()
	return nil
}
