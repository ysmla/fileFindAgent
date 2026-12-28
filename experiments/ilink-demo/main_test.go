package main

import (
	"bytes"
	"crypto/aes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type fake func(*http.Request) (*http.Response, error)

func (f fake) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func reply(body string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestConversationAndFile(t *testing.T) {
	var key string
	calls, sent := 0, 0
	c := client{base: origin, key: "deep", model: "deepseek-flash", token: "wechat", owner: "me"}
	c.http = &http.Client{Transport: fake(func(r *http.Request) (*http.Response, error) {
		auth := r.Header.Get("Authorization")
		if r.URL.Path == "/upload" {
			if auth != "" {
				t.Fatal("token leaked")
			}
			b, _ := io.ReadAll(r.Body)
			k, _ := hex.DecodeString(key)
			a, e := aes.NewCipher(k)
			if e != nil {
				t.Fatal(e)
			}
			for i := 0; i < len(b); i += 16 {
				a.Decrypt(b[i:], b[i:])
			}
			pad := int(b[len(b)-1])
			if !bytes.Equal(b[len(b)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) || string(b[:len(b)-pad]) != "FileFindAgent 微信文件传输测试\r\n" {
				t.Fatal("damaged file")
			}
			res, _ := reply("")
			res.Header.Set("x-encrypted-param", "download")
			return res, nil
		}
		var data obj
		if e := json.NewDecoder(r.Body).Decode(&data); e != nil {
			t.Fatal(e)
		}
		if r.URL.String() == deepURL {
			if auth != "Bearer deep" || len(data["messages"].([]any)) != 2*calls+1 {
				t.Fatal("bad conversation")
			}
			calls++
			return reply(`{"choices":[{"message":{"role":"assistant","content":"你好"}}]}`)
		}
		if auth != "Bearer wechat" {
			t.Fatal("wrong auth")
		}
		switch r.URL.Path {
		case "/ilink/bot/getuploadurl":
			key = data["aeskey"].(string)
			return reply(`{"upload_full_url":"https://test.weixin.qq.com/upload"}`)
		case "/ilink/bot/sendmessage":
			sent++
			msg := data["msg"].(obj)
			if msg["to_user_id"] != "me" || msg["context_token"] != "context" {
				t.Fatal("recipient")
			}
			item := msg["item_list"].([]any)[0].(obj)
			if sent == 3 {
				media := item["file_item"].(obj)["media"].(obj)
				if media["aes_key"] != base64.StdEncoding.EncodeToString([]byte(key)) || media["encrypt_query_param"] != "download" {
					t.Fatal("metadata")
				}
			} else if item["text_item"].(obj)["text"] != "你好" {
				t.Fatal("reply")
			}
			return reply(`{"ret":0}`)
		}
		t.Fatal(r.URL.Path)
		return nil, nil
	})}
	for _, s := range []string{"你好", "我刚才说了什么", "/file"} {
		if e := c.handle(message{Context: "context"}, s); e != nil {
			t.Fatal(e)
		}
	}
	if calls != 2 || sent != 3 {
		t.Fatal(calls, sent)
	}
}

func TestError(t *testing.T) {
	c := client{base: origin, http: &http.Client{Transport: fake(func(r *http.Request) (*http.Response, error) { return reply(`{"ret":-2}`) })}}
	if _, e := c.request("sendmessage", obj{}); e == nil {
		t.Fatal("missed rejection")
	}
	for _, u := range []string{"http://cdn.weixin.qq.com", "https://evil.weixin.qq.com.example.org", "https://evil.com"} {
		if weixinURL(u) {
			t.Fatal(u)
		}
	}
}
