package preview

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func decode(t *testing.T, name string, data []byte, offset, limit int, want string, more bool) {
	t.Helper()
	r := bytes.NewReader(data)
	r.Seek(0, io.SeekEnd)
	got, hasMore, err := Read(t.Context(), name, int64(len(data)), r, offset, limit)
	if got != want || hasMore != more || err != nil {
		t.Fatalf("%s got %q, more=%v err=%v, want %q, more=%v", name, got, hasMore, err, want, more)
	}
}

func TestUnicodeChunks(t *testing.T) {
	decode(t, "研究.MD", []byte("\ufeffa你✍好"), 1, 2, "你✍", true)
	decode(t, "研究.markdown", []byte("a你✍好"), 2, 2, "✍好", false)
	decode(t, "研究.txt", []byte{0xff, 0xfe, 0x60, 0x4f, 0x7d, 0x59}, 1, 12, "好", false)
	gb, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("你好世界"))
	if err != nil {
		t.Fatal(err)
	}
	decode(t, "研究.TXT", gb, 1, 2, "好世", true)
	decode(t, "long.txt", []byte(strings.Repeat("你", MaxChars*2)), MaxChars-2, 10, "你你", false)
	decode(t, "short.txt", []byte("abc"), 10, 1, "", false)
}

func document(t *testing.T, xml string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, content := range map[string]string{
		"word/document.xml": xml, "word/comments.xml": "private", "word/embeddings/object.bin": "private",
	} {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestWordBodyOnly(t *testing.T) {
	data := document(t, `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
<w:body>
<w:p><w:r><w:t>中文</w:t><w:tab/><w:t>PDF &amp; DOCX</w:t></w:r></w:p>
<w:del><w:r><w:t>private</w:t></w:r></w:del>
<w:p><w:r><w:instrText>private</w:instrText><w:t>第二段</w:t></w:r></w:p>
</w:body></w:document>`)
	decode(t, "测试.DOCX", data, 0, 100, "中文\tPDF & DOCX\n第二段", false)
	decode(t, "测试.docx", data, 1, 2, "文\t", true)
}

func testPDF() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	stream := "BT /F1 12 Tf 30 100 Td (Paper version 3) Tj ET\n"
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Count 1 /Kids [3 0 R] >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	offsets := make([]int, len(objects))
	for i, obj := range objects {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, pos := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", pos)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return b.Bytes()
}

func TestPDF(t *testing.T) {
	decode(t, "study.PDF", testPDF(), 0, 100, "Paper version 3", false)
	decode(t, "study.pdf", testPDF(), 6, 7, "version", true)
}

type cancelReader struct {
	r      *bytes.Reader
	cancel context.CancelFunc
}

func (c cancelReader) Read(p []byte) (int, error) {
	c.cancel()
	return c.r.Read(p)
}

func (c cancelReader) Seek(offset int64, whence int) (int64, error) {
	return c.r.Seek(offset, whence)
}

func TestCancelDuringWorkerInput(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	data := testPDF()
	r := cancelReader{bytes.NewReader(data), cancel}
	text, _, err := Read(ctx, "x.pdf", int64(len(data)), r, 0, 5)
	if !errors.Is(err, context.Canceled) || text != "" {
		t.Fatalf("text=%q error=%v", text, err)
	}
}

func TestRefusals(t *testing.T) {
	bad := []byte("garbage")
	for _, ext := range []string{".docx", ".pdf"} {
		if _, _, err := Read(t.Context(), "x"+ext, int64(len(bad)), bytes.NewReader(bad), 0, 10); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s invalid input: %v", ext, err)
		}
	}
	if _, _, err := Read(t.Context(), "x.exe", 3, nil, 0, 2); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	for _, p := range []struct{ size, offset, limit int }{
		{MaxBytes + 1, 0, 1}, {-1, 0, 1}, {1, 0, 0}, {1, 0, MaxChunk + 1}, {1, -1, 1}, {1, MaxChars, 1},
	} {
		if _, _, err := Read(t.Context(), "x.txt", int64(p.size), nil, p.offset, p.limit); !errors.Is(err, ErrLimit) {
			t.Errorf("%v: %v", p, err)
		}
	}
	if _, err := docxText(document(t, strings.Repeat("x", maxXML+1)), 10); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Read(ctx, "x.pdf", 1, nil, 0, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
