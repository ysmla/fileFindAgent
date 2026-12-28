package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

func TestChatAndPathDoNotSend(t *testing.T) {
	f := fake()
	f.result.Items[0].Name = "简历-中文.pdf"
	f.result.Items[1].Name = "简历-英文.pdf"
	a := scripted(t, f, false,
		step{`"configured_model":"test"`, "", "我用的是 test。"},
		step{"简历", "search_files", `{"keywords":["简历"]}`},
		step{"简历-中文", "send_file", `{"id":"F1"}`},
		step{"submitted", "send_message", `{"text":"1. {{F1.name}}\n2. {{F2.name}}","ranked_ids":["F1","F2"],"focus_id":"F1"}`}, done(),
		step{"哪个路径", "send_message", `{"text":"在 {{F1.path}}"}`}, done(),
		step{"第二个", "send_message", `{"text":"英文版在 {{F2.directory}}"}`}, done(),
		step{"它多大", "send_message", `{"text":"这份有 {{F2.size}}。"}`}, done(),
		step{"修改时间", "send_message", `{"text":"最后修改于 {{F2.modified}}。"}`}, done(),
		step{"为什么", "send_message", `{"text":"文件名标注了中文。"}`}, done(),
		step{"第二个", "send_file", `{"number":2}`}, done(),
		step{`"selected":2`, "send_message", `{"text":"在 {{F2.path}}。"}`}, done(),
		step{"它在哪", "send_message", `{"text":"在 {{F2.path}}。"}`}, step{"", "", "该项已失效或无权访问。"},
	)
	check := func(q, want string) {
		t.Helper()
		r := ask(t, a, q)
		if len(r.files) > 0 || len(r.texts) != 1 || !strings.Contains(r.text(), want) {
			t.Fatal(q, r)
		}
	}
	check("你好呀 你是什么模型", "test")
	if r := ask(t, a, "把我最新的简历发我"); len(r.files) != 1 || r.files[0].Name != "简历-中文.pdf" {
		t.Fatal(r)
	}
	check("这个简历是电脑上哪个路径的", `D:\private-folder\简历-中文.pdf`)
	check("第二个在哪个文件夹", `D:\private-folder`)
	check("它多大？", "字节")
	check("它最后一次修改时间是什么", "最后修改于")
	check("为什么选这个", "文件名标注了中文")
	if r := ask(t, a, "发第二个"); len(r.files) != 1 || r.files[0].Name != "简历-英文.pdf" {
		t.Fatal(r)
	}
	check("这玩意儿被我扔哪个盘里了", `D:\private-folder\简历-英文.pdf`)
	f.invalid["private-ref2"] = file.ErrDenied
	check("它在哪", "无权访问")
}

func TestLateFormatUsesModelAndDeliveryContext(t *testing.T) {
	for _, status := range []send.Delivery{send.Submitted, send.Uncertain, send.Failed} {
		t.Run(string(status), func(t *testing.T) {
			f := fake()
			f.result.Items[0].Name = "论文.PDF"
			a := scripted(t, f, false,
				step{"论文", "search_files", `{"keywords":["论文"]}`},
				step{"论文.PDF", "send_file", `{"id":"F1"}`},
				step{`"status":"` + string(status) + `"`, "send_message", `{"text":"刚才选中的是 {{F1.name}}。","focus_id":"F1"}`}, done(),
				step{`"delivery":"` + string(status) + `"`, "send_message", `{"text":"刚才选中的是论文.PDF，请查看上一条提交状态。"}`}, done(),
			)
			received := time.Now()
			first := &recordedOutput{fileStatus: status}
			run(t, a, send.Message{Text: "把我最新版本的论文发我"}, first)
			if len(first.files) != 1 || first.files[0].Name != "论文.PDF" {
				t.Fatal(first)
			}
			follow := &recordedOutput{}
			run(t, a, send.Message{ReceivedAt: received, Text: "pdf 的就行"}, follow)
			if len(follow.files) > 0 || !strings.Contains(follow.text(), "论文.PDF") {
				t.Fatal(follow)
			}
		})
	}
}

func TestModelOwnsQueueAndIntent(t *testing.T) {
	f := fake()
	f.result.Items[0].Name = "论文.docx"
	f.result.Items[1].Name = "论文.pdf"
	a := scripted(t, f, false,
		step{"挑能直接印的那种", "classify_followup", `{"relation":"refine"}`},
		step{"pdf 的就行", "classify_followup", `{"relation":"separate"}`},
		step{"pdf 的就行", "classify_followup", `{"relation":"refine"}`},
		step{"pdf 的就行", "classify_followup", `{}`},
		step{`"followups":["挑能直接印的那种"]`, "search_files", `{"extensions":["pdf"]}`},
		step{"论文.pdf", "send_file", `{"id":"F2"}`}, done(),
		step{"发第二个", "send_message", `{"text":"请补充信息。"}`}, waitForClue(),
		step{"把我最新的论文发我", "send_message", `{"text":"先确认一下吧。"}`}, waitForClue(),
		step{"路径", "", "这是文字回答。"},
	)
	m := send.Message{Text: "把我最新的论文发我", SessionID: "private-session"}
	for i, text := range []string{"挑能直接印的那种", "pdf 的就行", "pdf 的就行", "pdf 的就行"} {
		combine, err := a.ShouldMerge(t.Context(), m, text)
		if combine != (i == 0 || i == 2) || (err != nil) != (i == 3) {
			t.Fatal(i, combine, err)
		}
	}
	m.Followups = []string{"挑能直接印的那种"}
	out := &recordedOutput{}
	run(t, a, m, out)
	if len(out.files) != 1 || out.files[0].Name != "论文.pdf" {
		t.Fatal(out)
	}
	for _, q := range []string{"发第二个", "把我最新的论文发我", "路径"} {
		if r := ask(t, a, q); len(r.files) != 0 || r.text() == "" {
			t.Fatal(r)
		}
	}
}

// The supplementary message arrives after the last check, just as the
// model attempts to submit the Word document. The first attempt is rejected
// before delivery, so only the new decision can have a side effect.
func TestNewConstraintBeforeCommit(t *testing.T) {
	f := fake()
	f.result.Items[0].Name = "论文.docx"
	f.result.Items[1].Name = "论文.pdf"
	a := scripted(t, f, false,
		step{"最新论文", "search_files", `{"keywords":["论文"]}`},
		step{"论文.docx", "send_file", `{"id":"F1"}`},
		step{"pdf 的就行", "search_files", `{"keywords":["论文"]}`},
		step{"论文.pdf", "send_file", `{"id":"F2"}`},
		step{"submitted", "finish_task", `{"status":"completed","summary":"已按补充条件提交 PDF。" }`},
	)
	var pending, checked bool
	out := &recordedOutput{}
	out.beforeFile = func(item file.Item) error {
		if !checked {
			if pending || item.Name != "论文.docx" {
				t.Errorf("unexpected attempt before rechecking: %s", item.Name)
			}
			pending = true
			return send.ErrPending
		}
		return nil
	}
	out.check = func(ctx context.Context) ([]string, error) {
		if pending {
			pending, checked = false, true
			return []string{"pdf 的就行"}, nil
		}
		return nil, ctx.Err()
	}
	run(t, a, send.Message{Text: "把我的最新论文发给我"}, out)
	if !checked || len(out.files) != 1 || out.files[0].Name != "论文.pdf" || len(out.texts) != 0 {
		t.Fatal(out)
	}
}

func TestDetailsUseOnlyAuthorizedReference(t *testing.T) {
	a := scripted(t, fake(), false,
		step{"report2", "search_files", "{}"},
		step{"report2.txt", "send_message", `{"text":"地址 {{F2.path}}","path":"fake"}`},
		step{"error", "send_message", `{"text":"地址 {{F42.path}}"}`},
		step{"unknown_id", "send_message", `{"text":"地址 {{F2.path}}","focus_id":"F2"}`}, done(),
		step{"再问一句", "", "好的"},
	)
	r := ask(t, a, "report2.txt 被我搁哪儿了")
	if !strings.Contains(r.text(), `D:\private-folder\report2.txt`) || len(r.files) > 0 || len(r.texts) != 1 {
		t.Fatal(r)
	}
	ask(t, a, "再问一句")
}

func TestUnconfirmedRankingCannotAuthorizeSend(t *testing.T) {
	a := scripted(t, fake(), false,
		step{"报告", "search_files", "{}"},
		step{"report1", "send_message", `{"text":"1. {{F1.name}}\n2. {{F2.name}}","ranked_ids":["F1","F2"]}`},
		step{"unknown", "finish_task", `{"status":"failed","summary":"未确认列表。"}`},
		step{"第二个", "send_file", `{"number":2}`}, step{"list_unconfirmed", "", "请核对列表。"},
	)
	first := &recordedOutput{textStatus: send.Uncertain}
	run(t, a, send.Message{Text: "只列出报告"}, first)
	r := ask(t, a, "发第二个")
	if len(r.files) != 0 || len(first.texts) != 1 {
		t.Fatal(r, first)
	}
}
