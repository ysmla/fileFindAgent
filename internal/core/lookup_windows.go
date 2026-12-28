package core

import (
	"context"
	"errors"

	"filefindagent/internal/core/model"
	"filefindagent/internal/file"
)

// Lookup is the read-only subset of a single Core turn. Desktop callers share
// query parsing, pagination, bounds, preview and candidate identity with WeChat,
// without exposing any delivery or task-management tools to the local model.
// Use from one goroutine. The caller owns the turn's context and deadline.
type Lookup struct{ t *task }

func NewLookup(ctx context.Context, files Files, session string, preview bool) *Lookup {
	t := &task{ctx: ctx, files: deadlineFiles{files}}
	t.msg.SessionID = session
	t.cfg.AllowPreview = preview
	t.initLookup()
	return &Lookup{t: t}
}

func (t *task) initLookup() {
	t.pool = make(map[string]file.Item)
	t.entities = make(map[string]string)
	t.matches = make(map[string]bool)
	t.pages = make(map[string]file.Query)
	t.remaining = 16384
}

func (l *Lookup) allowed(name string) bool {
	return name == "search_files" || name == "get_file_info" || name == "read_file" && l.t.cfg.AllowPreview
}

func (l *Lookup) Tools() []model.Tool {
	var list []model.Tool
	for _, t := range tools(l.t.cfg.AllowPreview) {
		if l.allowed(t.Function.Name) {
			list = append(list, t)
		}
	}
	return list
}

// Call returns a safe tool response. A non-nil error ends the turn, including
// when the index is incomplete. Never return partial candidates in that case.
func (l *Lookup) Call(name, arguments string) (map[string]any, error) {
	if !l.allowed(name) {
		return failure("unknown_tool"), nil
	}
	data, stop := l.t.invoke(name, arguments)
	if stop != "" {
		return nil, errors.New(stop)
	}
	return data, l.t.ctx.Err()
}

func (l *Lookup) Recall(items []file.Item) []map[string]any {
	return l.t.recall(items)
}

// Select rechecks the file ticket before showing a result. Its absolute path
// belongs only in local UI state, never in a model message.
func (l *Lookup) Select(id string) (file.Item, string, error) {
	item, ok := l.t.pool[id]
	if !ok {
		return file.Item{}, "", file.ErrStale
	}
	path, err := l.t.files.PathForOwner(l.t.ctx, l.t.msg.SessionID, item.Ref)
	if err != nil || path == "" {
		return file.Item{}, "", file.ErrStale
	}
	return item, path, nil
}
