package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"filefindagent/internal/core/model"
	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

func (t *task) focusBlocked() bool {
	return t.mem.focusUnknown || t.queuedFocus
}

func (t *task) focus(item file.Item, d send.Delivery) {
	t.mem.focus = item
	t.queuedFocus = false
	t.mem.focused = time.Now()
	t.mem.focusUnknown = d != send.Submitted
	t.rememberItem(item)
}

func (t *task) receipt(kind string, d send.Delivery, err error) object {
	t.attempted = true
	t.addAction(kind, d)
	if d != send.Submitted {
		t.failed = true
	}
	if d == send.Submitted || d == send.Uncertain {
		t.visible = true
		t.lastOutput = kind
	}
	result := object{"status": d}
	if err != nil {
		result["error"] = err.Error()
	}
	return result
}

func (t *task) attachment(raw string) object {
	var args struct {
		ID     string
		Number *int
	}
	if !decode(raw, &args) || (args.ID == "") == (args.Number == nil) {
		return failure("specify_id_or_number")
	}
	if t.blocked {
		return failure("no_automatic_retry_or_substitution")
	}
	var item file.Item
	if args.Number != nil {
		n := *args.Number
		if t.queued {
			return failure("list_changed")
		}
		if t.mem.listUnknown {
			return failure("list_unconfirmed")
		}
		if n < 1 || n > len(t.mem.list) {
			return failure("invalid_number")
		}
		item = t.mem.list[n-1]
	} else {
		var ok bool
		item, ok = t.pool[args.ID]
		if !ok {
			return failure("unknown_id")
		}
		if item.Ref == t.mem.focus.Ref && t.focusBlocked() {
			return failure("focus_unconfirmed")
		}
		if slices.ContainsFunc(t.mem.list, func(old file.Item) bool { return old.Ref == item.Ref }) && (t.queued || t.mem.listUnknown) {
			return failure("list_unconfirmed")
		}
	}
	if t.sent[item.Entity] {
		return failure("already_attempted")
	}
	fresh, err := t.files.GetFileInfo(t.ctx, t.msg.SessionID, item.Ref)
	if err != nil {
		t.blocked = true
		if errors.Is(err, file.ErrStale) {
			return failure("stale_ref")
		}
		return failure("file_unavailable")
	}
	if t.ctx.Err() != nil || t.expired() {
		return failure("timeout")
	}
	t.stopProgress()
	before := t.left()
	deadline := t.respondBy
	if t.found {
		deadline = time.Now().Add(before)
	}
	prepareBy, _ := t.ctx.Deadline()
	ctx := send.WithResponseDeadline(t.active, deadline, prepareBy)
	d, err := t.out.SendFile(ctx, fresh)
	if errors.Is(err, send.ErrPending) {
		t.startProgress(0)
		return failure("pending")
	}
	t.sent[item.Entity] = true
	t.blocked = d != send.Submitted
	t.fileIssue = t.blocked
	// A found-file notification precedes upload. The network transfer does
	// not consume the time reserved for the remaining reasoning and reply.
	if d == send.Submitted || d == send.Uncertain || errors.Is(err, send.ErrUploadFailed) {
		if !t.found {
			before = max(before, 15*time.Second)
		}
		t.found = true
		t.setRemaining(before)
	}
	t.mem.delivery = d
	t.mem.selected = 0
	for i, old := range t.mem.list {
		if old.Ref == fresh.Ref {
			t.mem.selected = i + 1
		}
	}
	t.focus(fresh, d)
	t.dialogue = append(t.dialogue, model.Message{Role: "assistant", Content: "附件「" + fresh.Name + "」" + deliveryText(d)})
	return t.receipt("file", d, err)
}

func (t *task) message(raw string) object {
	var args struct {
		Text  string   `json:"text"`
		IDs   []string `json:"ranked_ids"`
		Focus string   `json:"focus_id"`
	}
	if !decode(raw, &args) || len(args.IDs) > 3 {
		return failure("invalid_message")
	}
	text, mentioned, err := renderMessage(t.ctx, t.files, t.msg.SessionID, t.pool, args.Text)
	if err != nil {
		return failure(err.Error())
	}
	if t.texts[args.Text] {
		return failure("already_attempted")
	}
	var ranking []file.Item
	rest := args.Text
	for i, id := range args.IDs {
		item, ok := t.pool[id]
		if !ok || slices.Contains(args.IDs[:i], id) {
			return failure("invalid_ranking")
		}
		// Names must be rendered in the same order that the model publishes.
		_, tail, found := strings.Cut(rest, "{{"+id+".name}}")
		if !found {
			return failure("list_names_in_ranked_order_with_placeholders")
		}
		rest = tail
		ranking = append(ranking, item)
	}
	focus := t.pool[args.Focus]
	if args.Focus != "" && focus.Ref == "" {
		return failure("unknown_id")
	}
	if args.Focus != "" && !slices.ContainsFunc(mentioned, func(item file.Item) bool { return item.Ref == focus.Ref }) {
		if _, err := t.files.GetFileInfo(t.ctx, t.msg.SessionID, focus.Ref); err != nil {
			return failure("file_unavailable")
		}
	}
	if args.Focus == "" && len(mentioned) == 1 {
		focus = mentioned[0]
	}
	if t.ctx.Err() != nil || t.expired() {
		return failure("timeout")
	}
	t.stopProgress()
	ctx := t.ctx
	if !t.visible && !t.found {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(t.active, t.respondBy)
		defer cancel()
	}
	d, err := t.out.SendMessage(ctx, text)
	if errors.Is(err, send.ErrPending) {
		t.startProgress(0)
		return failure("pending")
	}
	t.texts[args.Text] = true
	if d == send.Submitted || d == send.Uncertain {
		t.fileIssue = false
		// Store what was said, replacing local-only values with descriptions,
		// never the rendered path or a reusable per-run identifier.
		safe := messageField.ReplaceAllStringFunc(args.Text, func(token string) string {
			m := messageField.FindStringSubmatch(token)
			item := t.pool[m[1]]
			if m[2] == "name" {
				return item.Name
			}
			return "「" + item.Name + "」的" + map[string]string{"directory": "目录", "path": "路径", "modified": "修改时间", "size": "大小"}[m[2]]
		})
		if d == send.Uncertain {
			safe = "（提交结果不明）" + safe
		}
		t.dialogue = append(t.dialogue, model.Message{Role: "assistant", Content: shorten(safe, 2000)})
		for _, item := range mentioned {
			t.rememberItem(item)
		}
		if len(ranking) > 0 {
			t.mem.list = ranking
			t.mem.listed = time.Now()
			t.mem.listUnknown = d != send.Submitted
			t.mem.selected = 0
			for i, item := range ranking {
				if t.sent[item.Entity] {
					t.mem.selected = i + 1
					break
				}
			}
			if t.mem.selected == 0 {
				t.mem.focus = file.Item{}
				t.mem.delivery = ""
			}
		}
		if focus.Ref != "" {
			t.focus(focus, d)
		}
	}
	return t.receipt("message", d, err)
}
