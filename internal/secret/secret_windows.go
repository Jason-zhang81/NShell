package secret

import (
	"encoding/base64"
	"syscall"
	"unsafe"
)

// DPAPI helpers. We wrap CryptProtectData / CryptUnprotectData directly so
// no cgo or third-party dependency is needed. Scope is the current user, which
// means a copied data directory cannot be read by another Windows account.

type dataBlob struct {
	cbData uint32
	pbData *byte
}

var (
	crypt32               = syscall.NewLazyDLL("crypt32.dll")
	procCryptProtectData  = crypt32.NewProc("CryptProtectData")
	procCryptUnprotect    = crypt32.NewProc("CryptUnprotectData")
	procLocalFree         = syscall.NewLazyDLL("kernel32.dll").NewProc("LocalFree")
)

// cryptProtectUser encrypts plaintext for the current Windows user.
func cryptProtectUser(plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, nil
	}
	in := dataBlob{cbData: uint32(len(plain)), pbData: &plain[0]}
	var out dataBlob
	const cryptprotectUIForbidden = 0x1
	r, _, err := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&in)),
		0, 0, 0, 0,
		uintptr(cryptprotectUIForbidden),
		uintptr(unsafe.Pointer(&out)),
	)
	if r == 0 {
		return nil, err
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	buf := make([]byte, out.cbData)
	copy(buf, unsafe.Slice(out.pbData, out.cbData))
	return buf, nil
}

// cryptUnprotectUser decrypts a blob produced by cryptProtectUser.
func cryptUnprotectUser(sealed []byte) ([]byte, error) {
	if len(sealed) == 0 {
		return nil, nil
	}
	in := dataBlob{cbData: uint32(len(sealed)), pbData: &sealed[0]}
	var out dataBlob
	const cryptprotectUIForbidden = 0x1
	r, _, err := procCryptUnprotect.Call(
		uintptr(unsafe.Pointer(&in)),
		0, 0, 0, 0,
		uintptr(cryptprotectUIForbidden),
		uintptr(unsafe.Pointer(&out)),
	)
	if r == 0 {
		return nil, err
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	buf := make([]byte, out.cbData)
	copy(buf, unsafe.Slice(out.pbData, out.cbData))
	return buf, nil
}

// Seal encrypts a secret and returns a base64 string suitable for JSON storage.
func Seal(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	blob, err := cryptProtectUser([]byte(plain))
	if err != nil {
		return "", err
	}
	return "dpapi:" + base64.StdEncoding.EncodeToString(blob), nil
}

// Open decrypts a value produced by Seal. Plain legacy values are returned
// unchanged so older config files keep working.
func Open(stored string) (string, error) {
	if stored == "" {
		return "", nil
	}
	const prefix = "dpapi:"
	if len(stored) < len(prefix) || stored[:len(prefix)] != prefix {
		return stored, nil
	}
	blob, err := base64.StdEncoding.DecodeString(stored[len(prefix):])
	if err != nil {
		return "", err
	}
	plain, err := cryptUnprotectUser(blob)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
