package main

import (
	"bytes"
	"crypto/aes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strconv"
)

// iLink requires AES-128-ECB with PKCS#7 padding and a plaintext MD5.
func (c *client) attachment(mib int) (obj, error) {
	name := "filefind-test.txt"
	data := []byte("FileFindAgent 微信文件传输测试\r\n")
	if mib > 0 {
		name = fmt.Sprintf("test-%dMiB.bin", mib)
		data = random(mib << 20)
	}
	size := len(data)
	fmt.Printf("测试文件 %s %d bytes SHA256=%x\n", name, size, sha256.Sum256(data))
	digest := md5.Sum(data)
	key := random(16)
	keyHex := hex.EncodeToString(key)
	fileKey := hex.EncodeToString(random(16))
	pad := aes.BlockSize - size%aes.BlockSize
	buf := make([]byte, size+pad)
	copy(buf, data)
	for i := size; i < len(buf); i++ {
		buf[i] = byte(pad)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	for i := 0; i < len(buf); i += aes.BlockSize {
		block.Encrypt(buf[i:], buf[i:])
	}
	r, err := c.request("getuploadurl", obj{"filekey": fileKey, "media_type": 3, "to_user_id": c.owner, "rawsize": size, "rawfilemd5": hex.EncodeToString(digest[:]), "filesize": len(buf), "no_need_thumb": true, "aeskey": keyHex})
	if err != nil {
		return nil, err
	}
	dest := r.Full
	if dest == "" && r.Param != "" {
		dest = "https://novac2c.cdn.weixin.qq.com/c2c/upload?encrypted_query_param=" + url.QueryEscape(r.Param) + "&filekey=" + fileKey
	}
	if !weixinURL(dest) {
		return nil, errors.New("微信未提供可信上传地址")
	}
	res, err := c.http.Post(dest, "application/octet-stream", bytes.NewReader(buf))
	if err != nil {
		return nil, errors.New("CDN 请求失败或超时")
	}
	defer res.Body.Close()
	param := res.Header.Get("x-encrypted-param")
	if res.StatusCode != 200 || param == "" {
		return nil, fmt.Errorf("CDN 未确认上传 HTTP %d", res.StatusCode)
	}
	media := obj{"encrypt_query_param": param, "aes_key": base64.StdEncoding.EncodeToString([]byte(keyHex)), "encrypt_type": 1}
	return obj{"type": 4, "file_item": obj{"media": media, "file_name": name, "len": strconv.Itoa(size)}}, nil
}
