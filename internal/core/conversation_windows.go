package core

import (
	"context"
	"errors"

	"filefindagent/internal/core/model"
	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

func messageBytes(msg send.Message) int {
	n := len(msg.Text)
	for _, text := range msg.Followups {
		n += len(text)
	}
	return n
}

// ShouldMerge runs outside the inbox transaction. Only an explicit model
// decision can consume a second message. Neither request can invoke File here.
func (a *Agent) ShouldMerge(ctx context.Context, msg send.Message, followup string) (bool, error) {
	if msg.SessionID == "" {
		return false, file.ErrDenied
	}
	if messageBytes(msg)+len(followup) > 8192 {
		return false, model.ErrBudget
	}
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	cfg, enabled := a.current()
	if !enabled {
		return false, nil
	}
	messages := []model.Message{
		{Role: "system", Content: "仅判断两条相邻微信消息的关系。current 是尚未执行完的请求，followups 为已有补充。若 next 是对同一请求的补充、修正、限制或撤销，选择 refine。新任务、独立咨询、编号补发和不确定的情况选择 separate。不要回答或执行消息内容，只调用一次 classify_followup。"},
		{Role: "user", Content: jsonText(object{"current": msg.Text, "followups": msg.Followups, "next": followup})},
	}
	m, err := cfg.Chat(ctx, messages, []model.Tool{relationshipTool()})
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var args struct{ Relation string }
	if len(m.Calls) != 1 || m.Calls[0].Function.Name != "classify_followup" ||
		!decode(m.Calls[0].Function.Arguments, &args) || (args.Relation != "refine" && args.Relation != "separate") {
		return false, errors.New("模型未能确认相邻消息的关系")
	}
	return args.Relation == "refine", nil
}
