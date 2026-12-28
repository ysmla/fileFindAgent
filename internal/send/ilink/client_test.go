package ilink

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
)

var bound = Binding{origin, "secret", "owner"}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func mock(f transport) *Client {
	c := New()
	c.http.Transport = f
	return c
}
func reply(code int, s string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(s))}
}
func payload(t *testing.T, r *http.Request) object {
	t.Helper()
	var data object
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		t.Fatal(err)
	}
	if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer secret" ||
		r.Header.Get("AuthorizationType") != "ilink_bot_token" || r.Header.Get("X-WECHAT-UIN") == "" || data["base_info"] == nil {
		t.Fatal("missing bot authentication")
	}
	return data
}

func TestLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		c := mock(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Header.Get("Authorization") != "" || r.Header.Get("iLink-App-Id") != "bot" {
				t.Fatal("login headers")
			}
			if calls == 1 {
				data, err := io.ReadAll(r.Body)
				if err != nil || string(data) != `{"local_token_list":[]}` || r.Method != "POST" ||
					r.URL.String() != origin+"/ilink/bot/get_bot_qrcode?bot_type=3" {
					t.Fatal("bad QR request")
				}
				return reply(200, `{"qrcode":"a+b&c","qrcode_img_content":"image"}`), nil
			}
			if r.Method != "GET" || r.URL.Path != "/ilink/bot/get_qrcode_status" ||
				r.URL.Query().Get("qrcode") != "a+b&c" {
				t.Fatal("bad status request")
			}
			if calls >= 3 && r.URL.Host != "new.weixin.qq.com" {
				t.Fatal("redirect lost")
			}
			if (calls == 4) != (r.URL.Query().Get("verify_code") == "0123") {
				t.Fatal("PIN sent incorrectly")
			}
			switch calls {
			case 2:
				return reply(200, `{"status":"scaned_but_redirect","redirect_host":"new.weixin.qq.com"}`), nil
			case 3:
				return reply(200, `{"status":"confirmed_but_need_verifycode"}`), nil
			case 4:
				return reply(200, `{"status":"scaned"}`), nil
			default:
				return reply(200, `{"status":"confirmed","bot_token":"secret","ilink_user_id":"owner","baseurl":"https://ilinkai.weixin.qq.com/"}`), nil
			}
		})
		code, image, err := c.QR(t.Context())
		if err != nil || image != "image" {
			t.Fatal(err)
		}
		b, err := c.Confirm(t.Context(), code, func(context.Context) (string, error) { return "0123", nil })
		if err != nil || b != bound || calls != 5 {
			t.Fatal("login failed", err, calls)
		}
	})
}

func TestLoginValidation(t *testing.T) {
	for _, s := range []string{
		`{"status":"expired"}`, `{"status":"verify_code_blocked"}`,
		`{"status":"confirmed","bot_token":"secret"}`,
		`{"status":"confirmed","bot_token":"secret","ilink_user_id":"owner","baseurl":"https://example.org"}`,
		`{"status":"scaned_but_redirect","redirect_host":"wx.weixin.qq.com@example.org"}`,
	} {
		c := mock(func(*http.Request) (*http.Response, error) { return reply(200, s), nil })
		b, err := c.Confirm(t.Context(), "code", nil)
		if err == nil || b.Valid() || (strings.Contains(s, "expired") && !errors.Is(err, ErrQRExpired)) {
			t.Fatal(s, err)
		}
	}
	for _, url := range []string{"https://weixin.qq.com", "http://x.weixin.qq.com", "https://x.weixin.qq.com.example.org",
		"https://x.weixin.qq.com:443", "https://a@x.weixin.qq.com", "https://x.weixin.qq.com?foo", "https://x.weixin.qq.com/path",
		"https://x.weixin.qq.com:", "https://.weixin.qq.com", "https://x.weixin.qq.com#fragment"} {
		if trusted(url, true) {
			t.Fatal(url)
		}
	}
}

func TestPoll(t *testing.T) {
	c := mock(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/ilink/bot/getupdates" || payload(t, r)["get_updates_buf"] != "old" {
			t.Fatal("incorrect poll")
		}
		return reply(200, `{"ret":0,"get_updates_buf":"new","msgs":[
            {"message_id":9876543210123456789,"from_user_id":"owner","context_token":"one","message_type":1,"item_list":[{"type":1,"text_item":{"text":"  查找  "}}]},
            {"message_id":"9876543210123456789","from_user_id":"owner","context_token":"two","message_type":1,"item_list":[{"type":1,"text_item":{"text":"ok"}}]},
            {"from_user_id":"owner","context_token":"three","message_type":1,"item_list":[{"type":1,"text_item":{"text":"fallback"}}]},
            {"from_user_id":"owner","context_token":"three","message_type":1,"item_list":[{"type":1,"text_item":{"text":"fallback"}}]},
            {"from_user_id":"other","context_token":"x","message_type":1,"item_list":[{"type":1,"text_item":{"text":"secret"}}]},
            {"from_user_id":"owner","context_token":"x","message_type":1,"group_id":"group","item_list":[{"type":1,"text_item":{"text":"group"}}]},
            {"from_user_id":"owner","context_token":"x","message_type":2,"item_list":[{"type":1,"text_item":{"text":"echo"}}]},
            {"from_user_id":"owner","context_token":"x","message_type":1,"item_list":[{"type":1,"text_item":{"text":"a"}},{"type":1,"text_item":{"text":"b"}}]},
            {"from_user_id":"owner","context_token":"x","message_type":1,"item_list":[{"type":4,"text_item":{"text":"file"}}]},
            {"from_user_id":"owner","message_type":1,"item_list":[{"type":1,"text_item":{"text":"bad"}}]}
        ]}`), nil
	})
	msgs, cursor, err := c.Poll(t.Context(), bound, "old")
	if err != nil || cursor != "new" || len(msgs) != 4 || msgs[0] != (Message{"9876543210123456789", "one", "查找"}) ||
		msgs[0].ID != msgs[1].ID || msgs[2] != msgs[3] || strings.Contains(msgs[2].ID, "three") {
		t.Fatal(msgs, cursor, err)
	}
}

func TestSendResults(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{200, `{"ret":0}`, nil}, {200, `{"ret":-14}`, ErrExpired}, {200, `{"errcode":-14}`, ErrExpired},
		{401, "", ErrExpired}, {403, "", ErrExpired}, {503, "", ErrUnknown}, {408, "", ErrUnknown},
		{200, "{}", nil}, {200, `{"errcode":0,"errmsg":""}`, nil},
		{200, `{"message_id":18446744073709551615}`, nil}, {200, `{"message_id":"9876543210123456789"}`, nil},
		{200, "", ErrUnknown}, {200, "   ", ErrUnknown}, {200, "null", ErrUnknown},
		{200, "<html>ok</html>", ErrUnknown}, {200, `{"ret":0} bad`, ErrUnknown},
		{200, `{"message_id":0}`, ErrUnknown}, {200, `{"message_id":"oops"}`, ErrUnknown},
		{200, `{"message_id":123,"errmsg":"secret"}`, ErrUnknown}, {200, `{"error":"secret"}`, ErrUnknown},
		{200, `{"message_id":18446744073709551616}`, ErrUnknown}, {200, `{"ret":null}`, ErrUnknown},
		{200, `{"ret":"0"}`, ErrUnknown}, {200, `{"errcode":null}`, ErrUnknown},
		{200, `{"message_id":true}`, ErrUnknown}, {200, `{"message_id":42,"errcode":-14}`, ErrExpired},
		{0, "", ErrUnknown}, {429, "", ErrTemporary},
	} {
		count := 0
		c := mock(func(r *http.Request) (*http.Response, error) {
			count++
			msg := payload(t, r)["msg"].(object)
			item := msg["item_list"].([]any)[0].(object)
			if r.URL.Path != "/ilink/bot/sendmessage" || msg["to_user_id"] != "owner" || msg["context_token"] != "context" ||
				msg["client_id"] == "" || item["text_item"].(object)["text"] != "开始" {
				t.Fatal("wrong message")
			}
			if tc.status == 0 {
				return nil, errors.New("secret")
			}
			return reply(tc.status, tc.body), nil
		})
		err := c.Text(t.Context(), bound, "context", "开始")
		if !errors.Is(err, tc.want) || count != 1 || (err != nil && strings.Contains(err.Error(), "secret")) {
			t.Fatal(tc, err, count)
		}
	}
}

func TestRedirectAndPollFailure(t *testing.T) {
	c := mock(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "ilinkai.weixin.qq.com" {
			t.Fatal("followed redirect")
		}
		res := reply(307, "")
		res.Header.Set("Location", "https://example.org/")
		return res, nil
	})
	if _, cursor, err := c.Poll(t.Context(), bound, "keep"); err == nil || cursor != "keep" {
		t.Fatal(cursor, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := c.Poll(ctx, bound, "keep"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
