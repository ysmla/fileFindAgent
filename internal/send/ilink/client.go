// Package ilink implements the personal Weixin bot transport. See
// https://github.com/Tencent/openclaw-weixin/blob/main/docs/protocol.md
package ilink

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const origin = "https://ilinkai.weixin.qq.com"

var (
	ErrExpired   = errors.New("微信绑定已失效")
	ErrQRExpired = errors.New("微信登录二维码已失效")
	ErrTemporary = errors.New("微信服务暂时不可用")
	// A sendmessage request may have taken effect. Never replay automatically.
	ErrUnknown  = errors.New("微信消息提交结果不明")
	errInvalid  = errors.New("微信接口参数无效")
	errProtocol = errors.New("微信接口响应异常")
)

type Binding struct {
	BaseURL, Token, Owner string
}

func (b Binding) Valid() bool {
	return strings.TrimSpace(b.Owner) != "" && strings.TrimSpace(b.Token) != "" &&
		!strings.ContainsAny(b.Token, "\r\n") && trusted(b.BaseURL, true)
}

// Bot credentials must only travel to a bare HTTPS origin. CDN upload URLs
// can also contain an opaque path/query, but never receive bot credentials.
func trusted(raw string, api bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host != u.Hostname() ||
		u.Fragment != "" || !strings.HasSuffix(strings.ToLower(u.Host), ".weixin.qq.com") {
		return false
	}
	for _, part := range strings.Split(u.Host, ".") {
		if part == "" || len(part) > 63 || strings.HasPrefix(part, "-") || strings.HasSuffix(part, "-") {
			return false
		}
		for _, ch := range part {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return !api || ((u.Path == "" || u.Path == "/") && u.RawQuery == "" && !u.ForceQuery && !strings.Contains(raw, "#"))
}

type Client struct {
	http *http.Client
}

func New() *Client {
	return &Client{http: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type object = map[string]any

type response struct {
	Ret      *int
	Errcode  int
	Qrcode   string
	Image    string `json:"qrcode_img_content"`
	Status   string
	Redirect string `json:"redirect_host"`
	Token    string `json:"bot_token"`
	Owner    string `json:"ilink_user_id"`
	BaseURL  string
	Cursor   string `json:"get_updates_buf"`
	Msgs     []incoming
	Full     string `json:"upload_full_url"`
	Param    string `json:"upload_param"`
}

func randomHex() string {
	var id [16]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// request intentionally never propagates a raw network error: it can contain
// a URL with a QR code, a verification code, or an upload capability.
func (c *Client) request(ctx context.Context, b Binding, endpoint string, data object) (response, error) {
	var out response
	if err := ctx.Err(); err != nil {
		return out, err
	}
	login := strings.HasPrefix(endpoint, "get_bot_qrcode?") || strings.HasPrefix(endpoint, "get_qrcode_status?")
	if !trusted(b.BaseURL, true) || (!login && !b.Valid()) {
		return out, errInvalid
	}
	timeout := 20 * time.Second
	if endpoint == "getupdates" || login {
		timeout = 45 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	method := http.MethodGet
	var body []byte
	if data != nil {
		method = http.MethodPost
		if !login {
			data["base_info"] = object{"channel_version": "3.0.0-beta-1", "bot_agent": "FileFindAgent/1.0"}
		}
		var err error
		body, err = json.Marshal(data)
		if err != nil {
			return out, errInvalid
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(b.BaseURL, "/")+"/ilink/bot/"+endpoint, bytes.NewReader(body))
	if err != nil {
		return out, errInvalid
	}
	h := req.Header
	h.Set("iLink-App-Id", "bot")
	h.Set("iLink-App-ClientVersion", "196608")
	if data != nil {
		h.Set("Content-Type", "application/json")
		h.Set("AuthorizationType", "ilink_bot_token")
		var n [4]byte
		rand.Read(n[:])
		h.Set("X-WECHAT-UIN", base64.StdEncoding.EncodeToString([]byte(fmt.Sprint(binary.BigEndian.Uint32(n[:])))))
		if !login {
			h.Set("Authorization", "Bearer "+b.Token)
		}
	}
	uncertain := ErrTemporary
	submitting := endpoint == "sendmessage"
	if submitting {
		uncertain = ErrUnknown
	}
	res, err := c.http.Do(req)
	if err != nil {
		return out, errors.Join(uncertain, ctx.Err())
	}
	defer res.Body.Close()
	switch status := res.StatusCode; {
	case status == 401 || status == 403:
		return out, ErrExpired
	case status >= 500 || status == 408:
		return out, fmt.Errorf("%w (HTTP %d)", uncertain, status)
	case status == 429:
		return out, ErrTemporary
	case status != 200:
		return out, fmt.Errorf("微信请求被拒绝 (HTTP %d)", status)
	}
	const maxResponse = 8 << 20
	buf, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return out, errors.Join(uncertain, ctx.Err())
	}
	if len(buf) > maxResponse || json.Unmarshal(buf, &out) != nil || bytes.Equal(bytes.TrimSpace(buf), []byte("null")) {
		if submitting {
			return response{}, ErrUnknown
		}
		return response{}, errProtocol
	}
	ret := 0
	if out.Ret != nil {
		ret = *out.Ret
	}
	if out.Errcode == -14 || ret == -14 {
		return out, ErrExpired
	}
	if out.Errcode != 0 || ret != 0 {
		return out, fmt.Errorf("微信拒绝请求 (ret=%d, errcode=%d)", ret, out.Errcode)
	}
	if submitting && out.Ret == nil && !implicitSendAck(buf) {
		return out, ErrUnknown
	}
	return out, nil
}

// Tencent's sendMessage client accepts a JSON object without ret. This is
// common when zero-valued fields are omitted. Only accept the known response
// shape in this case, never an arbitrary JSON object or an empty HTTP body.
// https://github.com/Tencent/openclaw-weixin/blob/main/docs/protocol_zh_CN.md
func implicitSendAck(buf []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(buf, &fields) != nil || fields == nil {
		return false
	}
	for name, raw := range fields {
		switch name {
		case "message_id":
			// The server's uint64 may be quoted. Never round it through float64.
			var n json.Number
			if json.Unmarshal(raw, &n) != nil {
				return false
			}
			if id, err := strconv.ParseUint(n.String(), 10, 64); err != nil || id == 0 {
				return false
			}
		case "errcode":
			if string(raw) != "0" {
				return false
			}
		case "errmsg":
			if string(raw) != `""` {
				return false
			}
		default:
			return false
		}
	}
	return true
}
