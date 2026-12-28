package send

import (
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"filefindagent/internal/localdata"
	"golang.org/x/sys/windows"
)

// Newly created application directories only grant the current user and
// SYSTEM access. Never rewrite ACLs on an existing user-selected directory.
func makeStoreDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(
		"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err = windows.CreateDirectory(path, &sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	attr, err := windows.GetFileAttributes(path)
	if err != nil {
		return err
	}
	if attr&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || attr&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("无效的微信数据目录")
	}
	return nil
}

func protectJSON(purpose []byte, v any) ([]byte, error) {
	return localdata.ProtectJSON(purpose, v)
}

func unprotectJSON(purpose, ciphertext []byte, dst any) error {
	return localdata.UnprotectJSON(purpose, ciphertext, dst)
}
