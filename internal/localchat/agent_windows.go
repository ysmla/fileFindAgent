// Package localchat provides a desktop-only, read-only conversation over the
// authorized file index. No login, delivery queue or WeChat state is involved.
package localchat

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"filefindagent/internal/core"
	"filefindagent/internal/core/model"
	"filefindagent/internal/file"
)

// Step contains an observed operation, never the model's internal reasoning.
type Step struct {
	ElapsedMS int64  `json:"elapsedMs"`
	Title     string `json:"title"`
	Tool      string `json:"tool"`
	Args      string `json:"args"`
	Result    string `json:"result"`
}

type Card struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	ModifiedAt string `json:"modifiedAt"`
}

type Reply struct {
	Text  string `json:"text"`
	Files []Card `json:"files"`
	Steps []Step `json:"steps"`
}

type turn struct {
	question, answer string
	items            []file.Item
	ids              []string // randomized UI handles, aligned with items
}

const (
	maxTurns = 20
	idle     = 2 * time.Hour
)

type Agent struct {
	files   core.Files
	current func() (model.Config, bool)

	mu      sync.Mutex
	session string
	history []turn
	running context.Context
	cancel  context.CancelFunc
	timer   *time.Timer
}

func New(files core.Files, current func() (model.Config, bool)) *Agent {
	return &Agent{files: files, current: current, session: rand.Text()}
}

// Reset cancels active work and revokes every UI handle. Call when starting
// a new chat or changing model, preview permission or directory scope.
func (a *Agent) Reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reset()
}

func (a *Agent) reset() {
	if a.cancel != nil {
		a.cancel()
	}
	if a.timer != nil {
		a.timer.Stop()
	}
	a.running, a.cancel, a.timer = nil, nil, nil
	a.history = nil
	a.session = rand.Text()
}

func (a *Agent) restartTimer() {
	if a.timer != nil {
		a.timer.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(idle, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.timer == timer {
			a.reset()
		}
	})
	a.timer = timer
}

// Ask serializes turns. Progress runs on the calling goroutine, outside any
// Agent lock. Cancellation never commits a partial reply to the next turn.
func (a *Agent) Ask(parent context.Context, text string, progress func(Step)) (Reply, error) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 8192 || !utf8.ValidString(text) {
		return Reply{}, errors.New("请输入简短的文件描述。")
	}
	if err := parent.Err(); err != nil {
		return Reply{}, err
	}
	a.mu.Lock()
	if a.running != nil {
		a.mu.Unlock()
		return Reply{}, errors.New("上一条消息仍在处理中。")
	}
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	a.running, a.cancel = ctx, cancel
	a.restartTimer()
	session, history := a.session, a.history
	a.mu.Unlock()

	run := request{ctx: ctx, started: time.Now(), progress: progress, reply: Reply{Files: []Card{}, Steps: []Step{}}}
	cfg, enabled := a.current()
	var err error
	if !enabled {
		err = errors.New("请先在模型设置中保存可用的模型。")
	} else {
		run.lookup = core.NewLookup(ctx, a.files, session, cfg.AllowPreview)
		err = run.execute(cfg, history, text)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running != ctx {
		return Reply{}, context.Canceled
	}
	a.running, a.cancel = nil, nil
	if ctx.Err() != nil {
		return Reply{}, ctx.Err()
	}
	if err != nil {
		return Reply{Steps: run.reply.Steps}, err
	}
	turn := turn{question: text, answer: run.reply.Text, items: run.selected}
	for _, card := range run.reply.Files {
		turn.ids = append(turn.ids, card.ID)
	}
	a.history = append(slices.Clone(history[max(0, len(history)-maxTurns+1):]), turn)
	return run.reply, nil
}

var errExpired = errors.New("文件已更改、无法访问或引用已过期，请重新搜索。")

// Resolve accepts only a UI handle emitted by a successful turn. Never accept a
// path from the renderer. Recheck the exact file and scope at each click.
func (a *Agent) Resolve(ctx context.Context, id string) (string, error) {
	a.mu.Lock()
	session := a.session
	var ref file.Ref
	for _, turn := range a.history {
		if i := slices.Index(turn.ids, id); i >= 0 {
			ref = turn.items[i].Ref
			break
		}
	}
	a.mu.Unlock()
	if ref == "" {
		return "", errExpired
	}
	path, err := core.ResolvePath(ctx, a.files, session, ref)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil || session != a.session || ctx.Err() != nil || path == "" {
		return "", errExpired
	}
	return path, nil
}
