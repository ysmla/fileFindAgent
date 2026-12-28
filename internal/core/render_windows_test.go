package core

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filefindagent/internal/file"
)

type renderFiles struct {
	Files                // Any search or attachment open during rendering would fail this test.
	current              map[file.Ref]file.Item
	infoCalls, pathCalls int
	pathErr              error
}

func (f *renderFiles) GetFileInfo(_ context.Context, owner string, ref file.Ref) (file.Item, error) {
	f.infoCalls++
	if owner != "owner" || f.current[ref].Ref == "" {
		return file.Item{}, file.ErrDenied
	}
	return f.current[ref], nil
}

func (f *renderFiles) PathForOwner(_ context.Context, owner string, ref file.Ref) (string, error) {
	f.pathCalls++
	if owner != "owner" || f.current[ref].Ref == "" {
		return "", file.ErrDenied
	}
	return filepath.Join(`D:\private\报告`, f.current[ref].Name), f.pathErr
}

func TestRenderMessageOwnerOnly(t *testing.T) {
	when := time.Date(2026, 2, 3, 11, 12, 13, 0, time.Local)
	f := &renderFiles{current: map[file.Ref]file.Item{
		"a": {Ref: "a", Name: "论文.docx", Size: 2 << 20, ModifiedAt: when},
		"b": {Ref: "b", Name: "{{F1.path}}.txt", Size: 1536},
	}}
	pool := map[string]file.Item{"F1": {Ref: "a", Name: "stale"}, "H42": {Ref: "b"}, "X2": {Ref: "a"}}
	text := "已选「{{H42.name}}」（{{H42.size}}）。\n目录 {{F1.directory}}\n文件 {{F1.path}}\n{{X2.name}} {{F1.size}}，修改于 {{F1.modified}}"
	got, refs, err := renderMessage(t.Context(), f, "owner", pool, text)
	want := "已选「{{F1.path}}.txt」（1.5 KiB（1536 字节））。\n目录 D:\\private\\报告\n文件 D:\\private\\报告\\论文.docx\n论文.docx 2.00 MiB（2097152 字节），修改于 " + when.Format("2006-01-02 15:04:05 -07:00")
	if err != nil || got != want || len(refs) != 2 || refs[0] != f.current["b"] || refs[1] != f.current["a"] || f.infoCalls != 2 || f.pathCalls != 1 {
		t.Fatalf("got %q, refs=%+v, err=%v, info=%d path=%d", got, refs, err, f.infoCalls, f.pathCalls)
	}
}

func TestRenderMessageUntrustedInput(t *testing.T) {
	f := &renderFiles{current: map[file.Ref]file.Item{"ok": {Ref: "ok", Name: "example.txt"}}}
	pool := map[string]file.Item{"F1": {Ref: "ok"}, "H1": {Ref: "revoked"}}
	for _, text := range []string{
		"", " \n\t", "x\x00", string([]byte{0xff}), strings.Repeat("中", 2001),
		"{{F1}}", "{F1.name}", "{{F1.name}", "{{{F1.path}}}", "{{ F1.name }}", "{{F1.xxx}}", "{{unknown.name}}",
		"{{F999.name}}", "{{F1.path}} {{H1.name}}",
		`路径 D:\fake\secret`, "路径 C:/fake/secret", `\\host\share`, "//server/share", "/home/user", "目录：/tmp/demo", "file:///tmp/a", "{{F1.directory}}/unverified.txt",
	} {
		got, refs, err := renderMessage(t.Context(), f, "owner", pool, text)
		if err == nil || got != "" || refs != nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("%q got %q %+v %v", text, got, refs, err)
		}
	}
	for _, owner := range []string{"", "other", "owner"} {
		f.pathErr = errors.New(`D:\private\secret`)
		got, refs, err := renderMessage(t.Context(), f, owner, pool, "{{F1.name}} {{F1.path}}")
		if err == nil || got != "" || refs != nil || strings.Contains(err.Error(), "private") {
			t.Fatal(owner, got, refs, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := renderMessage(ctx, f, "owner", pool, "你好"); err == nil {
		t.Fatal("canceled")
	}
}

func TestRenderMessageLimits(t *testing.T) {
	f := &renderFiles{current: map[file.Ref]file.Item{"f": {Ref: "f", Name: strings.Repeat("字", 200)}}}
	pool := map[string]file.Item{"F1": {Ref: "f"}}
	for _, text := range []string{"使用 PDF/Word，修改于 2026/02/01。", "https://example.org/", strings.Repeat("中", 2000)} {
		got, refs, err := renderMessage(t.Context(), f, "owner", pool, text)
		if err != nil || got != text || len(refs) != 0 {
			t.Fatal(err, refs)
		}
	}
	full := strings.Repeat("{{F1.name}}", 20)
	got, _, err := renderMessage(t.Context(), f, "owner", pool, full)
	if err != nil || got != strings.Repeat("字", 4000) {
		t.Fatal(err)
	}
	for _, text := range []string{full + "!", "!" + full, full + "{{F1.name}}"} {
		got, refs, err := renderMessage(t.Context(), f, "owner", pool, text)
		if err == nil || got != "" || refs != nil {
			t.Fatal(err, refs)
		}
	}
	if f.pathCalls != 0 {
		t.Fatal("unexpected path access")
	}
}
