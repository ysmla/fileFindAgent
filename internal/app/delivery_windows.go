package app

import (
	"context"
	"errors"

	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

// Observe only the actual attachment outcome, separately from the overall
// task (a successful text reply does not imply successful file delivery).
type observedOutput struct {
	send.Output
	app *App
}

func (o observedOutput) Progress(ctx context.Context, text string) error {
	if out, ok := o.Output.(interface {
		Progress(context.Context, string) error
	}); ok {
		return out.Progress(ctx, text)
	}
	return nil
}
func (o observedOutput) SendFile(ctx context.Context, item file.Item) (send.Delivery, error) {
	d, err := o.Output.SendFile(ctx, item)
	if errors.Is(err, send.ErrPending) || ctx.Err() != nil && d == send.Failed {
		return d, err
	}
	text := "附件发送失败"
	switch d {
	case send.Submitted:
		text = "附件已提交至微信"
	case send.Uncertain:
		text = "附件提交结果不明，请检查微信"
	}
	o.app.mu.Lock()
	o.app.lastFile = text + " · " + item.Name
	o.app.mu.Unlock()
	o.app.record(text)
	o.app.notify(text)
	return d, err
}
