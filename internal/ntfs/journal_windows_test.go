package ntfs

import (
	"context"
	"crypto/rand"
	w "golang.org/x/sys/windows"
	"io"
	"os"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func TestJournalBounds(t *testing.T) {
	for _, c := range []Cursor{{1, 100}, {2, 70}, {2, 101}} {
		if valid(c, 2, 80, 100) {
			t.Fatal("stale cursor")
		}
	}
	if !valid(Cursor{2, 80}, 2, 80, 100) || !valid(Cursor{2, 100}, 2, 80, 100) {
		t.Fatal("boundary")
	}
	b := make([]byte, 64)
	le.PutUint32(b, 64)
	le.PutUint16(b[4:], 2)
	le.PutUint16(b[56:], 2)
	le.PutUint16(b[58:], 60)
	le.PutUint16(b[60:], '文')
	count := 0
	if parse(b, func(r row) {
		count++
		if r.Name != "文" {
			t.Fatal(r)
		}
	}) != nil || count != 1 {
		t.Fatal("record")
	}
	for _, i := range []int{0, 4, 56, 58} {
		bad := append([]byte(nil), b...)
		bad[i] = 255
		if parse(bad, func(row) {}) == nil {
			t.Fatal(i)
		}
	}
}
func TestLocalPipeIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	u, e := w.GetCurrentProcessToken().GetTokenUser()
	if e != nil {
		t.Fatal(e)
	}
	sid := u.User.Sid.String()
	sd, e := w.SecurityDescriptorFromString(strings.TrimPrefix(pipeSDDL(sid), "O:SY"))
	if e != nil {
		t.Fatal(e)
	}
	sa := &w.SecurityAttributes{Length: uint32(unsafe.Sizeof(w.SecurityAttributes{})), SecurityDescriptor: sd}
	name := pipeName(rand.Text())
	h, e := w.CreateNamedPipe(name, w.PIPE_ACCESS_DUPLEX|w.FILE_FLAG_OVERLAPPED|w.FILE_FLAG_FIRST_PIPE_INSTANCE, w.PIPE_REJECT_REMOTE_CLIENTS, 1, 65536, 64, 0, sa)
	if e != nil {
		t.Fatal(e)
	}

	client, e := w.CreateFile(name, w.FILE_READ_DATA|w.FILE_WRITE_DATA|w.READ_CONTROL|w.SYNCHRONIZE, 0, nil, w.OPEN_EXISTING, w.FILE_FLAG_OVERLAPPED|w.SECURITY_SQOS_PRESENT|w.SECURITY_IMPERSONATION, 0)
	if e != nil {
		t.Fatal(e)
	}
	f := pipeFile(client)
	defer f.Close()
	if e = listen(ctx, h); e != nil {
		t.Fatal(e)
	}
	if e = binaryWrite(f, Cursor{12, 123}); e != nil {
		t.Fatal(e)
	}
	server := os.NewFile(uintptr(h), "pipe")
	defer server.Close()
	server.SetDeadline(time.Now().Add(time.Second))
	var b [16]byte
	if _, e = io.ReadFull(server, b[:]); e != nil {
		t.Fatal(e)
	}
	if e = asCaller(h, sid, func() error { return nil }); e != nil {
		t.Fatal(e)
	}
	if asCaller(h, "invalid", func() error { return nil }) == nil {
		t.Fatal("wrong SID")
	}
}
