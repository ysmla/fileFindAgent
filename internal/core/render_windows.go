package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"filefindagent/internal/file"
)

var (
	messageField = regexp.MustCompile(`\{\{([A-Za-z]+[0-9]+)\.(name|directory|path|size|modified)\}\}`)
	// Reject raw Windows paths (including UNC and drive-relative root paths)
	// and absolute slash paths. Keep ordinary prose like PDF/Word and dates.
	messagePath = regexp.MustCompile(`(?i)\\|(?:^|[^a-z])[a-z]:/|file://|(?:^|[[:space:]，。；：、（「“"'(=])/\S|:/[^/\s]|\}\}/`)
)

// renderMessage is the last step before sending text to the bound owner.
// Never feed the rendered text back to a model or persist it. Substitute in
// one pass so braces in a real filename cannot trigger another lookup.
func renderMessage(ctx context.Context, files Files, session string, pool map[string]file.Item, text string) (string, []file.Item, error) {
	if ctx.Err() != nil {
		return "", nil, errors.New("canceled")
	}
	if session == "" || !utf8.ValidString(text) || strings.ContainsRune(text, 0) || strings.TrimSpace(text) == "" {
		return "", nil, errors.New("invalid_message")
	}
	if utf8.RuneCountInString(text) > 2000 {
		return "", nil, errors.New("message_too_long")
	}
	if messagePath.MatchString(text) {
		return "", nil, errors.New("use_path_placeholder")
	}
	if strings.ContainsAny(messageField.ReplaceAllString(text, ""), "{}") {
		return "", nil, errors.New("invalid_template")
	}

	verified := make(map[file.Ref]file.Item)
	paths := make(map[file.Ref]string)
	var mentioned []file.Item
	var out strings.Builder
	start, count := 0, 0
	for _, match := range messageField.FindAllStringSubmatchIndex(text, -1) {
		id, field := text[match[2]:match[3]], text[match[4]:match[5]]
		ref := pool[id].Ref
		if ref == "" {
			return "", nil, errors.New("unknown_id")
		}
		item, seen := verified[ref]
		if !seen {
			current, err := files.GetFileInfo(ctx, session, ref)
			if err != nil || current.Ref != ref {
				return "", nil, errors.New("file_unavailable")
			}
			item = current
			verified[ref] = item
			mentioned = append(mentioned, item)
		}

		var value string
		switch field {
		case "name":
			value = item.Name
		case "modified":
			value = item.ModifiedAt.Local().Format("2006-01-02 15:04:05 -07:00")
		case "size":
			value = fmt.Sprintf("%d 字节", item.Size)
			if item.Size >= 1<<20 {
				value = fmt.Sprintf("%.2f MiB（%s）", float64(item.Size)/(1<<20), value)
			} else if item.Size >= 1024 {
				value = fmt.Sprintf("%.1f KiB（%s）", float64(item.Size)/1024, value)
			}
		case "directory", "path":
			if paths[ref] == "" {
				path, err := files.PathForOwner(ctx, session, ref)
				if err != nil || !filepath.IsAbs(path) {
					return "", nil, errors.New("path_unavailable")
				}
				paths[ref] = path
			}
			value = paths[ref]
			if field == "directory" {
				value = filepath.Dir(value)
			}
		}
		literal := text[start:match[0]]
		count += utf8.RuneCountInString(literal) + utf8.RuneCountInString(value)
		if count > 4000 {
			return "", nil, errors.New("message_too_long")
		}
		out.WriteString(literal)
		out.WriteString(value)
		start = match[1]
	}
	if count+utf8.RuneCountInString(text[start:]) > 4000 {
		return "", nil, errors.New("message_too_long")
	}
	if ctx.Err() != nil {
		return "", nil, errors.New("canceled")
	}
	out.WriteString(text[start:])
	return out.String(), mentioned, nil
}
