package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

const maxConnection = 1 << 20

func connectionCipher(key string) cipher.AEAD {
	sum := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		panic(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err)
	}
	return aead
}

// The separator cannot appear in either id: both are checked first.
func connectionData(service, connectionID string) []byte {
	return []byte(service + "\n" + connectionID)
}

func sealConnection(key string, state []byte, service, connectionID string) string {
	sealed := connectionCipher(key).Seal(nil, nil, state, connectionData(service, connectionID))
	return "v1." + base64.RawURLEncoding.EncodeToString(sealed)
}

func openConnection(keys []string, connection, service, connectionID string) ([]byte, bool) {
	text, ok := strings.CutPrefix(connection, "v1.")
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if !ok || err != nil {
		return nil, false
	}
	for _, key := range keys {
		if state, err := connectionCipher(key).Open(nil, nil, raw, connectionData(service, connectionID)); err == nil {
			return append([]byte{}, state...), true // never nil: nil means "not connected"
		}
	}
	return nil, false
}
