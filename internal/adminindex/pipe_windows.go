// Package adminindex exchanges a single bounded metadata request with a
// UAC-approved copy of the current binary. The desktop owns the pipe. The
// helper has no write access to desktop state and never starts Wails or Send.
package adminindex

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unsafe"

	w "golang.org/x/sys/windows"
)

const (
	Mode       = "--index-once"
	maxRequest = 4 << 20
	maxReply   = 256 << 20
	Timeout    = 5 * time.Minute
)

var (
	ErrCancelled = errors.New("已取消管理员授权，普通索引保持可用。")
	errExchange  = errors.New("管理员补充扫描未完成，请检查权限或稍后重试。")
	validName    = regexp.MustCompile("^[A-Z2-7]{26}$")
)

func pipeName(name string) *uint16 { return w.StringToUTF16Ptr(`\\.\pipe\FileFindAgent-Index-` + name) }

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func writePacket(f io.Writer, data []byte, limit int) error {
	if len(data) == 0 || len(data) > limit {
		return errExchange
	}
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], uint32(len(data)))
	if _, err := f.Write(b[:]); err != nil {
		return err
	}
	_, err := f.Write(data)
	return err
}
func readPacket(f io.Reader, limit int) ([]byte, error) {
	var b [4]byte
	if _, err := io.ReadFull(f, b[:]); err != nil {
		return nil, err
	}
	n := int(binary.LittleEndian.Uint32(b[:]))
	if n < 1 || n > limit {
		return nil, errExchange
	}
	data := make([]byte, n)
	_, err := io.ReadFull(f, data)
	return data, err
}

// Perform the overlapped connect before handing the pipe to the Go poller.
func connect(ctx context.Context, h, process w.Handle) error {
	ev, err := w.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer w.CloseHandle(ev)
	ov := &w.Overlapped{HEvent: ev}
	err = w.ConnectNamedPipe(h, ov)
	if err == nil || err == w.ERROR_PIPE_CONNECTED {
		return nil
	}
	if err != w.ERROR_IO_PENDING {
		return err
	}
	var done uint32
	for ctx.Err() == nil {
		state, err := w.WaitForMultipleObjects([]w.Handle{ev, process}, false, 100)
		if err != nil {
			break
		}
		if state == w.WAIT_OBJECT_0 {
			return w.GetOverlappedResult(h, ov, &done, true)
		}
		if state != uint32(w.WAIT_TIMEOUT) {
			break
		}
	}
	w.CancelIoEx(h, ov)
	w.GetOverlappedResult(h, ov, &done, true)
	return errExchange
}

type launcher func([]string) (w.Handle, error)

func Exchange(ctx context.Context, input []byte) ([]byte, error) {
	return exchange(ctx, input, runAs)
}

func exchange(ctx context.Context, input []byte, launch launcher) ([]byte, error) {
	if ctx.Err() != nil || len(input) == 0 || len(input) > maxRequest {
		return nil, errExchange
	}
	user, err := w.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sd, err := w.SecurityDescriptorFromString("D:P(A;;GA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return nil, err
	}
	sa := &w.SecurityAttributes{Length: uint32(unsafe.Sizeof(w.SecurityAttributes{})), SecurityDescriptor: sd}
	name := rand.Text()
	h, err := w.CreateNamedPipe(pipeName(name), w.PIPE_ACCESS_DUPLEX|w.FILE_FLAG_OVERLAPPED|w.FILE_FLAG_FIRST_PIPE_INSTANCE, w.PIPE_REJECT_REMOTE_CLIENTS, 1, 65536, 65536, 0, sa)
	if err != nil {
		return nil, err
	}
	var f *os.File
	defer func() {
		if f != nil {
			f.Close()
		} else {
			w.CloseHandle(h)
		}
	}()
	// ShellExecuteEx can wait for a human on the secure desktop. If this
	// request is revoked in the meantime, close the pipe immediately.
	type launchResult struct {
		process w.Handle
		err     error
	}
	started := make(chan launchResult)
	args := []string{Mode, name, strconv.Itoa(os.Getpid()), digest(input)}
	go func() {
		child, e := launch(args)
		select {
		case started <- launchResult{child, e}:
		case <-ctx.Done():
			if child != 0 {
				w.CloseHandle(child)
			}
		}
	}()
	var child w.Handle
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-started:
		if result.err != nil {
			return nil, result.err
		}
		child = result.process
	}
	defer w.CloseHandle(child)
	pid, err := w.GetProcessId(child)
	if err != nil {
		return nil, err
	}
	if err = connect(ctx, h, child); err != nil {
		return nil, err
	}
	var actual uint32
	if w.GetNamedPipeClientProcessId(h, &actual) != nil || actual != pid {
		return nil, errExchange
	}
	f = os.NewFile(uintptr(h), "index-server")
	if f == nil {
		return nil, errExchange
	}
	if err = f.SetDeadline(time.Now().Add(Timeout)); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { f.SetDeadline(time.Now()) })
	defer stop()
	if err = writePacket(f, input, maxRequest); err != nil {
		return nil, err
	}
	return readPacket(f, maxReply)
}

func sameOwnerAndImage(pid uint32) bool {
	proc, err := w.OpenProcess(w.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer w.CloseHandle(proc)
	buf := make([]uint16, 32768)
	size := uint32(len(buf))
	path, err := os.Executable()
	if err != nil || w.QueryFullProcessImageName(proc, 0, &buf[0], &size) != nil || !strings.EqualFold(w.UTF16ToString(buf[:size]), path) {
		return false
	}
	var token w.Token
	if w.OpenProcessToken(proc, w.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	owner, err := token.GetTokenUser()
	if err != nil {
		return false
	}
	me, err := w.GetCurrentProcessToken().GetTokenUser()
	return err == nil && owner.User.Sid.Equals(me.User.Sid)
}

type scanner func(context.Context, []byte) ([]byte, error)

func RunHelper(args []string, scan scanner) error {
	if !w.GetCurrentProcessToken().IsElevated() {
		return errExchange
	}
	return serve(args, scan)
}

func serve(args []string, scan scanner) error {
	if len(args) != 4 || args[0] != Mode || !validName.MatchString(args[1]) || len(args[3]) != 64 {
		return errExchange
	}
	pid, err := strconv.ParseUint(args[2], 10, 32)
	if err != nil || pid == 0 || !sameOwnerAndImage(uint32(pid)) {
		return errExchange
	}
	// The lower-integrity pipe server must never be able to impersonate this client.
	h, err := w.CreateFile(pipeName(args[1]), w.FILE_READ_DATA|w.FILE_WRITE_DATA|w.SYNCHRONIZE|w.FILE_READ_ATTRIBUTES, 0, nil, w.OPEN_EXISTING, w.FILE_FLAG_OVERLAPPED|w.SECURITY_SQOS_PRESENT|w.SECURITY_ANONYMOUS, 0)
	if err != nil {
		return err
	}
	var actual uint32
	if w.GetNamedPipeServerProcessId(h, &actual) != nil || uint64(actual) != pid {
		w.CloseHandle(h)
		return errExchange
	}
	f := os.NewFile(uintptr(h), "index-client")
	if f == nil {
		w.CloseHandle(h)
		return errExchange
	}
	defer f.Close()
	deadline := time.Now().Add(Timeout)
	if err = f.SetDeadline(deadline); err != nil {
		return err
	}
	input, err := readPacket(f, maxRequest)
	if err != nil || digest(input) != args[3] {
		return errExchange
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	// There is no second request. EOF means the window's owning application
	// has shut down or revoked this operation.
	go func() { var b [1]byte; _, _ = f.Read(b[:]); cancel() }()
	data, err := scan(ctx, input)
	if err != nil || ctx.Err() != nil {
		return errExchange
	}
	return writePacket(f, data, maxReply)
}
