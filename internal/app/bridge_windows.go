package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"filefindagent/internal/core/model"
)

// Bridge is the only service bound to the desktop renderer.
type Bridge struct{ App *App }

func (a *App) snapshot(revision uint64) (string, error) {
	c := a.cfg.Load()
	st := a.wx.Status()
	volumes := []map[string]any{}
	for _, v := range a.files.Status() {
		volumes = append(volumes, map[string]any{
			"drive": v.Drive, "state": v.State, "files": v.Files, "skipped": v.Skipped, "pending": v.Pending, "errors": v.Errors,
			"gapCount": v.IssueCount, "gaps": v.Issues, "canSupplement": v.CanSupplement, "supplemented": v.Supplemented,
		})
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Do not serialize settings.Model or raw File/Send records.
	state := map[string]any{
		"onboarded": c.Onboarded, "paused": st.Connection == "paused", "preferences": c.Preferences,
		"model": map[string]any{"baseURL": c.Model.BaseURL, "name": c.Model.Model, "hasKey": c.Model.APIKey != "", "allowPreview": c.Model.AllowPreview},
		"roots": c.Roots, "deny": c.Deny, "volumes": volumes, "adminIndex": a.admin,
		"wechat": map[string]any{
			"connection": st.Connection, "bound": st.Bound, "ownerHint": st.OwnerHint, "maxMiB": st.MaxMiB, "waiting": st.Waiting, "stage": st.Stage,
			"name": st.Name, "bytes": st.Bytes, "size": st.Size, "last": st.Last, "lastFile": a.lastFile,
			"qr": a.login.qr, "scanning": a.login.scanning, "needPIN": a.login.pin != nil, "error": a.login.err,
		},
		"activity": a.activity, "chatRevision": a.chatRevision, "busy": a.chatCancel != nil,
	}
	// A long conversation can dwarf all the status data. Send it only on changes.
	if revision != a.chatRevision {
		state["chat"] = a.chat
	}
	data, err := json.Marshal(state)
	return string(data), err
}

var errPayload = errors.New("请检查输入内容")

func (b *Bridge) Dispatch(method, payload string) (string, error) {
	a := b.App
	if a.ctx.Err() != nil {
		return "", errClosed
	}
	if len(payload) > 256<<10 || !strings.HasPrefix(strings.TrimSpace(payload), "{") {
		return "", errPayload
	}
	if method == "state" {
		var request struct{ ChatRevision uint64 }
		if json.Unmarshal([]byte(payload), &request) != nil {
			return "", errPayload
		}
		return a.snapshot(request.ChatRevision)
	}
	if method == "pickFolder" {
		pick := a.desktop().PickFolder
		if pick == nil {
			return "", errors.New("目录选择器不可用")
		}
		path, err := pick()
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(path)
		return string(encoded), err
	}
	a.actions.Lock()
	defer a.actions.Unlock()
	if a.ctx.Err() != nil {
		return "", errClosed
	}
	return "null", a.command(method, []byte(payload))
}

func (a *App) command(method string, data []byte) error {
	c := *a.cfg.Load()
	var in struct {
		Text, ID, Drive, Pin, BaseURL, APIKey, Name string
		AllowPreview                                bool
		Roots                                       []root
		Deny                                        []string
	}
	if json.Unmarshal(data, &in) != nil {
		return errPayload
	}
	switch method {
	case "ask":
		return a.ask(in.Text)
	case "stop":
		a.stopChat()
	case "newChat":
		a.resetChat()
	case "open", "reveal", "copy":
		return a.fileAction(method, in.ID)
	case "saveRoots":
		if in.Roots == nil || in.Deny == nil {
			return errPayload
		}
		c.Roots, c.Deny = in.Roots, in.Deny
		return a.changePolicy(c)
	case "adminIndex":
		return a.startAdmin(in.Drive)
	case "rebuild":
		a.invalidateAdmin(in.Drive)
		if a.files.Rebuild(in.Drive) != nil {
			return errors.New("无法重建索引，请检查磁盘")
		}
		a.record("正在重建 " + in.Drive + " 索引")
	case "testModel", "saveModel":
		m := model.Config{BaseURL: strings.TrimSpace(in.BaseURL), Model: strings.TrimSpace(in.Name), APIKey: strings.TrimSpace(in.APIKey), AllowPreview: in.AllowPreview}
		if m.APIKey == "" && c.Model.BaseURL == m.BaseURL {
			m.APIKey = c.Model.APIKey
		}
		if err := m.Validate(); err != nil {
			return err
		}
		if method == "testModel" {
			ctx, cancel := context.WithTimeout(a.ctx, 12*time.Second)
			defer cancel()
			return model.Test(ctx, m)
		}
		c.Model = m
		return a.changePolicy(c)
	case "clearModel":
		c.Model = model.Config{}
		return a.changePolicy(c)
	case "savePreferences":
		var p preferences
		if json.Unmarshal(data, &p) != nil {
			return errPayload
		}
		return a.savePreferences(p)
	case "finishSetup":
		c.Onboarded = true
		return a.save(c)
	case "togglePause":
		return a.togglePause()
	case "login":
		return a.beginLogin()
	case "cancelLogin":
		a.cancelLogin()
	case "pin":
		return a.pin(in.Pin)
	case "logout":
		return a.logout()
	case "clearActivity":
		a.mu.Lock()
		a.activity = nil
		a.mu.Unlock()
	default:
		return errors.New("不支持的操作")
	}
	return nil
}
