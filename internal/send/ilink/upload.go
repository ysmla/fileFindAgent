package ilink

import (
	"context"
	"crypto/aes"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Media is an in-memory capability for this recipient. Uploading to the CDN
// and submitting the message are separate so a crash need not replay a send.
type Media struct {
	owner, param, key, name string
	size                    int64
}

var errRead = errors.New("无法读取原文件或文件已改变")

// walk reads exactly the declared file size, including an EOF check, and
// calculates the plaintext MD5 required by getuploadurl. consume may encrypt
// the buffer in-place. All non-final chunks have an integral number of blocks.
func walk(ctx context.Context, r io.ReadSeeker, size int64, buf []byte, consume func([]byte) error) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if off, err := r.Seek(0, io.SeekStart); err != nil || off != 0 {
		return "", errRead
	}
	h := md5.New()
	for size > 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		chunk := buf[:min(int64(len(buf)), size)]
		if _, err := io.ReadFull(r, chunk); err != nil {
			return "", errRead
		}
		h.Write(chunk)
		size -= int64(len(chunk))
		if consume != nil {
			if err := consume(chunk); err != nil {
				return "", err
			}
		}
	}
	if n, err := r.Read(buf[:1]); n != 0 || err != io.EOF {
		return "", errRead
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Upload reuses the caller's open handle and reports cumulative plaintext
// bytes handed to the HTTP transport, not an acknowledgment from the CDN.
func (c *Client) Upload(ctx context.Context, b Binding, r io.ReadSeeker, name string, size int64, progress func(int64)) (Media, error) {
	if !b.Valid() || r == nil || name == "" || strings.ContainsAny(name, "/\\\x00") || size < 0 || size > math.MaxInt64-aes.BlockSize {
		return Media{}, errInvalid
	}
	const chunkSize = 128 << 10
	buf := make([]byte, chunkSize, chunkSize+aes.BlockSize)
	digest, err := walk(ctx, r, size, buf, nil)
	if err != nil {
		return Media{}, err
	}
	var key [aes.BlockSize]byte
	rand.Read(key[:])
	keyHex, fileKey := hex.EncodeToString(key[:]), randomHex()
	padded := size + aes.BlockSize - size%aes.BlockSize
	ticket, err := c.request(ctx, b, "getuploadurl", object{
		"filekey": fileKey, "media_type": 3, "to_user_id": b.Owner, "rawsize": size,
		"rawfilemd5": digest, "filesize": padded, "no_need_thumb": true, "aeskey": keyHex,
	})
	if err != nil {
		return Media{}, err
	}
	dest := ticket.Full
	if dest == "" && ticket.Param != "" {
		dest = "https://novac2c.cdn.weixin.qq.com/c2c/upload?encrypted_query_param=" + url.QueryEscape(ticket.Param) + "&filekey=" + fileKey
	}
	if !trusted(dest, false) {
		return Media{}, errProtocol
	}

	// iLink requires AES-128-ECB and PKCS#7, including a full extra
	// block when the file is empty or its length is a multiple of 16.
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return Media{}, err
	}
	param, err := c.postCDN(ctx, dest, padded, func(w io.Writer) error {
		var sent int64
		encrypt := func(chunk []byte) error {
			sent += int64(len(chunk))
			if sent == size {
				pad := byte(padded - size)
				for range pad {
					chunk = append(chunk, pad)
				}
			}
			for i := 0; i < len(chunk); i += aes.BlockSize {
				block.Encrypt(chunk[i:], chunk[i:])
			}
			if _, err := w.Write(chunk); err != nil {
				return err
			}
			if progress != nil {
				progress(sent)
			}
			return nil
		}
		actual, err := walk(ctx, r, size, buf, encrypt)
		if err != nil {
			return err
		}
		if actual != digest {
			return errRead
		}
		if size == 0 {
			return encrypt(buf[:0])
		}
		return nil
	})
	if err != nil {
		return Media{}, err
	}
	return Media{owner: b.Owner, param: param, key: base64.StdEncoding.EncodeToString([]byte(keyHex)), name: name, size: size}, nil
}

func (c *Client) postCDN(ctx context.Context, dest string, length int64, produce func(io.Writer) error) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	reader, writer := io.Pipe()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, dest, reader)
	if err != nil {
		return "", errInvalid
	}
	req.ContentLength = length
	req.Header.Set("Content-Type", "application/octet-stream")
	done := make(chan error, 1)
	go func() {
		err := produce(writer)
		writer.CloseWithError(err)
		done <- err
	}()
	res, err := c.http.Do(req)
	// Even an early response or a transport failure must release the producer
	// before the caller closes or rewinds the selected file.
	reader.Close()
	streamErr := <-done
	if res != nil {
		defer res.Body.Close()
	}
	if streamErr != nil && !errors.Is(streamErr, io.ErrClosedPipe) {
		return "", streamErr
	}
	if err != nil {
		return "", errors.Join(ErrTemporary, ctx.Err())
	}
	if res.StatusCode >= 400 && res.StatusCode < 500 {
		return "", fmt.Errorf("微信 CDN 拒绝上传 (HTTP %d)", res.StatusCode)
	}
	param := res.Header.Get("x-encrypted-param")
	if res.StatusCode != 200 || param == "" || streamErr != nil {
		return "", ErrTemporary
	}
	return param, nil
}

func (c *Client) Submit(ctx context.Context, b Binding, reply string, m Media) error {
	if m.owner != b.Owner || m.param == "" || m.key == "" {
		return errInvalid
	}
	media := object{"encrypt_query_param": m.param, "aes_key": m.key, "encrypt_type": 1}
	file := object{"media": media, "file_name": m.name, "len": strconv.FormatInt(m.size, 10)}
	return c.send(ctx, b, reply, object{"type": 4, "file_item": file})
}
