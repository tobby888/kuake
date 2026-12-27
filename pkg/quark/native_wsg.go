package quark

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// The constants and wire formats below were recovered from the official
// Windows desktop client 7.7.5.1119 (quark.dll). They intentionally live
// behind small, testable primitives; callers normally use the account helpers
// in native_account.go rather than these functions directly.

const nativeWSGNumber uint16 = 0x3714 // production account/kuus key number (14100)

// nativeWSGSeeds returns the ASCII key seed for one of the five WSG key-table
// entries. The official client decrypts the 48-byte table records at runtime
// with AES-128-CBC (key = IV = "d0fa89f19af4fe4c"); the resulting seeds are
// kept here so an independent client does not need the official binary.
func nativeWSGSeed(number uint16) ([]byte, bool) {
	switch number {
	case 0x35e8:
		return []byte("0C354DA4-BF4C-4B56-B083-5FA1DF5C51F3"), true
	case 0x35e9:
		return []byte("C88EAC2B-F07C-4FE2-ABDF-C8F049C46C7B"), true
	case 0x3714:
		return []byte("64b6dab569294b3e99ad04e140b66302"), true
	case 0x3777:
		return []byte("b16c390a130e4b91b68b96fdadf92922"), true
	case 0xffff:
		return []byte("87f85107d1152d7f5c4ba01a8c27e106"), true
	default:
		return nil, false
	}
}

// nativeWSGDerivedKey reproduces the per-entry AES key/IV derivation:
// lowercase hex(MD5(seed ASCII))[0:16], used as both the AES-128 key and IV.
func nativeWSGDerivedKey(number uint16) ([]byte, error) {
	seed, ok := nativeWSGSeed(number)
	if !ok {
		return nil, fmt.Errorf("native wsg: unsupported key number %#x", number)
	}
	sum := md5.Sum(seed)
	full := hex.EncodeToString(sum[:])
	return []byte(full[:16]), nil
}

// nativeWSGSign reproduces quantum.wsg.sign: a four-character big-endian key
// number followed by lowercase hex HMAC-SHA1(seed, data).
func nativeWSGSign(number uint16, data []byte) (string, error) {
	seed, ok := nativeWSGSeed(number)
	if !ok {
		return "", fmt.Errorf("native wsg: unsupported key number %#x", number)
	}
	mac := hmac.New(sha1.New, seed)
	_, _ = mac.Write(data)
	var prefix [2]byte
	binary.BigEndian.PutUint16(prefix[:], number)
	return hex.EncodeToString(prefix[:]) + hex.EncodeToString(mac.Sum(nil)), nil
}

func nativePKCS7Pad(data []byte, blockSize int) []byte {
	n := blockSize - len(data)%blockSize
	out := make([]byte, len(data)+n)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(n)
	}
	return out
}

func nativePKCS7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("native wsg: invalid padded length")
	}
	n := int(data[len(data)-1])
	if n < 1 || n > blockSize || n > len(data) {
		return nil, errors.New("native wsg: invalid padding")
	}
	for _, b := range data[len(data)-n:] {
		if int(b) != n {
			return nil, errors.New("native wsg: invalid padding")
		}
	}
	return data[:len(data)-n], nil
}

// nativeWSGEncryptBase64 reproduces quantum.wsg.encrypt / BizPrivate encrypt:
// base64(big-endian uint16(number) || AES-128-CBC-PKCS7(plain)).
// Empty plaintext is valid in the primitive; the public JS wrappers reject it
// before calling native.
func nativeWSGEncryptBase64(number uint16, plain []byte) (string, error) {
	key, err := nativeWSGDerivedKey(number)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	padded := nativePKCS7Pad(plain, aes.BlockSize)
	out := make([]byte, 2+len(padded))
	binary.BigEndian.PutUint16(out[:2], number)
	cipher.NewCBCEncrypter(block, key).CryptBlocks(out[2:], padded)
	return base64.StdEncoding.EncodeToString(out), nil
}

// nativeWSGDecryptBase64 decodes the two-byte key number and AES-CBC payload.
func nativeWSGDecryptBase64(encoded string) (uint16, []byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return 0, nil, fmt.Errorf("native wsg: decode base64: %w", err)
	}
	if len(raw) < 18 || (len(raw)-2)%aes.BlockSize != 0 {
		return 0, nil, fmt.Errorf("native wsg: invalid ciphertext length %d", len(raw))
	}
	number := binary.BigEndian.Uint16(raw[:2])
	key, err := nativeWSGDerivedKey(number)
	if err != nil {
		return 0, nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return 0, nil, err
	}
	plain := make([]byte, len(raw)-2)
	cipher.NewCBCDecrypter(block, key).CryptBlocks(plain, raw[2:])
	plain, err = nativePKCS7Unpad(plain, aes.BlockSize)
	if err != nil {
		return 0, nil, err
	}
	return number, plain, nil
}
