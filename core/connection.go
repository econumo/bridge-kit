package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

const (
	maxConnection = 1 << 20
	maxTicket     = 16 << 10
)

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

// One line more than connectionData, so neither opens as the other.
func ticketData(service, connectionID string) []byte {
	return []byte("disconnect ticket\n" + service + "\n" + connectionID)
}

func sealConnection(key string, state []byte, service, connectionID string) string {
	return sealText(key, state, connectionData(service, connectionID))
}

func openConnection(keys []string, connection, service, connectionID string) ([]byte, bool) {
	return openText(keys, connection, connectionData(service, connectionID))
}

func sealTicket(key string, data []byte, service, connectionID string) string {
	return sealText(key, data, ticketData(service, connectionID))
}

func openTicket(keys []string, ticket, service, connectionID string) ([]byte, bool) {
	return openText(keys, ticket, ticketData(service, connectionID))
}

func sealText(key string, plain, data []byte) string {
	return "v1." + base64.RawURLEncoding.EncodeToString(connectionCipher(key).Seal(nil, nil, plain, data))
}

func openText(keys []string, sealed string, data []byte) ([]byte, bool) {
	text, ok := strings.CutPrefix(sealed, "v1.")
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if !ok || err != nil {
		return nil, false
	}
	for _, key := range keys {
		if state, err := connectionCipher(key).Open(nil, nil, raw, data); err == nil {
			return append([]byte{}, state...), true // never nil: nil means "not connected"
		}
	}
	return nil, false
}
