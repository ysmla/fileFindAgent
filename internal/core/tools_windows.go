package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"filefindagent/internal/core/model"
	"filefindagent/internal/core/preview"
	"filefindagent/internal/file"
)

type object = map[string]any

func tool(name, desc string, props object, required ...string) model.Tool {
	params := object{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		params["required"] = required
	}
	return model.Tool{Type: "function", Function: model.Function{Name: name, Description: desc, Parameters: params}}
}
func relationshipTool() model.Tool {
	return tool("classify_followup", "判断下一条消息是修正当前任务还是独立请求。", object{
		"relation": object{"type": "string", "enum": []string{"refine", "separate"}},
	}, "relation")
}

func tools(previews bool) []model.Tool {
	str := object{"type": "string"}
	words := object{"type": "array", "items": str}
	integer := object{"type": "integer", "minimum": 0}
	date := object{"type": "string", "description": "本地日期 YYYY-MM-DD 或含时区 RFC3339"}
	list := []model.Tool{
		tool("search_files", "在授权目录查找文件。关键词为子串，文件名、直接父目录、扩展名、大小（字节）、修改时间（左闭右开）各组之间取交集。可仅传 cursor 翻页。默认每页 20 个。", object{
			"keywords": words, "parent_keywords": words, "extensions": words,
			"match_mode":    object{"type": "string", "enum": []string{"all", "any"}},
			"modified_from": date, "modified_before": date, "min_size": integer, "max_size": integer,
			"sort":  object{"type": "string", "enum": []string{"relevance", "modified_desc", "modified_asc"}},
			"limit": object{"type": "integer", "minimum": 1, "maximum": 100}, "cursor": str,
		}),
		tool("get_file_info", "核验单个候选并读取最新属性。", object{"id": str}, "id"),
		tool("send_file", "向绑定用户发送一个文件，传本轮 id 或上次列表的 number，二选一。等待回执后继续。", object{
			"id": str, "number": object{"type": "integer", "minimum": 1, "maximum": 3},
		}),
		tool("send_message", "按你的措辞发送正文、追问、目录、列表或解释。文本中用 {{F1.name}}、{{F1.directory}}、{{F1.path}}、{{F1.modified}}、{{F1.size}} 引用本机属性。不要手写路径。列出编号时传顺序相同的 ranked_ids。", object{
			"text": str, "focus_id": str, "ranked_ids": object{"type": "array", "items": str, "maxItems": 3, "uniqueItems": true},
		}, "text"),
		tool("update_task", "更新当前目标、限制和待办。继续待补充任务时先传 resume_task_id。基于已完成任务发起后续需求用 parent_task_id。", object{
			"goal": str, "constraints": words, "pending": words, "resume_task_id": str, "parent_task_id": str,
		}),
		tool("get_task_history", "由近及远按页查找最近30个任务摘要，每页最多10项。", object{"offset": integer}),
		tool("get_task_result", "取回历史任务结果，复核引用并分配本轮文件 ID。失效时重新查找。", object{"task_id": str}, "task_id"),
		tool("finish_task", "结束执行，不产生微信消息。完成所有要求后选 completed，已发追问后选 waiting，取消用 cancelled，无法完成用 failed。摘要不含路径、正文或私密数据。", object{
			"status": object{"type": "string", "enum": []string{"completed", "waiting", "cancelled", "failed"}}, "summary": str,
		}, "status", "summary"),
	}
	if previews {
		list = append(list, tool("read_file", "仅在需要判断相关性时读取 PDF、DOCX、TXT 或 Markdown 纯文本片段。按字符偏移，从 0 开始，默认 1500 字。", object{
			"id": str, "offset": integer, "limit": object{"type": "integer", "minimum": 1, "maximum": preview.MaxChunk},
		}, "id"))
	}
	return list
}

func decode(raw string, dst any) bool {
	d := json.NewDecoder(bytes.NewBufferString(raw))
	d.DisallowUnknownFields()
	return strings.HasPrefix(strings.TrimSpace(raw), "{") && d.Decode(dst) == nil && d.Decode(new(any)) == io.EOF
}

type query struct {
	Keywords   []string `json:"keywords"`
	Parents    []string `json:"parent_keywords"`
	Extensions []string `json:"extensions"`
	Mode       string   `json:"match_mode"`
	From       string   `json:"modified_from"`
	Before     string   `json:"modified_before"`
	Min        *int64   `json:"min_size"`
	Max        *int64   `json:"max_size"`
	Sort       string   `json:"sort"`
	Limit      int      `json:"limit"`
	Cursor     string   `json:"cursor"`
}

func date(s string) (*time.Time, bool) {
	if s == "" {
		return nil, true
	}
	d, err := time.ParseInLocation(time.DateOnly, s, time.Local)
	if err != nil {
		d, err = time.Parse(time.RFC3339, s)
	}
	return &d, err == nil
}

func (t *task) parseQuery(raw string) (file.Query, bool) {
	var args query
	if !decode(raw, &args) {
		return file.Query{}, false
	}
	if args.Cursor != "" {
		q, ok := t.pages[args.Cursor]
		return q, ok
	}
	start, ok := date(args.From)
	end, ok2 := date(args.Before)
	if !ok || !ok2 || start != nil && end != nil && !start.Before(*end) ||
		args.Min != nil && *args.Min < 0 || args.Max != nil && *args.Max < 0 ||
		args.Min != nil && args.Max != nil && *args.Min > *args.Max ||
		len(args.Keywords)+len(args.Parents)+len(args.Extensions) > 64 {
		return file.Query{}, false
	}
	return file.Query{
		Keywords: args.Keywords, ParentKeywords: args.Parents, Extensions: args.Extensions,
		MatchMode: args.Mode, ModifiedFrom: start, ModifiedBefore: end, MinSize: args.Min, MaxSize: args.Max,
		Sort: args.Sort, Limit: args.Limit,
	}, true
}

func (t *task) read(raw string) object {
	var args struct {
		ID            string
		Offset, Limit int
	}
	if !t.cfg.AllowPreview || !decode(raw, &args) {
		return failure("invalid_request")
	}
	item, ok := t.pool[args.ID]
	if !ok {
		return failure("unknown_id")
	}
	if args.Limit == 0 {
		args.Limit = 1500
	}
	if t.remaining <= 0 {
		return failure("preview_budget_exhausted")
	}
	type chunk struct {
		text string
		more bool
	}
	ctx, files, session, limit := t.ctx, t.files, t.msg.SessionID, min(args.Limit, t.remaining)
	data, err := readWithin(ctx, func() (chunk, error) {
		a, err := files.OpenForSend(ctx, session, item.Ref)
		if err != nil {
			return chunk{}, err
		}
		defer a.Close()
		text, more, err := preview.Read(ctx, a.Name, a.Size, a, args.Offset, limit)
		if err != nil {
			return chunk{}, preview.ErrUnreadable
		}
		return chunk{text, more}, nil
	})
	if errors.Is(err, preview.ErrUnreadable) {
		return failure("preview_unavailable_or_out_of_range")
	}
	if err != nil {
		return failure("file_unavailable")
	}
	part, more := data.text, data.more
	n := utf8.RuneCountInString(part)
	t.remaining -= n
	return object{"id": args.ID, "text": part, "more": more && t.remaining > 0, "next_offset": args.Offset + n}
}
