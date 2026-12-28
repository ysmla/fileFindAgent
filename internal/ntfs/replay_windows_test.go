package ntfs

import (
	"context"
	w "golang.org/x/sys/windows"
	"testing"
)

func TestMFTAndReplay(t *testing.T) {
	fake := func(code uint32, in, out []byte) ([]byte, error) {
		clear(out[:80])
		switch code {
		case 0x900f4:
			le.PutUint64(out, 123)
			le.PutUint64(out[8:], 20)
			le.PutUint64(out[16:], 100)
			return out[:24], nil
		case 0x900b3:
			if le.Uint64(in) > 0 {
				return nil, w.ERROR_HANDLE_EOF
			}
		case 0x900bb:
			if le.Uint64(in[32:]) != 123 || le.Uint64(in) != 50 {
				t.Fatal("wrong replay origin")
			}
			le.PutUint32(out[60:], w.FILE_ATTRIBUTE_DIRECTORY)
		default:
			t.Fatal(code)
		}
		le.PutUint64(out, 101)
		b := out[8:]
		le.PutUint32(b, 64)
		le.PutUint16(b[4:], 2)
		le.PutUint64(b[8:], 22)
		le.PutUint64(b[16:], 15)
		le.PutUint16(b[56:], 2)
		le.PutUint16(b[58:], 60)
		le.PutUint16(b[60:], '稿')
		return out[:72], nil
	}
	ctx := context.Background()
	init, e := readJournal(ctx, Cursor{}, fake)
	if e != nil || init.Cursor.Next != 100 || len(init.Hints) != 1 || init.Hints[0].ID != 22 || init.Hints[0].Parent != 15 {
		t.Fatal(init, e)
	}
	delta, e := readJournal(ctx, Cursor{123, 50}, fake)
	if e != nil || delta.Cursor.Next != 101 || !delta.Deep[15] {
		t.Fatal(delta, e)
	}
	for _, bad := range []Cursor{{123, 1}, {124, 50}, {123, 101}} {
		if _, e = readJournal(ctx, bad, fake); e == nil {
			t.Fatal(bad)
		}
	}
}
