package ntfs

import (
	"context"
	"encoding/gob"
	w "golang.org/x/sys/windows"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"time"
	"unsafe"
)

var instancePattern = regexp.MustCompile("^[a-zA-Z0-9_-]{1,48}$")

func pipeName(instance string) *uint16 {
	return w.StringToUTF16Ptr(`\\.\pipe\FileFindAgent-` + instance)
}
func pipeFile(h w.Handle) *os.File {
	f := os.NewFile(uintptr(h), "metadata")
	f.SetDeadline(time.Now().Add(2 * time.Minute))
	return f
}
func Request(ctx context.Context, instance string, c Cursor) (Reply, error) {
	var r Reply
	if !instancePattern.MatchString(instance) {
		return r, invalid
	}
	// A single-instance server may still be releasing the previous MFT
	// response when the first USN poll arrives.
	var h w.Handle
	var e error
	for attempt := 0; attempt < 40; attempt++ {
		h, e = w.CreateFile(pipeName(instance), w.FILE_READ_DATA|w.FILE_WRITE_DATA|w.READ_CONTROL|w.SYNCHRONIZE, 0, nil, w.OPEN_EXISTING, w.FILE_FLAG_OVERLAPPED|w.SECURITY_SQOS_PRESENT|w.SECURITY_IMPERSONATION, 0)
		if e != w.ERROR_PIPE_BUSY {
			break
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	if e != nil {
		return r, e
	}
	f := pipeFile(h)
	defer f.Close()
	stop := context.AfterFunc(ctx, func() { f.Close() })
	defer stop()
	sd, e := w.GetSecurityInfo(h, w.SE_KERNEL_OBJECT, w.OWNER_SECURITY_INFORMATION)
	if e != nil {
		return r, e
	}
	owner, _, e := sd.Owner()
	if e != nil || !owner.IsWellKnown(w.WinLocalSystemSid) {
		return r, invalid
	}
	if e = binaryWrite(f, c); e != nil {
		return r, e
	}
	if e = gob.NewDecoder(io.LimitReader(f, 512<<20)).Decode(&r); e != nil {
		return r, e
	}
	if r.Cursor.Journal == 0 {
		return r, invalid
	}
	_, e = f.Write([]byte{1})
	return r, e
}
func binaryWrite(f *os.File, c Cursor) error {
	var buf [16]byte
	le.PutUint64(buf[:], c.Journal)
	le.PutUint64(buf[8:], c.Next)
	_, e := f.Write(buf[:])
	return e
}

var impersonate = w.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient")

func asCaller(h w.Handle, sid string, fn func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ok, _, e := impersonate.Call(uintptr(h))
	if ok == 0 {
		return e
	}
	defer func() {
		if w.RevertToSelf() != nil {
			os.Exit(1)
		}
	}()
	u, e := w.GetCurrentThreadToken().GetTokenUser()
	if e != nil || u.User.Sid.String() != sid {
		return invalid
	}
	return fn()
}
func serve(ctx context.Context, h w.Handle, f *os.File, sid string, roots []string) error {
	if e := f.SetDeadline(time.Now().Add(2 * time.Minute)); e != nil {
		return e
	}
	var b [16]byte
	if _, e := io.ReadFull(f, b[:]); e != nil {
		return e
	}
	if e := asCaller(h, sid, func() error { return nil }); e != nil {
		return e
	}
	drive := filepath.VolumeName(roots[0])
	vol, e := w.CreateFile(w.StringToUTF16Ptr(`\\.\`+drive), w.GENERIC_READ, 7, nil, w.OPEN_EXISTING, 0, 0)
	if e != nil {
		return e
	}
	r, e := collect(ctx, vol, Cursor{le.Uint64(b[:]), le.Uint64(b[8:])})
	w.CloseHandle(vol)
	if e != nil {
		return e
	}
	if len(r.Hints) > 100000 {
		// A full-volume response is exceptional. Release the MFT and gob buffers
		// before the next (normally tiny) journal poll.
		defer debug.FreeOSMemory()
	}
	if e = asCaller(h, sid, func() error {
		return filterWorkers(ctx, &r, roots, func(fn func() error) error { return asCaller(h, sid, fn) })
	}); e != nil {
		return e
	}
	if e = gob.NewEncoder(f).Encode(r); e != nil {
		return e
	}
	_, e = io.ReadFull(f, b[:1])
	return e
}
func listen(ctx context.Context, h w.Handle) error {
	ev, e := w.CreateEvent(nil, 1, 0, nil)
	if e != nil {
		return e
	}
	defer w.CloseHandle(ev)
	ov := &w.Overlapped{HEvent: ev | 1}
	e = w.ConnectNamedPipe(h, ov)
	if e == w.ERROR_PIPE_CONNECTED {
		return nil
	}
	if e != w.ERROR_IO_PENDING {
		return e
	}
	var n uint32
	for ctx.Err() == nil {
		state, e := w.WaitForSingleObject(ev, 150)
		if e != nil {
			break
		}
		if state != uint32(w.WAIT_TIMEOUT) {
			return w.GetOverlappedResult(h, ov, &n, true)
		}
	}
	w.CancelIoEx(h, ov)
	w.GetOverlappedResult(h, ov, &n, true)
	return invalid
}

// Windows also checks FILE_READ_ATTRIBUTES on the client open. Avoid
// generic write, which includes FILE_CREATE_PIPE_INSTANCE on a pipe.
func pipeSDDL(sid string) string { return "O:SYD:P(A;;GA;;;SY)(A;;0x120083;;;" + sid + ")" }

// Run serves one administrator-configured local NTFS volume per instance.
func Run(ctx context.Context, instance, sid string, roots []string) error {
	if !instancePattern.MatchString(instance) || len(roots) == 0 {
		return invalid
	}
	account, e := w.StringToSid(sid)
	if e != nil || account.String() != sid {
		return invalid
	}
	for _, p := range roots {
		if !filepath.IsAbs(p) || len(filepath.VolumeName(p)) != 2 || filepath.Clean(p) != p || p[:2] != roots[0][:2] {
			return invalid
		}
	}
	if w.GetDriveType(w.StringToUTF16Ptr(roots[0][:3])) != w.DRIVE_FIXED {
		return invalid
	}
	sd, e := w.SecurityDescriptorFromString(pipeSDDL(sid))
	if e != nil {
		return e
	}
	sa := &w.SecurityAttributes{Length: uint32(unsafe.Sizeof(w.SecurityAttributes{})), SecurityDescriptor: sd}
	h, e := w.CreateNamedPipe(pipeName(instance), w.PIPE_ACCESS_DUPLEX|w.FILE_FLAG_OVERLAPPED|w.FILE_FLAG_FIRST_PIPE_INSTANCE, w.PIPE_REJECT_REMOTE_CLIENTS, 1, 65536, 64, 0, sa)
	if e != nil {
		return e
	}
	// Keep the first instance alive between requests. ConnectNamedPipe uses
	// the low event bit to keep its OVERLAPPED out of Go's completion port.
	f := pipeFile(h)
	defer f.Close()
	stop := context.AfterFunc(ctx, func() { f.SetDeadline(time.Now()) })
	defer stop()
	for ctx.Err() == nil {
		if e = listen(ctx, h); e != nil {
			w.DisconnectNamedPipe(h)
			continue
		}
		_ = serve(ctx, h, f, sid, roots)
		w.DisconnectNamedPipe(h)
	}
	return nil
}
