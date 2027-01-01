package gateway

import (
	"errors"
	"golang.org/x/sys/windows"
	"unsafe"
)

func protect(k []byte) ([]byte, error)   { return dpapi(k, true) }
func unprotect(k []byte) ([]byte, error) { return dpapi(k, false) }
func dpapi(k []byte, encrypt bool) ([]byte, error) {
	if len(k) == 0 {
		return nil, errors.New("密钥文件为空")
	}
	in := windows.DataBlob{Size: uint32(len(k)), Data: &k[0]}
	var out windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, 1, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, 1, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, int(out.Size))...), nil
}
