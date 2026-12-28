package ilink

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
)

// QR returns an opaque login handle and the content to encode for display.
func (c *Client) QR(ctx context.Context) (code, image string, err error) {
	r, err := c.request(ctx, Binding{BaseURL: origin}, "get_bot_qrcode?bot_type=3", object{"local_token_list": []string{}})
	if err != nil {
		return "", "", err
	}
	if r.Qrcode == "" || r.Image == "" {
		return "", "", errProtocol
	}
	return r.Qrcode, r.Image, nil
}

// Confirm asks for a PIN only if the phone requires one for this binding.
// There is no secondary in-chat activation step.
func (c *Client) Confirm(ctx context.Context, code string, pin func(context.Context) (string, error)) (Binding, error) {
	if code == "" {
		return Binding{}, errInvalid
	}
	ctx, cancel := context.WithTimeoutCause(ctx, 5*time.Minute, ErrQRExpired)
	defer cancel()
	b := Binding{BaseURL: origin}
	digits := ""
	for {
		path := "get_qrcode_status?qrcode=" + url.QueryEscape(code)
		if digits != "" {
			path += "&verify_code=" + url.QueryEscape(digits)
		}
		r, err := c.request(ctx, b, path, nil)
		if ctx.Err() != nil {
			return Binding{}, context.Cause(ctx)
		}
		if errors.Is(err, ErrTemporary) {
			r.Status = "wait"
		} else if err != nil {
			return Binding{}, err
		}
		switch r.Status {
		case "wait":
		case "scaned":
			digits = ""
		case "scaned_but_redirect":
			b.BaseURL = "https://" + r.Redirect
			if !trusted(b.BaseURL, true) {
				return Binding{}, errProtocol
			}
		case "expired", "verify_code_blocked":
			return Binding{}, ErrQRExpired
		case "confirmed":
			if r.BaseURL != "" {
				b.BaseURL = strings.TrimSuffix(r.BaseURL, "/")
			}
			b.Token, b.Owner = r.Token, r.Owner
			if !b.Valid() {
				return Binding{}, errProtocol
			}
			return b, nil
		case "binded_redirect":
			return Binding{}, errors.New("微信已绑定，未返回新凭据")
		default:
			if !strings.Contains(r.Status, "need_verifycode") {
				return Binding{}, errProtocol
			}
			if pin == nil {
				return Binding{}, errors.New("微信要求输入手机显示的配对码")
			}
			digits, err = pin(ctx)
			if err != nil {
				return Binding{}, err
			}
			digits = strings.TrimSpace(digits)
			if digits == "" || strings.Trim(digits, "0123456789") != "" {
				return Binding{}, errInvalid
			}
		}
		select {
		case <-ctx.Done():
			return Binding{}, context.Cause(ctx)
		case <-time.After(time.Second):
		}
	}
}
