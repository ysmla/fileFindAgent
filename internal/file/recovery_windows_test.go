package file

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"filefindagent/internal/ntfs"
)

func TestMFTPartialAndCoverage(t *testing.T) {
	c, p := setup(t)
	a := filepath.Join(p, "报告.txt")
	put(t, a)
	vol, e := identify(p[:2])
	must(t, e)
	base := scan(ctx, c, vol, []string{p}, nil)
	l := base.base.rows[0]
	parent := le.Uint64(l.Dir.ID[:])
	r := ntfs.Reply{Directories: map[uint64]string{parent: p}, Hints: []ntfs.Hint{{ID: le.Uint64(l.File.ID[:]), Parent: parent, Name: l.Name}, {ID: 12, Parent: 0, Name: "outside.txt"}}}
	partial := hints(c, vol, r)
	if len(partial.base.rows) != 1 {
		t.Fatal("hint filtering")
	}
	got, ok := hydrate(c, vol, partial.base.rows[0])
	if !ok || *got.File != *l.File {
		t.Fatal("attribute verification")
	}
	// Compare the actual accessible path set, including hard links.
	alias := filepath.Join(p, "副本.txt")
	must(t, os.Link(a, alias))
	changed := base.refresh(ctx, c, map[string]bool{alias: false})
	paths := map[string]bool{}
	changed.each(func(l link) { paths[l.path()] = true })
	if len(paths) != 2 || !paths[a] || !paths[alias] || changed.status.Files != 1 {
		t.Fatal(changed.status)
	}
	if len(base.base.rows) != 1 || base.status.Paths != 1 {
		t.Fatal("published version mutated")
	}
}

func TestSnapshotBounds(t *testing.T) {
	c, p := setup(t)
	put(t, filepath.Join(p, "a.txt"))
	vol, e := identify(p[:2])
	must(t, e)
	v := scan(ctx, c, vol, []string{p}, nil)
	h := header{}
	data := pack(v.base, &h)
	le.PutUint32(data[3], 99)
	if _, e = unpack(c, vol, h, data); e == nil {
		t.Fatal("bad directory index")
	}
	le.PutUint32(data[3], 0)
	data[4][6] = 0
	if _, e = unpack(c, vol, h, data); e == nil {
		t.Fatal("zero delta")
	}
	cfg, e := configure(c)
	must(t, e)
	must(t, save(cfg, v))
	path := snapshotName(cfg, vol)
	raw, e := os.ReadFile(path)
	must(t, e)
	_, e = binary.Decode(raw, le, &h)
	must(t, e)
	h.Parts[3].Offset++
	h.CRC = checksum(h)
	_, e = binary.Encode(raw, le, h)
	must(t, e)
	must(t, os.WriteFile(path, raw, 0600))
	if load(cfg, vol) != nil {
		t.Fatal("invalid offset")
	}
}
func TestScopedGapAndRecovery(t *testing.T) {
	c, p := setup(t)
	put(t, filepath.Join(p, "visible.txt"))
	missing := filepath.Join(filepath.Dir(p), "pending")
	c.Index["pending"] = missing
	c.Search = append(c.Search, missing)
	c.Send = append(c.Send, missing)
	s, e := New(c)
	must(t, e)
	defer s.Close()
	wait(t, s, func() bool { return s.Status()[0].State == "partial" })
	if r := search(t, s, Query{}); !r.Complete || !r.Skipped || r.Total != 1 {
		t.Fatal(r)
	}
	if r := search(t, s, Query{RootIDs: []string{"papers"}}); !r.Complete || r.Skipped || r.Total != 1 {
		t.Fatal(r)
	}
	if r := search(t, s, Query{RootIDs: []string{"pending"}}); r.Complete || !r.Skipped || r.Total != 0 {
		t.Fatal(r)
	}
	put(t, filepath.Join(missing, "second.txt"))
	wait(t, s, func() bool { r := search(t, s, Query{}); return r.Complete && !r.Skipped && r.Total == 2 })
}
func TestStressWrites(t *testing.T) {
	c, p := setup(t)
	s := startTest(t, c)
	for i := range 6 {
		path := filepath.Join(p, string(rune('a'+i))+".txt")
		put(t, path)
		wait(t, s, func() bool { return s.Status()[0].Paths == i+1 })
	}
	if time.Since(s.Status()[0].LastSync) > time.Second {
		t.Fatal("sync time")
	}
}
