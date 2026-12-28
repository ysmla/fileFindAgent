// Package localdata protects application state for the current Windows user.
package localdata

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"unsafe"

	"golang.org/x/sys/windows"
)

// DPAPI defaults to the current user, never the machine. We also bind each
// ciphertext to its intended use (login, cursor, message or model settings).
func dpapi(data, purpose []byte, protect bool) ([]byte, error) {
	if len(data) == 0 || len(data) > math.MaxUint32 || len(purpose) == 0 || len(purpose) > math.MaxUint32 {
		return nil, errors.New("无效的本地数据")
	}
	input := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	entropy := windows.DataBlob{Size: uint32(len(purpose)), Data: &purpose[0]}
	var out windows.DataBlob
	var err error
	if protect {
		err = windows.CryptProtectData(&input, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&input, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	buf := unsafe.Slice(out.Data, out.Size)
	defer clear(buf)
	return bytes.Clone(buf), nil
}

// ProtectJSON encodes and encrypts v using a nonempty, application-defined purpose.
func ProtectJSON(purpose []byte, v any) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	defer clear(data)
	return dpapi(data, purpose, true)
}

// UnprotectJSON requires the same user and purpose passed to ProtectJSON.
func UnprotectJSON(purpose, ciphertext []byte, dst any) error {
	data, err := dpapi(ciphertext, purpose, false)
	if err != nil {
		return err
	}
	defer clear(data)
	return json.Unmarshal(data, dst)
}
