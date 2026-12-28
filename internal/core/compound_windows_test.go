package core

import (
	"slices"
	"strings"
	"testing"
	"time"

	"filefindagent/internal/file"
	"filefindagent/internal/send"
)

func TestSendAndDescribeSameFile(t *testing.T) {
	f := fake()
	f.result.Items[1].Name = "简历-中文.pdf"
	a := scripted(t, f, false,
		step{"告诉我是哪个目录的", "search_files", `{"keywords":["简历"],"sort":"modified_desc"}`},
		step{"简历-中文", "send_file", `{"id":"F2"}`},
		step{"submitted", "send_message", `{"text":"这份在 {{F2.directory}}。候选如下\n1. {{F2.name}}（已发送）\n2. {{F1.name}}","ranked_ids":["F2","F1"],"focus_id":"F2"}`},
		done(),
		step{`"delivery":"submitted"`, "send_file", `{"number":2}`},
		step{"submitted", "send_message", `{"text":"第二份在 {{F2.path}}，修改于 {{F2.modified}}，共 {{F2.size}}。"}`},
		done(),
	)
	r := ask(t, a, "把最新的简历发给我 然后告诉我是哪个目录的")
	if !slices.Equal(r.events, []string{"file", "message"}) || r.files[0].Ref != "private-ref2" ||
		r.text() != "这份在 D:\\private-folder。候选如下\n1. 简历-中文.pdf（已发送）\n2. report1.txt" {
		t.Fatal(r)
	}
	r = ask(t, a, "再发第二份，附上完整路径、时间和大小")
	if !slices.Equal(r.events, []string{"file", "message"}) || r.files[0].Ref != "private-ref1" ||
		!strings.Contains(r.text(), `D:\private-folder\report1.txt`) || !strings.Contains(r.text(), "修改") || !strings.Contains(r.text(), "字节") {
		t.Fatal(r)
	}
}

// Neither sending a message nor submitting an attachment may end the loop.
func TestFollowThroughAfterBothKindsOfDelivery(t *testing.T) {
	a := scripted(t, fake(), false,
		step{"两份", "search_files", `{"keywords":["report"]}`},
		step{"report2.txt", "send_message", `{"text":"找到了 {{F2.name}}，我再核对一下版本。"}`},
		step{"submitted", "get_file_info", `{"id":"F2"}`},
		step{"report2.txt", "send_file", `{"id":"F2"}`},
		step{"submitted", "get_file_info", `{"id":"F1"}`},
		step{"report1.txt", "send_message", `{"text":"两份分别是 {{F1.name}} 和 {{F2.name}}。第二份已提交，第一份在 {{F1.directory}}。"}`},
		done(),
	)
	r := ask(t, a, "查下两份报告，先告诉我第二份的文件名，发给我，再说下第一份在哪")
	if !slices.Equal(r.events, []string{"message", "file", "message"}) || r.files[0].Name != "report2.txt" ||
		!strings.Contains(r.texts[1], `第一份在 D:\private-folder`) {
		t.Fatal(r)
	}
}

func TestDetailsThenSendFocusWithoutSearch(t *testing.T) {
	f := fake()
	a := scripted(t, f, false,
		step{"目录", "search_files", "{}"},
		step{"report2", "send_message", `{"text":"{{F2.name}} 位于 {{F2.directory}}。","focus_id":"F2"}`}, done(),
		step{`"focus":{"can_send":true,"id":"F1"`, "send_file", `{"id":"F1"}`}, done(),
	)
	r := ask(t, a, "查下第二份报告的目录")
	if len(r.files) != 0 || !strings.Contains(r.text(), "report2") || !strings.Contains(r.text(), "private-folder") {
		t.Fatal(r)
	}
	if len(a.memory.list) != 0 {
		t.Fatal("created an invisible candidate list")
	}
	r = ask(t, a, "发给我")
	if len(r.files) != 1 || r.files[0].Ref != "private-ref2" {
		t.Fatal(r)
	}
}

func TestFocusIndependentOfNumberedList(t *testing.T) {
	a := scripted(t, fake(), false,
		step{"列出", "search_files", "{}"},
		step{"report2", "send_message", `{"text":"1. {{F1.name}}\n2. {{F2.name}}","ranked_ids":["F1","F2"]}`}, done(),
		step{"第二个", "send_message", `{"text":"{{F2.name}} 大小是 {{F2.size}}。","focus_id":"F2"}`}, done(),
		step{`"focus":{"can_send":true,"id":"F2"`, "send_file", `{"id":"F2"}`}, done(),
		step{"第一份", "send_file", `{"number":1}`}, done(),
	)
	ask(t, a, "只列出报告")
	ask(t, a, "第二个多大")
	if r := ask(t, a, "就它吧，传过来"); len(r.files) != 1 || r.files[0].Ref != "private-ref2" {
		t.Fatal(r)
	}
	if r := ask(t, a, "我也要第一份"); len(r.files) != 1 || r.files[0].Ref != "private-ref1" {
		t.Fatal(r)
	}
}

func TestUnsafeFocusNotSent(t *testing.T) {
	for _, scenario := range []string{"queued", "uncertain", "revoked", "other-session"} {
		t.Run(scenario, func(t *testing.T) {
			f := fake()
			a := scripted(t, f, false,
				step{"哪里", "search_files", "{}"},
				step{"report1", "send_message", `{"text":"文件在 {{F1.path}}","focus_id":"F1"}`}, done(),
				step{"发给我", "send_file", `{"id":"F1"}`},
				step{"error", "", "请确认文件名。"},
			)
			r := &recordedOutput{}
			if scenario == "uncertain" {
				r.textStatus = send.Uncertain
			}
			run(t, a, send.Message{Text: "报告在哪里"}, r)
			msg := send.Message{Text: "发给我", ReceivedAt: time.Now()}
			switch scenario {
			case "queued":
				msg.ReceivedAt = msg.ReceivedAt.Add(-time.Minute)
			case "other-session":
				msg.SessionID = "other"
			case "revoked":
				f.invalid["private-ref1"] = file.ErrDenied
			}
			next := &recordedOutput{}
			run(t, a, msg, next)
			if len(next.files) > 0 || next.text() == "" || strings.Contains(next.text(), "private-folder") {
				t.Fatal(next)
			}
		})
	}
}

func TestAttachmentFailureCannotBeReplayedOrSubstituted(t *testing.T) {
	for _, status := range []send.Delivery{send.Uncertain, send.Failed} {
		t.Run(string(status), func(t *testing.T) {
			a := scripted(t, fake(), false,
				step{"报告", "search_files", "{}"},
				step{"report1", "send_file", `{"id":"F1"}`},
				step{`"status":"` + string(status) + `"`, "send_file", `{"id":"F1"}`},
				step{"error", "send_file", `{"id":"F2"}`},
				step{"error", "send_message", `{"text":"本次未确认提交。请检查微信，避免重复发送。"}`},
				step{"submitted", "finish_task", `{"status":"failed","summary":"提交未获确认。"}`},
			)
			out := &recordedOutput{fileStatus: status}
			run(t, a, send.Message{Text: "发送报告"}, out)
			if !slices.Equal(out.events, []string{"file", "message"}) || out.files[0].Ref != "private-ref1" || !strings.Contains(out.text(), "避免重复发送") {
				t.Fatal(out)
			}
		})
	}
}
