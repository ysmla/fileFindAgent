package preview

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"strings"

	"github.com/ledongthuc/pdf"
)

// Avoid materializing the entire document when the first page suffices.
func pdfText(data []byte, need int) (string, error) {
	doc, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}
	out := make([]rune, 0, need)
	pages := min(doc.NumPage(), 64)
	for i := 1; i <= pages && len(out) < need; i++ {
		page, err := doc.Page(i).GetPlainText(nil)
		if err != nil {
			return "", err
		}
		page = strings.TrimSpace(page)
		if page == "" {
			continue
		}
		if len(out) > 0 {
			out = append(out, '\n')
		}
		for _, ch := range page {
			if len(out) == need {
				break
			}
			out = append(out, ch)
		}
	}
	return string(out), nil
}

const maxXML = 8 << 20

func docxText(data []byte, need int) (string, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}
	for _, f := range z.File {
		if f.Name != "word/document.xml" {
			continue
		}
		if f.UncompressedSize64 > maxXML {
			return "", ErrLimit
		}
		r, err := f.Open()
		if err != nil {
			return "", err
		}
		defer r.Close()
		return wordBody(io.LimitReader(r, maxXML), need)
	}
	return "", ErrUnreadable
}

// Only take visible body runs. Never follow relationships, expand embedded
// objects, read comments or include field instructions.
func wordBody(r io.Reader, need int) (string, error) {
	d := xml.NewDecoder(r)
	out := make([]rune, 0, need)
	var body, run bool
	for len(out) < need {
		tok, err := d.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if !wordNamespace(t.Name.Space) {
				continue
			}
			if t.Name.Local == "body" {
				body = true
			}
			if !body {
				continue
			}
			switch t.Name.Local {
			case "t":
				run = true
			case "p":
				if len(out) > 0 {
					out = append(out, '\n')
				}
			case "br", "cr":
				out = append(out, '\n')
			case "tab":
				out = append(out, '\t')
			case "del", "moveFrom", "drawing", "object":
				if err := d.Skip(); err != nil {
					return "", err
				}
			}
		case xml.CharData:
			if run {
				for _, ch := range string(t) {
					out = append(out, ch)
					if len(out) == need {
						break
					}
				}
			}
		case xml.EndElement:
			if !wordNamespace(t.Name.Space) {
				continue
			}
			if t.Name.Local == "t" {
				run = false
			} else if t.Name.Local == "body" {
				return string(out), nil
			}
		}
	}
	return string(out), nil
}

func wordNamespace(ns string) bool {
	return ns == "http://schemas.openxmlformats.org/wordprocessingml/2006/main" ||
		ns == "http://purl.oclc.org/ooxml/wordprocessingml/main"
}
