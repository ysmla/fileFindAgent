package core

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"filefindagent/internal/core/model"
	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

const (
	maxTurns    = 20
	maxTasks    = 30
	recentTasks = 5
)

type session struct {
	owner        string
	updated      time.Time
	sequence     int
	turns        [][]model.Message
	tasks        []record
	list         []file.Item
	listed       time.Time
	listUnknown  bool
	selected     int
	focus        file.Item
	focused      time.Time
	focusUnknown bool
	delivery     send.Delivery
}

// Only the exported summary goes to the model. No paths, file tickets,
// internal entity IDs, tool transcripts or raw previews in the task summary.
type record struct {
	ID          string   `json:"task_id"`
	Goal        string   `json:"goal"`
	Status      string   `json:"status"`
	CanResume   bool     `json:"can_resume,omitempty"`
	Summary     string   `json:"summary,omitempty"`
	Constraints []string `json:"constraints,omitempty"`
	Pending     []string `json:"pending,omitempty"`
	Actions     []string `json:"actions,omitempty"`
	Parent      string   `json:"parent_task_id,omitempty"`
	results     []file.Item
	candidates  []file.Item
}

func shorten(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n]) + "…"
}

func (t *task) archive() {
	// A timeout that asked for clues may be resumed by a new user turn.
	// Never revive a timed-out transfer or silently retry it.
	t.work.CanResume = t.work.Status == "waiting" || t.work.Status == "timeout" && len(t.sent) == 0
	if t.work.CanResume {
		t.work.candidates = nil
		for _, id := range t.order {
			if t.searches > 0 && !t.matches[t.pool[id].Entity] {
				continue
			}
			if len(t.work.candidates) >= 32 {
				break
			}
			t.work.candidates = append(t.work.candidates, t.pool[id])
		}
	} else {
		t.work.candidates = nil
	}
	// Keep an immutable snapshot until the next Run, even during a reset.
	records := make([]record, 0, maxTasks+1)
	for _, old := range t.mem.tasks {
		if old.ID != t.work.ID {
			records = append(records, old)
		}
	}
	records = append(records, t.work)
	t.mem.tasks = records[max(0, len(records)-maxTasks):]
	turns := t.mem.turns
	t.mem.turns = append(slices.Clone(turns[max(0, len(turns)-maxTurns+1):]), t.dialogue)
}

func (t *task) rememberItem(item file.Item) {
	if !slices.ContainsFunc(t.work.results, func(it file.Item) bool { return it.Ref == item.Ref }) && len(t.work.results) < 24 {
		t.work.results = append(t.work.results, item)
	}
}

func (t *task) findRecord(id string) (record, bool) {
	for _, r := range t.mem.tasks {
		if id == r.ID {
			return r, true
		}
	}
	return record{}, false
}

// Fresh IDs are created for every run. Old references never authorize a
// different path, even when the disk now contains another file with that name.
func (t *task) recall(items []file.Item) []object {
	out := make([]object, 0, len(items))
	for i, item := range items {
		fresh, err := t.files.GetFileInfo(t.ctx, t.msg.SessionID, item.Ref)
		if err != nil {
			// Do not let a stale first entry silently shift the second to F1.
			t.nextFileID++
			out = append(out, object{"number": i + 1, "unavailable": true})
			continue
		}
		data := t.candidate(fresh)
		data["number"] = i + 1
		out = append(out, data)
	}
	return out
}

func (t *task) history(raw string) object {
	var args struct{ Offset int }
	if !decode(raw, &args) || args.Offset < 0 || args.Offset > len(t.mem.tasks) {
		return failure("invalid_offset")
	}
	end := len(t.mem.tasks) - args.Offset
	begin := max(0, end-10)
	return object{"tasks": t.mem.tasks[begin:end], "more": begin > 0, "next_offset": len(t.mem.tasks) - begin}
}

func (t *task) result(raw string) object {
	var args struct {
		ID string `json:"task_id"`
	}
	if !decode(raw, &args) {
		return failure("invalid_task")
	}
	r, ok := t.findRecord(args.ID)
	if !ok {
		return failure("unknown_task")
	}
	return object{"task": r, "results": t.recall(r.results), "working_candidates": t.recall(r.candidates)}
}

func (t *task) update(raw string) object {
	var args struct {
		Goal        string   `json:"goal"`
		Resume      string   `json:"resume_task_id"`
		Parent      string   `json:"parent_task_id"`
		Constraints []string `json:"constraints"`
		Pending     []string `json:"pending"`
	}
	if !decode(raw, &args) || len(raw) > 2400 || len(args.Pending) > 12 || len(args.Constraints) > 12 {
		return failure("invalid_task")
	}
	if args.Parent != "" {
		if _, ok := t.findRecord(args.Parent); !ok || args.Parent == t.work.ID || args.Resume != "" {
			return failure("invalid_parent")
		}
		t.work.Parent = args.Parent
	}
	var restored []object
	if args.Resume != "" {
		r, ok := t.findRecord(args.Resume)
		if !ok || !r.CanResume || t.attempted || t.resumed {
			return failure("cannot_resume")
		}
		t.resumed = true
		t.work = r
		t.work.Status = "running"
		t.work.CanResume = false
		t.work.Actions = slices.Clone(r.Actions)
		t.work.results = slices.Clone(r.results)
		restored = t.recall(r.candidates)
	}
	if strings.TrimSpace(args.Goal) != "" {
		t.work.Goal = shorten(args.Goal, 300)
	}
	if args.Constraints != nil {
		t.work.Constraints = args.Constraints
	}
	if args.Pending != nil {
		t.work.Pending = args.Pending
	}
	return object{"task": t.work, "working_candidates": restored, "seconds_left": int(t.left().Seconds())}
}

func (t *task) prompt() []model.Message {
	previous := t.recall(t.mem.list)
	var focus object
	if item := t.mem.focus; item.Ref != "" {
		fresh, err := t.files.GetFileInfo(t.ctx, t.msg.SessionID, item.Ref)
		if err == nil {
			focus = t.candidate(fresh)
			focus["can_send"] = !t.focusBlocked()
		} else {
			t.nextFileID++
			focus = object{"unavailable": true}
		}
	}
	tasks := t.mem.tasks
	data := object{"request": t.msg.Text, "followups": t.msg.Followups, "task": t.work,
		"configured_model": t.cfg.Model, "previous": previous, "selected": t.mem.selected,
		"focus": focus, "delivery": t.mem.delivery, "queued_before_report": t.queued,
		"list_unconfirmed": t.mem.listUnknown, "history": tasks[max(0, len(tasks)-recentTasks):]}
	messages := []model.Message{{Role: "system", Content: instructions + "\n当前本地时间 " + time.Now().Format(time.RFC3339)}}
	// Keep recent roles intact. Trim whole old turns to leave room for tools.
	start, remaining := len(t.mem.turns), 48<<10
	for start > 0 {
		remaining -= len(jsonText(t.mem.turns[start-1]))
		if remaining < 0 {
			break
		}
		start--
	}
	for _, turn := range t.mem.turns[start:] {
		messages = append(messages, turn...)
	}
	return append(messages, model.Message{Role: "user", Content: jsonText(data)})
}

func (t *task) addAction(kind string, status send.Delivery) {
	t.work.Actions = append(t.work.Actions, fmt.Sprintf("%s:%s", kind, status))
	if len(t.work.Actions) > 20 {
		t.work.Actions = t.work.Actions[len(t.work.Actions)-20:]
	}
}
