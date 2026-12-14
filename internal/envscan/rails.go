package envscan

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

// Master key states for a Rails encrypted credentials file.
const (
	MasterKeyOpens   = "opens"   // the key decrypts the file
	MasterKeyMissing = "missing" // no key is set
	MasterKeyWrong   = "wrong"   // a key is set and does not decrypt the file
	MasterKeyUnknown = "unknown" // the file is not in the format Rails writes
)

// RailsMasterKeyState tests a master key against an encrypted credentials
// file the way Rails opens it: AES-128-GCM over
// base64(ciphertext)--base64(iv)--base64(tag).
func RailsMasterKeyState(encrypted []byte, key string) string {
	parts := strings.Split(strings.TrimSpace(string(encrypted)), "--")
	if len(parts) != 3 {
		return MasterKeyUnknown
	}
	var raw [3][]byte
	for i, part := range parts {
		decoded, err := base64.StdEncoding.DecodeString(part)
		if err != nil {
			return MasterKeyUnknown
		}
		raw[i] = decoded
	}
	if len(raw[1]) != 12 || len(raw[2]) != 16 {
		return MasterKeyUnknown
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return MasterKeyMissing
	}
	if err := openRailsCredentials(raw[0], raw[1], raw[2], key); err != nil {
		return MasterKeyWrong
	}
	return MasterKeyOpens
}

func openRailsCredentials(ciphertext, iv, tag []byte, key string) error {
	secret, err := hex.DecodeString(key)
	if err != nil || len(secret) != 16 {
		return errors.New("a Rails master key is 32 hexadecimal characters")
	}
	block, err := aes.NewCipher(secret)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	_, err = gcm.Open(nil, iv, append(append([]byte{}, ciphertext...), tag...), nil)
	return err
}
