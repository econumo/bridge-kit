package main

import (
	"bytes"
	"crypto/hpke"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/econumo/bridge-kit/internal/seal"
)

type service struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Banks      []string `json:"banks"`
	BankSearch bool     `json:"bank_search"`
	BanksURL   string   `json:"banks_url"`
	SignupURL  string   `json:"signup_url"`
	Background bool     `json:"background"`
	MaxDays    int      `json:"max_days"`
	Logo       string   `json:"logo"`
}

type reply struct {
	Accounts   []account `json:"accounts"`
	Errors     []string  `json:"errors"`
	Ask        *question `json:"ask"`
	Error      string    `json:"error"`
	Connection string    `json:"connection"`
	Ticket     string    `json:"disconnect_ticket"`
}

type account struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Currency     string        `json:"currency"`
	Balance      string        `json:"balance"`
	Transactions []transaction `json:"transactions"`
}

type transaction struct {
	ID          string `json:"id"`
	Posted      int64  `json:"posted"`
	Pending     bool   `json:"pending"`
	Amount      string `json:"amount"`
	Payee       string `json:"payee"`
	Description string `json:"description"`
}

type question struct {
	ID     string  `json:"id"`
	Title  string  `json:"title"`
	Text   string  `json:"text"`
	Error  string  `json:"error"`
	Fields []field `json:"fields"`
	Image  string  `json:"image"`
	Link   *struct {
		URL     string `json:"url"`
		Returns bool   `json:"returns"`
	} `json:"link"`
	OK     bool `json:"ok"`
	Resend bool `json:"resend"`
}

type field struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Label string `json:"label"`
	Hint  string `json:"hint"`
}

// waiting is true for a question with nothing to answer.
func (q *question) returns() bool { return q.Link != nil && q.Link.Returns }

func (q *question) waiting() bool { return len(q.Fields) == 0 && !q.returns() && !q.OK }

func (q *question) texts() string {
	parts := []string{q.Title, q.Text}
	for _, f := range q.Fields {
		parts = append(parts, f.Label, f.Hint)
	}
	return strings.Join(parts, "\n")
}

const (
	callback  = "https://econumo.example.com/import/bridge-callback"
	slowest   = 30 * time.Second
	maxAnswer = 16 << 20
)

var (
	validID      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	validService = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	validAmount  = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
	knownErrors  = map[string]bool{"sign_in_again": true, "needs_user": true, "try_later": true, "unsupported": true}
)

// checker is one run against one bridge.
type checker struct {
	*report
	url     string
	secret  string
	http    *http.Client
	key     hpke.PublicKey // nil: the bridge takes readable answers
	answers map[string]map[string]string
	started time.Time

	noSessions, wrongAnswers bool

	private map[string]bool   // must not be in the log
	states  map[string]string // the session each OAuth state was seen in
	tickets map[string]string // the newest of each service
}

var errStop = errors.New("stop")

// send does one request. It follows no redirect.
func (c *checker) send(method, path, authorization string, body any) (int, []byte, error) {
	var data io.Reader
	if body != nil {
		text, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		data = bytes.NewReader(text)
	}
	r, err := http.NewRequest(method, c.url+path, data)
	if err != nil {
		return 0, nil, err
	}
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	start := time.Now()
	w, err := c.http.Do(r)
	if err != nil {
		if time.Since(start) >= slowest {
			c.check("N5", false, "%s %s: no answer in time", method, path)
		}
		return 0, nil, fmt.Errorf("%s %s: no answer", method, path)
	}
	defer w.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(w.Body, maxAnswer+1))
	c.check("N5", time.Since(start) < slowest, "%s %s took %d seconds", method, path, int(time.Since(start).Seconds()))
	c.check("G3", len(raw) <= maxAnswer, "%s: the answer is too large", path)
	return w.StatusCode, raw, err
}

func (c *checker) bearer() string { return "Bearer " + c.secret }

// session is one connect or one sync.
type session struct {
	c       *checker
	name    string // of the service
	request map[string]any
	last    map[string]any // the last request that carried answers
	asked   map[string]bool
	shown   string // texts before the user typed anything
	typed   []string
}

func (c *checker) session(service, connectionID string, changes map[string]any) *session {
	id := rand.Text()
	c.private[id] = true
	request := map[string]any{
		"service": service, "connection_id": connectionID, "connection": nil, "session": id, "balances_only": true,
		"interactive": true, "language": "en", "timezone": "Europe/Kyiv", "callback_url": callback,
	}
	maps.Copy(request, changes)
	return &session{c: c, name: service, request: request, asked: map[string]bool{}}
}

// post sends a request and checks everything that can be seen in one answer.
func (s *session) post(request map[string]any) (reply, error) {
	c := s.c
	var a reply
	status, raw, err := c.send("POST", "/v1/accounts", c.bearer(), request)
	if err != nil {
		c.check("format", false, "%s: %v", s.name, err)
		return a, errStop
	}
	if !c.check("A7", status == http.StatusOK, "%s: status %d", s.name, status) {
		return a, errStop
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		c.check("format", false, "%s: an answer is not the JSON of the guide", s.name)
		return a, errStop
	}
	kinds := 0
	for _, is := range []bool{a.Accounts != nil, a.Ask != nil, a.Error != ""} {
		if is {
			kinds++
		}
	}
	if !c.check("format", kinds == 1, "%s: an answer has to be accounts, ask or error, and only one of them", s.name) {
		return a, errStop
	}
	if a.Error != "" {
		c.check("A7", knownErrors[a.Error], "%s: an unknown error code", s.name)
	}
	if a.Ask != nil {
		s.checkQuestion(a.Ask, request["interactive"] == true)
	}
	if a.Accounts != nil {
		s.checkAccounts(a, request)
	}
	for _, text := range a.Errors {
		s.checkEcho(text)
	}
	if a.Connection != "" {
		c.check("C4", len(a.Connection) <= 1<<20, "%s: %d bytes", s.name, len(a.Connection))
		s.checkSealed(a.Connection)
		s.request["connection"] = a.Connection
		c.private[a.Connection] = true
	}
	if a.Ticket != "" {
		c.check("D3", len(a.Ticket) <= 16<<10, "%s: %d bytes", s.name, len(a.Ticket))
		s.checkSealed(a.Ticket)
		c.tickets[s.name], c.private[a.Ticket] = a.Ticket, true
	}
	return a, nil
}

func (s *session) send() (reply, error) { return s.post(s.request) }

func with(request, changes map[string]any) map[string]any {
	out := maps.Clone(request)
	maps.Copy(out, changes)
	return out
}

// sealed builds the request that answers a question. Info can be of another one.
func (s *session) sealed(ask string, answers map[string]string, info []byte) (map[string]any, error) {
	changes := map[string]any{"ask": ask}
	if s.c.key == nil {
		changes["answers"] = answers
		return with(s.request, changes), nil
	}
	if info == nil {
		info = seal.Info(s.name, s.request["connection_id"].(string), s.request["session"].(string), ask)
	}
	text, err := seal.Answers(s.c.key, info, answers)
	changes["answers_sealed"] = text
	return with(s.request, changes), err
}

// reply answers a question and waits for what comes next.
func (s *session) reply(q *question, answers map[string]string) (reply, error) {
	request, err := s.sealed(q.ID, answers, nil)
	if err != nil {
		return reply{}, err
	}
	s.last = request
	a, err := s.post(request)
	if err != nil {
		return a, err
	}
	if a.Ask != nil && !a.Ask.waiting() {
		s.c.check("Q1", !s.asked[a.Ask.ID], "%s: an id is used for two questions", s.name)
	}
	return s.settle(a)
}

// settle waits while the bridge is working.
func (s *session) settle(a reply) (reply, error) {
	until := time.Now().Add(10 * time.Minute)
	for a.Ask != nil && a.Ask.waiting() {
		if time.Now().After(until) {
			s.c.check("sign-in", false, "%s: still working after 10 minutes", s.name)
			return a, errStop
		}
		id, start := a.Ask.ID, time.Now()
		var err error
		if a, err = s.post(with(s.request, map[string]any{"ask": id})); err != nil {
			return a, err
		}
		if a.Ask != nil && a.Ask.waiting() && time.Since(start) < time.Second {
			time.Sleep(2 * time.Second)
		}
	}
	if a.Ask != nil {
		s.asked[a.Ask.ID] = true
	}
	return a, nil
}

func (s *session) cancel() {
	_, _, _ = s.c.send("POST", "/v1/accounts", s.c.bearer(), map[string]any{
		"service": s.name, "connection_id": s.request["connection_id"], "session": s.request["session"], "cancel": true,
	})
}

func isHTTPS(address string) bool {
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

func short(text string, most int) bool { return utf8.RuneCountInString(text) <= most }
