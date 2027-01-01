// A complete bridge for one bank that gives its customers an API token.
package main

import (
	"cmp"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
)

type request struct {
	Service      string            `json:"service"`
	ConnectionID string            `json:"connection_id"`
	Connection   string            `json:"connection"`
	BalancesOnly bool              `json:"balances_only"`
	StartDate    int64             `json:"start_date"`
	EndDate      int64             `json:"end_date"`
	Interactive  bool              `json:"interactive"`
	Answers      map[string]string `json:"answers"`
}

type object = map[string]any

var (
	secret = os.Getenv("BRIDGE_SECRET")
	keys   = strings.Split(os.Getenv("BRIDGE_KEY"), ",")
)

func main() {
	for _, key := range keys {
		if len(key) < 32 || len(secret) < 32 || key == secret {
			log.Fatal("BRIDGE_SECRET and BRIDGE_KEY need at least 32 characters each and must differ")
		}
	}
	http.HandleFunc("GET /v1/services", withSecret(services))
	http.HandleFunc("POST /v1/accounts", withSecret(accounts))
	log.Fatal(http.ListenAndServe(":"+cmp.Or(os.Getenv("PORT"), "8192"), nil))
}

func withSecret(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		given := []byte(r.Header.Get("Authorization"))
		if subtle.ConstantTimeCompare(given, []byte("Bearer "+secret)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		next(w, r)
	}
}

func services(w http.ResponseWriter, r *http.Request) {
	json.NewEncoder(w).Encode(object{"services": []object{
		{"id": "examplebank", "name": "Example Bank", "countries": []string{"IE"}, "background": true},
	}})
}

func accounts(w http.ResponseWriter, r *http.Request) {
	var req request
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	json.NewEncoder(w).Encode(answer(req))
}

func answer(req request) object {
	if req.Service != "examplebank" {
		return object{"error": "unsupported"}
	}
	token := strings.TrimSpace(req.Answers["token"])
	typed := token != ""
	if !typed {
		if req.Connection == "" && req.Interactive {
			return askToken("")
		} else if req.Connection == "" {
			return object{"error": "needs_user"}
		}
		var ok bool
		if token, ok = open(req.Connection, req.Service, req.ConnectionID); !ok {
			return object{"error": "sign_in_again"}
		}
	}
	list, err := readBank(token, req)
	switch {
	case errors.Is(err, errBadToken) && typed:
		return askToken("wrong_answer")
	case errors.Is(err, errBadToken):
		return object{"error": "sign_in_again"}
	case err != nil:
		return object{"error": "try_later"}
	}
	return object{"accounts": list, "connection": seal(token, req.Service, req.ConnectionID)}
}

func askToken(problem string) object {
	return object{"ask": object{
		"id": rand.Text(), "error": problem, "text": "Create a token in Example Bank under Profile, API.",
		"fields": []object{{"id": "token", "type": "password", "label": "API token"}},
	}}
}

// The connection is encrypted, and opens only for the same service and user.
func seal(text, service, connectionID string) string {
	sealed := gcm(keys[0]).Seal(nil, nil, []byte(text), []byte(service+"\n"+connectionID))
	return "v1." + base64.RawURLEncoding.EncodeToString(sealed)
}

func open(connection, service, connectionID string) (string, bool) {
	raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(connection, "v1."))
	for _, key := range keys {
		text, err := gcm(key).Open(nil, nil, raw, []byte(service+"\n"+connectionID))
		if err == nil {
			return string(text), true
		}
	}
	return "", false
}

// The nonce is random and written in front of the encrypted text.
func gcm(key string) cipher.AEAD {
	sum := sha256.Sum256([]byte(key))
	block, _ := aes.NewCipher(sum[:])
	aead, _ := cipher.NewGCMWithRandomNonce(block)
	return aead
}

var errBadToken = errors.New("the bank refused the token")

// Everything about your bank goes here. This made-up one knows a single token.
func readBank(token string, req request) ([]object, error) {
	if token != "demo-token" {
		return nil, errBadToken
	}
	rows := []object{}
	if posted := int64(1772366400); !req.BalancesOnly && req.StartDate <= posted && posted < req.EndDate {
		rows = append(rows, object{"id": "t-1", "posted": posted, "amount": "-4.50", "payee": "Corner Coffee"})
	}
	return []object{{"id": "checking", "name": "Checking", "currency": "EUR",
		"balance": "1520.37", "transactions": rows}}, nil
}
