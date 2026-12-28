// Package model implements the tool-calling subset of OpenAI Chat Completions.
package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

type Config struct {
	BaseURL, APIKey, Model string
	AllowPreview           bool
}

func (c Config) Validate() error {
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(c.BaseURL, "#") || len(c.BaseURL) > 2048 {
		return errors.New("请填写有效的 API 地址，不能包含账号、查询参数或片段。")
	}
	local := strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return errors.New("请使用 HTTPS 地址，仅本机回环地址允许 HTTP。")
	}
	if strings.TrimSpace(c.Model) == "" || len(c.Model) > 256 || strings.ContainsAny(c.Model+c.APIKey, "\r\n\x00") || len(c.APIKey) > 8192 {
		return errors.New("请检查模型名称和密钥格式。")
	}
	return nil
}

func (c Config) endpoint() string {
	base := strings.TrimRight(c.BaseURL, "/")
	u, _ := url.Parse(base)
	if u.Path == "" {
		base += "/v1"
	}
	if !strings.HasSuffix(base, "/chat/completions") {
		base += "/chat/completions"
	}
	return base
}

type Function struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}
type Tool struct {
	Type     string   `json:"type"`
	Function Function `json:"function"`
}
type Call struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}
type Message struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	Calls     []Call `json:"tool_calls,omitempty"`
	CallID    string `json:"tool_call_id,omitempty"`
	Reasoning string `json:"reasoning_content,omitempty"`
}

var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
var ErrBudget = errors.New("本次检索上下文已达上限，请缩小范围。")
var errProtocol = errors.New("模型没有返回有效的工具调用，请检查模型是否支持工具调用。")

// Chat uses the caller's shared deadline. Never surface provider bodies, URLs or request headers in errors.
func (c Config) Chat(ctx context.Context, messages []Message, tools []Tool) (Message, error) {
	var zero Message
	if err := c.Validate(); err != nil {
		return zero, err
	}
	payload, err := json.Marshal(map[string]any{"model": c.Model, "messages": messages, "tools": tools})
	if err != nil || len(payload) > 192<<10 {
		return zero, ErrBudget
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.endpoint(), bytes.NewReader(payload))
	if err != nil {
		return zero, errors.New("API 地址无效。")
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return zero, errors.New("无法连接模型服务，请检查网络和 API 地址。")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 200:
	case 401, 403:
		return zero, errors.New("模型鉴权失败，请检查密钥和模型权限。")
	case 429:
		return zero, errors.New("模型请求受限，请检查额度或稍后重试。")
	default:
		return zero, errors.New("模型请求失败，请检查 API 地址、模型名和工具调用支持。")
	}
	const maxResponse = 256 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(body) > maxResponse {
		return zero, errProtocol
	}
	var data struct {
		Choices []struct {
			Message Message `json:"message"`
			Finish  string  `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &data) != nil || len(data.Choices) == 0 || data.Choices[0].Finish == "length" {
		return zero, errProtocol
	}
	m := data.Choices[0].Message
	if m.Role != "assistant" || len(m.Calls) > 32 || m.CallID != "" {
		return zero, errProtocol
	}
	seen := map[string]bool{}
	for _, call := range m.Calls {
		if call.Type != "function" || call.ID == "" || seen[call.ID] || len(call.Function.Arguments) > 16384 {
			return zero, errProtocol
		}
		seen[call.ID] = true
	}
	return m, nil
}

func Test(ctx context.Context, c Config) error {
	tools := []Tool{{Type: "function", Function: Function{Name: "ping", Description: "Check the connection", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}}}}
	msg, err := c.Chat(ctx, []Message{{Role: "user", Content: "Call the ping tool exactly once with {}. No other output."}}, tools)
	if err != nil {
		return err
	}
	var args map[string]any
	if len(msg.Calls) != 1 || msg.Calls[0].Function.Name != "ping" || json.Unmarshal([]byte(msg.Calls[0].Function.Arguments), &args) != nil || args == nil || len(args) > 0 {
		return errProtocol
	}
	return nil
}
