// Package seal encrypts answers as Econumo's browser side does, for the tests
// and the checker.
package seal

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/base64"
	"encoding/json"
	"strings"
)

// Key reads a bridge's answer_key.
func Key(answerKey string) (hpke.PublicKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(answerKey)
	if err != nil {
		return nil, err
	}
	public, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return nil, err
	}
	return hpke.NewDHKEMPublicKey(public)
}

// Info names the request the answers belong to.
func Info(service, connectionID, session, ask string) []byte {
	return []byte(strings.Join([]string{"econumo-bridge answers", service, connectionID, session, ask}, "\n"))
}

func Answers(key hpke.PublicKey, info []byte, answers map[string]string) (string, error) {
	text, err := json.Marshal(answers)
	if err != nil {
		return "", err
	}
	text = append(text, bytes.Repeat([]byte(" "), (256-len(text)%256)%256)...)
	sealed, err := hpke.Seal(key, hpke.HKDFSHA256(), hpke.AES256GCM(), info, text)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}
