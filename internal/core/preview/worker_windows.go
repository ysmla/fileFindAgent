package preview

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

// PDF and Office parsers can expand compressed or malicious input into large
// objects. Run them in the same executable in a short-lived, memory-limited
// process. Only pipe data crosses the boundary, never names or local paths.
const workerArg = "--filefindagent-preview-worker"

func init() {
	if len(os.Args) != 5 || os.Args[1] != workerArg || os.Getenv("FILEFINDAGENT_PREVIEW") != "1" {
		return
	}
	size, e1 := strconv.Atoi(os.Args[3])
	need, e2 := strconv.Atoi(os.Args[4])
	if e1 != nil || e2 != nil || size <= 0 || size > MaxBytes || need < 1 || need > MaxChars {
		os.Exit(2)
	}
	if err := worker(os.Args[2], size, need); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func worker(ext string, size, need int) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(job)
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
	info.ProcessMemoryLimit = 256 << 20
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return err
	}
	if err := windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
		return err
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(os.Stdin, data); err != nil {
		return err
	}
	var text string
	switch ext {
	case ".pdf":
		text, err = pdfText(data, need)
	case ".docx":
		text, err = docxText(data, need)
	default:
		return ErrUnsupported
	}
	if err != nil {
		return err
	}
	_, err = io.WriteString(os.Stdout, text)
	return err
}

type output struct{ text strings.Builder }

func (o *output) Write(p []byte) (int, error) {
	if len(p) > MaxChars*utf8.UTFMax-o.text.Len() {
		return 0, ErrLimit
	}
	return o.text.Write(p)
}

func runWorker(ctx context.Context, ext string, size int64, r io.Reader, need int) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	var out output
	cmd := exec.CommandContext(ctx, exe, workerArg, ext, strconv.FormatInt(size, 10), strconv.Itoa(need))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.Env = []string{"FILEFINDAGENT_PREVIEW=1", "GORACE=atexit_sleep_ms=0"}
	cmd.Stdin = io.LimitReader(r, size)
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.text.String(), nil
}
