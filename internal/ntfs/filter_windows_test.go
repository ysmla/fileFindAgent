package ntfs

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	w "golang.org/x/sys/windows"
)

func directoryID(t *testing.T, path string) uint64 {
	h, e := w.CreateFile(w.StringToUTF16Ptr(path), w.FILE_READ_ATTRIBUTES, 7, nil, w.OPEN_EXISTING, w.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer w.CloseHandle(h)
	var info w.ByHandleFileInformation
	if e = w.GetFileInformationByHandle(h, &info); e != nil {
		t.Fatal(e)
	}
	return uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
}
func TestAuthorizedDirectoryIDs(t *testing.T) {
	base := t.TempDir()
	inside := filepath.Join(base, "allowed")
	outside := inside + "-other"
	for _, p := range []string{inside, outside} {
		if e := os.Mkdir(p, 0700); e != nil {
			t.Fatal(e)
		}
	}
	a, b := directoryID(t, inside), directoryID(t, outside)
	r := Reply{
		Directories: map[uint64]string{a: "", b: ""},
		Hints:       []Hint{{1, a, "keep"}, {2, b, "discard"}},
		Deep:        map[uint64]bool{a: true, b: true},
	}
	if e := filter(context.Background(), &r, []string{inside}); e != nil {
		t.Fatal(e)
	}
	if len(r.Directories) != 1 || r.Directories[a] != inside || len(r.Hints) != 1 || r.Hints[0].Parent != a || r.Deep[b] {
		t.Fatal("invalid directory filtering", len(r.Directories), len(r.Hints))
	}
}
