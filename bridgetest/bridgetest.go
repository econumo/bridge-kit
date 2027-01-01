// Package bridgetest is Econumo's side of the protocol, for tests of providers.
package bridgetest

import (
	"bytes"
	"crypto/hpke"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/econumo/bridge-kit/core"
	"github.com/econumo/bridge-kit/internal/seal"
)

const (
	secret       = "test-only-secret-0123456789-0123456789"
	connectionID = "user-1.0"
)

// Answer is what a bridge returned.
type Answer struct {
	Accounts []struct {
		ID           string
		Name         string
		Balance      string
		Org          struct{ Name string }
		Transactions []struct {
			ID      string
			Posted  int64
			Pending bool
			Amount  string
			Payee   string
		}
	}
	Errors     []string
	Ask        *Question
	Error      string
	Connection string
	Ticket     string `json:"disconnect_ticket"`
}

type Question struct {
	ID     string
	Text   string
	Error  string
	Fields []struct{ ID, Type string }
	Image  string
	Link   *struct {
		URL     string
		Returns bool
	}
	OK     bool
	Resend bool
}

// Bridge is a running bridge with the services under test.
type Bridge struct {
	t       testing.TB
	handler http.Handler
	key     hpke.PublicKey
}

func New(t testing.TB, services ...core.Service) *Bridge {
	t.Helper()
	b := &Bridge{t: t}
	var err error
	if b.handler, err = core.NewHandler(core.Config{Secret: secret, Keys: []string{"test-only-key-0123456789-0123456789-01"}}, services...); err != nil {
		t.Fatal(err)
	}
	var list struct {
		AnswerKey string `json:"answer_key"`
	}
	b.Do("GET", "/v1/services", nil, &list)
	if b.key, err = seal.Key(list.AnswerKey); err != nil {
		t.Fatal(err)
	}
	return b
}

// Do sends one request and decodes the answer.
func (b *Bridge) Do(method, path string, body, into any) {
	b.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		b.t.Fatal(err)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(data))
	r.Header.Set("Authorization", "Bearer "+secret)
	w := httptest.NewRecorder()
	b.handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		b.t.Fatalf("%s %s: status %d", method, path, w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
		b.t.Fatal(err)
	}
}

// Disconnect sends a ticket, as Econumo does once a connection is over, and
// returns the error of the answer: "" when the connection has ended.
func (b *Bridge) Disconnect(service, ticket string) string {
	b.t.Helper()
	var a struct{ Error string }
	b.Do("POST", "/v1/disconnect", map[string]string{"service": service, "connection_id": connectionID, "ticket": ticket}, &a)
	return a.Error
}

// Session is one connect or one sync.
type Session struct {
	b       *Bridge
	request map[string]any
}

// Session starts one. Changes replace fields of the request, such as
// "interactive" or "connection".
func (b *Bridge) Session(service string, changes map[string]any) *Session {
	request := map[string]any{
		"service": service, "connection_id": connectionID, "connection": nil, "session": rand.Text(), "balances_only": true, "interactive": true,
		"language": "en", "timezone": "Europe/Kyiv", "callback_url": "https://econumo.example.com/import/bridge-callback",
	}
	maps.Copy(request, changes)
	return &Session{b, request}
}

// Send sends the request again, without answers.
func (s *Session) Send() Answer {
	s.b.t.Helper()
	var a Answer
	s.b.Do("POST", "/v1/accounts", s.request, &a)
	if a.Connection != "" {
		s.request["connection"] = a.Connection
	}
	return a
}

// Wait is Econumo's next request while a question needs no answer.
func (s *Session) Wait(a Answer) Answer {
	s.b.t.Helper()
	s.request["ask"] = a.Ask.ID
	a = s.Send()
	delete(s.request, "ask")
	return a
}

// Cancel is what Econumo sends when the user closes the dialog.
func (s *Session) Cancel() {
	s.b.t.Helper()
	s.request["cancel"] = true
	s.b.Do("POST", "/v1/accounts", s.request, &struct{}{})
	delete(s.request, "cancel")
}

// Settle waits while the bridge is working.
func (s *Session) Settle(a Answer) Answer {
	s.b.t.Helper()
	for a.Ask != nil && len(a.Ask.Fields) == 0 && a.Ask.Link == nil && !a.Ask.OK {
		s.request["ask"] = a.Ask.ID
		a = s.Send()
	}
	delete(s.request, "ask")
	return a
}

// Reply answers the open question and waits for what comes next.
func (s *Session) Reply(a Answer, answers map[string]string) Answer {
	s.b.t.Helper()
	if a.Ask == nil {
		s.b.t.Fatalf("no question to answer: %+v", a)
	}
	info := seal.Info(fmt.Sprint(s.request["service"]), fmt.Sprint(s.request["connection_id"]), fmt.Sprint(s.request["session"]), a.Ask.ID)
	sealed, err := seal.Answers(s.b.key, info, answers)
	if err != nil {
		s.b.t.Fatal(err)
	}
	s.request["ask"], s.request["answers_sealed"] = a.Ask.ID, sealed
	next := s.Send()
	delete(s.request, "answers_sealed")
	return s.Settle(next)
}

// Connection is the newest one the bridge returned.
func (s *Session) Connection() any { return s.request["connection"] }
