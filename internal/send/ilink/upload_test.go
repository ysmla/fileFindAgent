package ilink

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"testing"
)

func TestFileRoundTrip(t *testing.T) {
	for _, n := range []int{0, 1, 15, 16, 17, 128 << 10, 256<<10 + 3} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			data := bytes.Repeat([]byte("abcdefg"), n/7+1)[:n]
			pad := aes.BlockSize - n%aes.BlockSize
			var key string
			calls := 0
			c := mock(func(r *http.Request) (*http.Response, error) {
				calls++
				switch r.URL.Path {
				case "/ilink/bot/getuploadurl":
					d := payload(t, r)
					key = d["aeskey"].(string)
					if d["rawfilemd5"] != fmt.Sprintf("%x", md5.Sum(data)) || d["rawsize"] != float64(n) ||
						d["filesize"] != float64(n+pad) || d["to_user_id"] != bound.Owner || d["media_type"] != float64(3) {
						t.Fatal("bad upload ticket")
					}
					return reply(200, `{"upload_param":"a+b="}`), nil
				case "/c2c/upload":
					if r.Header.Get("Authorization") != "" || r.ContentLength != int64(n+pad) || r.URL.Query().Get("encrypted_query_param") != "a+b=" {
						t.Fatal("bad CDN request")
					}
					body, err := io.ReadAll(r.Body)
					if err != nil || len(body) != n+pad {
						t.Fatal(len(body), err)
					}
					raw, err := hex.DecodeString(key)
					if err != nil {
						t.Fatal(err)
					}
					block, err := aes.NewCipher(raw)
					if err != nil {
						t.Fatal(err)
					}
					for i := 0; i < len(body); i += aes.BlockSize {
						block.Decrypt(body[i:], body[i:])
					}
					if !bytes.Equal(body[:n], data) || !bytes.Equal(body[n:], bytes.Repeat([]byte{byte(pad)}, pad)) {
						t.Fatal("file mismatch")
					}
					res := reply(200, "")
					res.Header.Set("x-encrypted-param", "download")
					return res, nil
				case "/ilink/bot/sendmessage":
					msg := payload(t, r)["msg"].(object)
					item := msg["item_list"].([]any)[0].(object)
					file := item["file_item"].(object)
					media := file["media"].(object)
					if msg["to_user_id"] != bound.Owner || msg["context_token"] != "reply" || file["file_name"] != "论文.pdf" ||
						file["len"] != strconv.Itoa(n) || media["encrypt_query_param"] != "download" ||
						media["aes_key"] != base64.StdEncoding.EncodeToString([]byte(key)) {
						t.Fatal("bad media reference")
					}
					return reply(200, `{"message_id":9876543210123456789}`), nil
				}
				t.Fatal(r.URL.Path)
				return nil, nil
			})
			var progress []int64
			m, err := c.Upload(t.Context(), bound, bytes.NewReader(data), "论文.pdf", int64(n), func(p int64) { progress = append(progress, p) })
			if err != nil || calls != 2 || len(progress) == 0 || progress[len(progress)-1] != int64(n) {
				t.Fatal(err, calls, progress)
			}
			for i, p := range progress {
				if p != int64(min(n, (i+1)*(128<<10))) {
					t.Fatalf("progress %v", progress)
				}
			}
			other := bound
			other.Owner = "other"
			if err = c.Submit(t.Context(), other, "reply", m); err == nil {
				t.Fatal("accepted another recipient")
			}
			if err = c.Submit(t.Context(), bound, "reply", m); err != nil || calls != 3 {
				t.Fatal(err, calls)
			}
		})
	}
}

func TestUploadRejectsChangedSource(t *testing.T) {
	data := []byte("test")
	c := mock(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/ilink/bot/getuploadurl" {
			data[0] = 'x'
			return reply(200, `{"upload_full_url":"https://test.weixin.qq.com/cdn"}`), nil
		}
		io.Copy(io.Discard, r.Body)
		res := reply(200, "")
		res.Header.Set("x-encrypted-param", "download")
		return res, nil
	})
	for _, size := range []int64{3, 5, 4} {
		_, err := c.Upload(t.Context(), bound, bytes.NewReader(data), "sample", size, nil)
		if !errors.Is(err, errRead) {
			t.Fatal(size, err)
		}
	}
}

func TestCDNFailure(t *testing.T) {
	for _, status := range []int{0, 200, 403, 503} {
		c := mock(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/ilink/bot/getuploadurl" {
				if status == 0 {
					return reply(200, `{"upload_full_url":"https://example.org/","upload_param":"ignored"}`), nil
				}
				return reply(200, `{"upload_full_url":"https://test.weixin.qq.com/cdn"}`), nil
			}
			if status == 0 || r.URL.Path != "/cdn" {
				t.Fatal("untrusted CDN")
			}
			// Return before consuming the stream: must not block its producer.
			return reply(status, ""), nil
		})
		_, err := c.Upload(t.Context(), bound, bytes.NewReader([]byte{1}), "sample", 1, nil)
		if err == nil || errors.Is(err, ErrTemporary) != (status == 200 || status == 503) {
			t.Fatal(status, err)
		}
	}
}

func TestUploadCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := mock(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/ilink/bot/getuploadurl" {
			return reply(200, `{"upload_param":"ticket"}`), nil
		}
		cancel()
		return nil, ctx.Err()
	})
	_, err := c.Upload(ctx, bound, bytes.NewReader([]byte{1}), "sample", 1, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type zeros struct{}

func (zeros) ReadAt(buf []byte, off int64) (int, error) { clear(buf); return len(buf), nil }

// Synthetic source and local sink: measures Go allocations for a full
// two-pass 100 MiB upload, excluding disk, network, and phone download.
func BenchmarkUpload100MiB(b *testing.B) {
	const size = 100 << 20
	c := mock(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/ilink/bot/getuploadurl" {
			return reply(200, `{"upload_param":"ticket"}`), nil
		}
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil || n != size+aes.BlockSize {
			b.Fatal(n, err)
		}
		res := reply(200, "")
		res.Header.Set("x-encrypted-param", "download")
		return res, nil
	})
	b.ReportAllocs()
	b.SetBytes(size)
	for b.Loop() {
		if _, err := c.Upload(b.Context(), bound, io.NewSectionReader(zeros{}, 0, size), "sample", size, nil); err != nil {
			b.Fatal(err)
		}
	}
}
