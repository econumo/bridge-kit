package core

import (
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
)

// answerKeys are derived from BRIDGE_KEY, so there is nothing more to set up.
// The first is published; answers sealed to any of them open.
type answerKeys []hpke.PrivateKey

func newAnswerKeys(keys []string) (answerKeys, error) {
	var out answerKeys
	for _, key := range keys {
		seed, err := hkdf.Key(sha256.New, []byte(key), nil, "econumo-bridge answer key", 32)
		if err != nil {
			return nil, err
		}
		private, err := ecdh.X25519().NewPrivateKey(seed)
		if err != nil {
			return nil, err
		}
		k, err := hpke.NewDHKEMPrivateKey(private)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, nil
}

func (k answerKeys) public() string {
	return base64.RawURLEncoding.EncodeToString(k[0].PublicKey().Bytes())
}

func answersInfo(service, connectionID, session, ask string) []byte {
	return []byte(strings.Join([]string{"econumo-bridge answers", service, connectionID, session, ask}, "\n"))
}

func (k answerKeys) open(r *wireRequest) (map[string]string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(r.AnswersSealed)
	if err != nil || r.Answers != nil {
		return nil, false
	}
	info := answersInfo(r.Service, r.ConnectionID, r.Session, r.Ask)
	for _, key := range k {
		text, err := hpke.Open(key, hpke.HKDFSHA256(), hpke.AES256GCM(), info, raw)
		if err != nil {
			continue
		}
		var answers map[string]string
		if json.Unmarshal(text, &answers) != nil || answers == nil {
			return nil, false
		}
		return answers, true
	}
	return nil, false
}
