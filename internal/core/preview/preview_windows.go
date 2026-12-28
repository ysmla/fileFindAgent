// Package preview extracts bounded plain text from an already authorized file.
package preview

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
)

const (
	MaxBytes = 32 << 20
	MaxChars = 65536
	MaxChunk = 4096
)

var (
	ErrUnsupported = errors.New("preview format unsupported")
	ErrLimit       = errors.New("preview limit exceeded")
	ErrUnreadable  = errors.New("preview text unavailable")
)

// Read returns up to limit Unicode code points starting at offset. The caller
// owns r and must close it. The name is used only to select a decoder.
// more refers to accessible text within the preview budget.
func Read(ctx context.Context, name string, size int64, r io.ReadSeeker, offset, limit int) (text string, more bool, err error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if offset < 0 || offset >= MaxChars || limit <= 0 || limit > MaxChunk || size < 0 || size > MaxBytes {
		return "", false, ErrLimit
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".pdf", ".docx", ".txt", ".md", ".markdown":
	default:
		return "", false, ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return "", false, ErrUnreadable
	}
	end := min(MaxChars, offset+limit)
	need := min(MaxChars, end+1)
	if ext == ".pdf" || ext == ".docx" {
		text, err = runWorker(ctx, ext, size, r, need)
	} else {
		text, err = plainText(r, size)
	}
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	if err != nil || strings.TrimSpace(text) == "" {
		return "", false, ErrUnreadable
	}
	chars := []rune(text)
	if len(chars) <= offset {
		return "", false, nil
	}
	return string(chars[offset:min(len(chars), end)]), len(chars) > end && end < MaxChars, nil
}

// Decode enough bytes for MaxChars even for four-byte code points. Ignore
// a partial UTF-8 suffix at the byte boundary instead of switching encodings.
func plainText(r io.Reader, size int64) (string, error) {
	b := make([]byte, min(size, 4*MaxChars+4))
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	var err error
	if bytes.HasPrefix(b, []byte{0xff, 0xfe}) || bytes.HasPrefix(b, []byte{0xfe, 0xff}) {
		b, err = unicode.UTF16(unicode.LittleEndian, unicode.ExpectBOM).NewDecoder().Bytes(b)
	} else {
		truncated := int64(len(b)) < size
		b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
		if truncated && !utf8.Valid(b) {
			for n := 1; n < utf8.UTFMax; n++ {
				if utf8.Valid(b[:len(b)-n]) && !utf8.FullRune(b[len(b)-n:]) {
					b = b[:len(b)-n]
					break
				}
			}
		}
		if !utf8.Valid(b) {
			b, err = simplifiedchinese.GB18030.NewDecoder().Bytes(b)
		}
	}
	if err != nil || bytes.IndexByte(b, 0) >= 0 {
		return "", ErrUnreadable
	}
	return string(b), nil
}
