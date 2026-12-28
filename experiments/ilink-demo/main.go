package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	qr "github.com/skip2/go-qrcode"
)

type obj = map[string]any

const origin = "https://ilinkai.weixin.qq.com"
const deepURL = "https://api.deepseek.com/chat/completions"

type client struct {
	http                           *http.Client
	base, token, owner, key, model string
	history                        []turn
}

func random(n int) []byte { b := make([]byte, n); rand.Read(b); return b }
func weixinURL(s string) bool {
	u, e := url.Parse(s)
	return e == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" && strings.HasSuffix(u.Hostname(), ".weixin.qq.com")
}

type response struct {
	Ret      int
	Errcode  int
	Qrcode   string
	Image    string `json:"qrcode_img_content"`
	Status   string
	Redirect string `json:"redirect_host"`
	Token    string `json:"bot_token"`
	Owner    string `json:"ilink_user_id"`
	BaseURL  string
	Cursor   string `json:"get_updates_buf"`
	Msgs     []message
	Full     string `json:"upload_full_url"`
	Param    string `json:"upload_param"`
	Choices  []struct{ Message turn }
}

func (c *client) request(endpoint string, data obj) (response, error) {
	var out response
	var body []byte
	method := "GET"
	deep := endpoint == deepURL
	if !deep {
		endpoint = c.base + "/ilink/bot/" + endpoint
	}
	if data != nil {
		method = "POST"
		if !deep {
			data["base_info"] = obj{"channel_version": "3.0.0-beta-1", "bot_agent": "FileFindDemo/1.0"}
		}
		var err error
		body, err = json.Marshal(data)
		if err != nil {
			return out, err
		}
	}
	req, err := http.NewRequest(method, endpoint, bytes.NewReader(body))
	if err != nil {
		return out, errors.New("请求地址错误")
	}
	h := req.Header
	h.Set("Content-Type", "application/json")
	if deep {
		h.Set("Authorization", "Bearer "+c.key)
	} else {
		h.Set("iLink-App-Id", "bot")
		h.Set("iLink-App-ClientVersion", "196608")
		if data != nil {
			h.Set("AuthorizationType", "ilink_bot_token")
			h.Set("Authorization", "Bearer "+c.token)
			uin := fmt.Sprint(binary.BigEndian.Uint32(random(4)))
			h.Set("X-WECHAT-UIN", base64.StdEncoding.EncodeToString([]byte(uin)))
		}
	}
	res, err := c.http.Do(req)
	if err != nil {
		return out, errors.New("网络请求失败或超时")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return out, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&out); err != nil {
		return out, fmt.Errorf("解析响应失败 %w", err)
	}
	if out.Ret != 0 || out.Errcode != 0 {
		return out, fmt.Errorf("ret=%d errcode=%d", out.Ret, out.Errcode)
	}
	return out, nil
}

func (c *client) login(probe bool) error {
	r, e := c.request("get_bot_qrcode?bot_type=3", nil)
	if e != nil {
		return e
	}
	if r.Qrcode == "" || r.Image == "" {
		return errors.New("微信未返回二维码")
	}
	code, e := qr.New(r.Image, qr.Medium)
	if e != nil {
		return e
	}
	if probe {
		fmt.Println("已获取并编码微信登录二维码，未绑定账号")
		return nil
	}
	fmt.Println("请用手机微信扫码并确认绑定（深色终端）")
	fmt.Println(code.ToSmallString(false))
	pin := ""
	for deadline := time.Now().Add(5 * time.Minute); time.Now().Before(deadline); {
		path := "get_qrcode_status?qrcode=" + url.QueryEscape(r.Qrcode)
		if pin != "" {
			path += "&verify_code=" + url.QueryEscape(pin)
		}
		s, e := c.request(path, nil)
		if e != nil {
			return e
		}
		switch s.Status {
		case "wait", "scaned":
			pin = ""
		case "need_verifycode", "confirmed_but_need_verifycode":
			fmt.Print("输入手机显示的配对码 > ")
			if _, e := fmt.Scanln(&pin); e != nil {
				return e
			}
		case "scaned_but_redirect":
			if !weixinURL("https://" + s.Redirect) {
				return errors.New("无法验证跳转地址")
			}
			c.base = "https://" + s.Redirect
		case "confirmed":
			if s.Token == "" || s.Owner == "" {
				return errors.New("缺少令牌或绑定用户 ID，停止测试")
			}
			if s.BaseURL != "" {
				if !weixinURL(s.BaseURL) {
					return errors.New("无法验证微信服务地址")
				}
				c.base = strings.TrimRight(s.BaseURL, "/")
			}
			c.token, c.owner = s.Token, s.Owner
			return nil
		default:
			return fmt.Errorf("绑定未完成 %q，请检查微信后重新运行", s.Status)
		}
		time.Sleep(time.Second)
	}
	return errors.New("登录超时")
}

type message struct {
	ID      json.RawMessage `json:"message_id"`
	From    string          `json:"from_user_id"`
	Context string          `json:"context_token"`
	Type    int             `json:"message_type"`
	Items   []struct {
		Type int
		Text struct{ Text string } `json:"text_item"`
	} `json:"item_list"`
}
type turn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (c *client) chat(text string) (string, error) {
	if c.key == "" {
		return "未配置 DEEPSEEK_API_KEY，可以使用 /ping 或 /file。", nil
	}
	turns := append(c.history, turn{"user", text})
	r, e := c.request(deepURL, obj{"model": c.model, "messages": turns, "max_tokens": 512, "thinking": obj{"type": "disabled"}, "stream": false})
	if e != nil {
		return "", e
	}
	if len(r.Choices) == 0 || strings.TrimSpace(r.Choices[0].Message.Content) == "" {
		return "", errors.New("模型返回空内容")
	}
	reply := r.Choices[0].Message.Content
	if runes := []rune(reply); len(runes) > 1500 {
		reply = string(runes[:1500]) + "…"
	}
	c.history = append(turns, turn{"assistant", reply})
	if len(c.history) > 12 {
		c.history = c.history[2:]
	}
	return reply, nil
}

func (c *client) handle(m message, text string) error {
	var item obj
	switch {
	case text == "/ping":
		text = "pong"
	case text == "/reset":
		c.history = nil
		text = "对话已重置"
	case text == "/file" || strings.HasPrefix(text, "/file "):
		n := 0
		if text != "/file" {
			var err error
			n, err = strconv.Atoi(strings.TrimSpace(text[6:]))
			if err != nil || n < 1 || n > 100 {
				text = "用法 /file 或 /file 1 至 /file 100（MiB）"
				break
			}
		}
		var err error
		item, err = c.attachment(n)
		if err != nil {
			fmt.Println("上传失败", err)
			text = "测试文件上传失败，请查看电脑终端。"
		}
	case strings.HasPrefix(text, "/"):
		text = "命令 /ping、/file、/file 5、/reset"
	default:
		var err error
		text, err = c.chat(text)
		if err != nil {
			fmt.Println("DeepSeek", err)
			text = "模型调用失败，请检查电脑终端。"
		}
	}
	if item == nil {
		item = obj{"type": 1, "text_item": obj{"text": text}}
	}
	_, e := c.request("sendmessage", obj{"msg": obj{"from_user_id": "", "to_user_id": c.owner, "context_token": m.Context, "client_id": hex.EncodeToString(random(16)), "message_type": 2, "message_state": 2, "item_list": []obj{item}}})
	return e
}

func (c *client) run() error {
	start := "/start " + hex.EncodeToString(random(4))
	fmt.Println("请在微信 ClawBot 中发送", start, "激活本次测试。普通文字会提交给 DeepSeek。")
	active := false
	cursor := ""
	seen := map[string]bool{}
	for {
		r, e := c.request("getupdates", obj{"get_updates_buf": cursor})
		if e != nil {
			return fmt.Errorf("收消息失败 %w", e)
		}
		if r.Cursor != "" {
			cursor = r.Cursor
		}
		for _, m := range r.Msgs {
			if m.Type != 1 || m.From != c.owner || m.Context == "" || len(m.Items) != 1 || m.Items[0].Type != 1 {
				continue
			}
			id := string(m.ID)
			if id == "" || id == "null" {
				id = m.Context
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			t := strings.TrimSpace(m.Items[0].Text.Text)
			if t == "" {
				continue
			}
			if !active {
				if t != start {
					continue
				}
				active = true
				t = "/help"
			}
			if e := c.handle(m, t); e != nil {
				fmt.Println("微信发送失败", e)
			} else {
				fmt.Println("发送接口已接受，请在手机核对")
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func main() {
	probe := flag.Bool("probe", false, "仅检测登录二维码接口")
	model := flag.String("model", "deepseek-flash", "DeepSeek 模型")
	flag.Parse()
	c := client{http: &http.Client{Timeout: 120 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, base: origin, key: strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY")), model: *model}
	if c.key == "" && !*probe {
		fmt.Println("未配置 DeepSeek，仍可测试微信和文件")
	}
	err := c.login(*probe)
	if err == nil && !*probe {
		err = c.run()
	}
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}
