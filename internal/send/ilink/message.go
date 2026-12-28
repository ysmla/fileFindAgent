package ilink

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
)

type Message struct {
	ID, Context, Text string
}

type incoming struct {
	ID      json.RawMessage `json:"message_id"`
	From    string          `json:"from_user_id"`
	Group   string          `json:"group_id"`
	Context string          `json:"context_token"`
	Type    int             `json:"message_type"`
	Created json.RawMessage `json:"create_time_ms"`
	Items   []struct {
		Type int
		Text struct{ Text string } `json:"text_item"`
	} `json:"item_list"`
}

func (m incoming) id() string {
	// Preserve integers larger than 2^53, normalize numeric and quoted IDs.
	raw := string(m.ID)
	if raw != "" && raw != "null" {
		if m.ID[0] == '"' {
			var id string
			if json.Unmarshal(m.ID, &id) == nil {
				return strings.TrimSpace(id)
			}
			return ""
		}
		if strings.Trim(raw, "0123456789") == "" {
			return raw
		}
		return ""
	}
	// Older messages can lack an ID. Retain no plaintext context token
	// or body in the deduplication key after processing.
	return fmt.Sprintf("fallback:%x", sha256.Sum256([]byte(m.Context+"\x00"+string(m.Created)+"\x00"+m.Items[0].Text.Text)))
}

// Poll accepts only one-to-one text sent by the bound owner.
func (c *Client) Poll(ctx context.Context, b Binding, cursor string) ([]Message, string, error) {
	r, err := c.request(ctx, b, "getupdates", object{"get_updates_buf": cursor})
	if err != nil {
		return nil, cursor, err
	}
	var msgs []Message
	for _, m := range r.Msgs {
		if m.From != b.Owner || m.Type != 1 || m.Group != "" || strings.TrimSpace(m.Context) == "" || len(m.Items) != 1 || m.Items[0].Type != 1 {
			continue
		}
		id, text := m.id(), strings.TrimSpace(m.Items[0].Text.Text)
		if id != "" && text != "" {
			msgs = append(msgs, Message{id, m.Context, text})
		}
	}
	if r.Cursor != "" {
		cursor = r.Cursor
	}
	return msgs, cursor, nil
}

func (c *Client) send(ctx context.Context, b Binding, reply string, item object) error {
	if strings.TrimSpace(reply) == "" {
		return errInvalid
	}
	msg := object{
		"from_user_id": "", "to_user_id": b.Owner, "context_token": reply, "client_id": randomHex(),
		"message_type": 2, "message_state": 2, "item_list": []object{item},
	}
	_, err := c.request(ctx, b, "sendmessage", object{"msg": msg})
	return err
}

func (c *Client) Text(ctx context.Context, b Binding, reply, text string) error {
	if strings.TrimSpace(text) == "" {
		return errInvalid
	}
	return c.send(ctx, b, reply, object{"type": 1, "text_item": object{"text": text}})
}
