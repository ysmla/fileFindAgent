package adminindex

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"unsafe"

	w "golang.org/x/sys/windows"
)

func TestPipeChild(t *testing.T) {
	if os.Getenv("FFA_INDEX_PIPE_TEST") != "1" {
		t.Skip("subprocess only")
	}
	err := serve(os.Args[len(os.Args)-4:], func(ctx context.Context, b []byte) ([]byte, error) {
		if len(b) != 100000 || b[0] != 'x' {
			return nil, errExchange
		}
		return bytes.Repeat([]byte("reply"), 50000), nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Use two ordinary processes to exercise the exact transport without an
// elevation prompt. Production RunHelper additionally requires elevation.
func TestPipeExchange(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	t.Setenv("FFA_INDEX_PIPE_TEST", "1")
	reply, err := exchange(ctx, bytes.Repeat([]byte{'x'}, 100000), func(args []string) (w.Handle, error) {
		return launchSelf("open", append([]string{"-test.run=^TestPipeChild$", "--"}, args...))
	})
	if err != nil || !bytes.Equal(reply, bytes.Repeat([]byte("reply"), 50000)) {
		t.Fatalf("reply=%d err=%v", len(reply), err)
	}
}
func TestRefuseUnexpectedHelper(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 && unsafe.Sizeof(executeInfo{}) != 112 {
		t.Fatal("invalid SHELLEXECUTEINFOW layout")
	}
	for _, args := range [][]string{nil, {Mode, "..", "0", "abc"}, {Mode, strings.Repeat("A", 26), "bad", strings.Repeat("a", 64)}} {
		if serve(args, nil) == nil {
			t.Fatal("accepted malformed command")
		}
	}
	if _, err := readPacket(bytes.NewReader([]byte{1, 0, 0, 16}), maxReply); err == nil {
		t.Fatal("accepted oversized reply")
	}
	if _, err := exchange(t.Context(), []byte{1}, func([]string) (w.Handle, error) { return 0, ErrCancelled }); !errors.Is(err, ErrCancelled) {
		t.Fatal(err)
	}
}
