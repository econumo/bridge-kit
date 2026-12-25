package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/econumo/bridge-kit/core"
	"github.com/econumo/bridge-kit/internal/seal"
	"github.com/econumo/bridge-kit/providers/fakebank"
)

const (
	testSecret = "test-only-secret-0123456789-0123456789"
	testKey    = "test-only-key-0123456789-0123456789-01"
)

type object = map[string]any

// bridge is the fake bank with one thing broken on the wire. request may change
// a request before the bridge sees it, and answer what the bridge returned.
type bridge struct {
	next    http.Handler
	delay   time.Duration
	open    bool // no secret check
	status  int
	request func(r object)
	answer  func(r, a object)
	list    func(a object)
}

func (b *bridge) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		var err error
		if body, err = io.ReadAll(r.Body); err != nil {
			return nil, err
		}
	}
	time.Sleep(b.delay)
	if b.open {
		r.Header.Set("Authorization", "Bearer "+testSecret)
	}
	var sent object
	_ = json.Unmarshal(body, &sent)
	original := maps.Clone(sent)
	if sent != nil && b.request != nil {
		b.request(sent)
		body, _ = json.Marshal(sent)
	}
	in := httptest.NewRequest(r.Method, r.URL.String(), bytes.NewReader(body)).WithContext(r.Context())
	in.Header = r.Header
	w := httptest.NewRecorder()
	b.next.ServeHTTP(w, in)
	var got object
	if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &got) == nil {
		if b.list != nil && got["services"] != nil {
			b.list(got)
		}
		if b.answer != nil && original != nil {
			b.answer(original, got)
		}
		text, _ := json.Marshal(got)
		w.Body = bytes.NewBuffer(text)
		if b.status != 0 && r.Method == "POST" {
			w.Code = b.status
		}
	}
	return w.Result(), nil
}

func exampleAnswers(t *testing.T) map[string]map[string]string {
	t.Helper()
	data, err := os.ReadFile("answers.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var answers map[string]map[string]string
	if err := json.Unmarshal(data, &answers); err != nil {
		t.Fatal(err)
	}
	return answers
}

// lockedLog is written by the bridge and by a mutant.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) Bytes() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Clone(l.buf.Bytes())
}

// check runs the checker with every option, in made-up time.
func check(t *testing.T, change func(b *bridge, log io.Writer), services ...string) *report {
	t.Helper()
	var out *report
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)))
		var log lockedLog
		var chosen []core.Service
		for _, s := range fakebank.New().Services() {
			if len(services) == 0 || slices.Contains(services, s.ID) {
				chosen = append(chosen, s)
			}
		}
		handler, err := core.NewHandler(core.Config{Secret: testSecret, Keys: []string{testKey}, Logger: slog.New(slog.NewTextHandler(&log, nil))}, chosen...)
		if err != nil {
			t.Fatal(err)
		}
		b := &bridge{next: handler}
		if change != nil {
			change(b, &log)
		}
		c := newChecker("http://bridge", testSecret, b, exampleAnswers(t))
		c.wrongAnswers = true
		if err := c.run(""); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour) // every session has ended
		synctest.Wait()
		c.log(log.Bytes())
		out = c.report
	})
	return out
}

func TestFakeBankIsClean(t *testing.T) {
	r := check(t, nil)
	if len(r.failed) != 0 {
		t.Fatal(r.failed)
	}
	for _, rule := range rules {
		if rule.unseen == "" && !r.passed[rule.id] {
			t.Errorf("%s was not checked", rule.id)
		}
	}
}

// eachRow calls change for every transaction of an answer.
func eachRow(a object, change func(row object)) {
	accounts, _ := a["accounts"].([]any)
	for _, x := range accounts {
		rows, _ := x.(object)["transactions"].([]any)
		for _, row := range rows {
			change(row.(object))
		}
	}
}

func firstAccount(a object) object {
	if accounts, _ := a["accounts"].([]any); len(accounts) > 0 {
		return accounts[0].(object)
	}
	return nil
}

// between holds a key of its own, so that it can read answers and pass on what
// the bridge would refuse.
func between(t *testing.T, b *bridge, accept func(r object, open func(ask string) map[string]string) map[string]string) {
	private, err := ecdh.X25519().NewPrivateKey(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	mine, err := hpke.NewDHKEMPrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	var theirs hpke.PublicKey
	b.list = func(a object) {
		if theirs, err = seal.Key(a["answer_key"].(string)); err != nil {
			t.Error(err)
		}
		a["answer_key"] = base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes())
	}
	b.request = func(r object) {
		if r["session"] == nil { // a disconnect
			return
		}
		info := func(ask string) []byte {
			return seal.Info(r["service"].(string), r["connection_id"].(string), r["session"].(string), ask)
		}
		answers := accept(r, func(ask string) map[string]string {
			text, _ := r["answers_sealed"].(string)
			raw, err := base64.RawURLEncoding.DecodeString(text)
			if err != nil {
				return nil
			}
			plain, err := hpke.Open(mine, hpke.HKDFSHA256(), hpke.AES256GCM(), info(ask), raw)
			if err != nil {
				return nil
			}
			var answers map[string]string
			_ = json.Unmarshal(plain, &answers)
			return answers
		})
		if answers == nil {
			return
		}
		delete(r, "answers")
		if r["answers_sealed"], err = seal.Answers(theirs, info(r["ask"].(string)), answers); err != nil {
			t.Error(err)
		}
	}
}

func properly(r object, open func(string) map[string]string) map[string]string {
	ask, _ := r["ask"].(string)
	return open(ask)
}

func TestMutants(t *testing.T) {
	link := func(change func(link object)) func(b *bridge, _ io.Writer) {
		return func(b *bridge, _ io.Writer) {
			b.answer = func(_, a object) {
				if q, ok := a["ask"].(object); ok && q["link"] != nil {
					change(q["link"].(object))
				}
			}
		}
	}
	for _, m := range []struct {
		name, rule, service string
		change              func(b *bridge, log io.Writer)
	}{
		{"no secret check", "G1", "fake-hub", func(b *bridge, _ io.Writer) { b.open = true }},
		{"a secret in the log", "G4", "fake-sms", func(b *bridge, log io.Writer) {
			between(t, b, func(r object, open func(string) map[string]string) map[string]string {
				answers := properly(r, open)
				if answers["password"] != "" {
					fmt.Fprintf(log, "signing in with %q\n", answers["password"])
				}
				return answers
			})
		}},
		{"a password in a question", "G5", "fake-sms", func(b *bridge, _ io.Writer) {
			b.answer = func(r, a object) {
				if q, ok := a["ask"].(object); ok && q["resend"] == true {
					q["text"] = "Signed in with " + fakebank.Password
				}
			}
		}},
		{"a service twice", "S1", "fake-hub", func(b *bridge, _ io.Writer) {
			b.list = func(a object) { a["services"] = append(a["services"].([]any), a["services"].([]any)[0]) }
		}},
		{"banks_url without https", "format", "fake-hub", func(b *bridge, _ io.Writer) {
			b.list = func(a object) { a["services"].([]any)[0].(object)["banks_url"] = "http://hub.example.com" }
		}},
		{"signup_url without https", "format", "fake-hub", func(b *bridge, _ io.Writer) {
			b.list = func(a object) { a["services"].([]any)[0].(object)["signup_url"] = "http://hub.example.com" }
		}},
		{"account ids that differ by case", "A1", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(_, a object) {
				if x := firstAccount(a); x != nil {
					again := maps.Clone(x)
					again["id"] = strings.ToUpper(x["id"].(string))
					a["accounts"] = append(a["accounts"].([]any), again)
				}
			}
		}},
		{"account ids that change", "A1", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(r, a object) {
				if x := firstAccount(a); x != nil {
					x["id"] = r["session"]
				}
			}
		}},
		{"transaction ids that change", "A2", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(r, a object) {
				eachRow(a, func(row object) { row["id"] = fmt.Sprint(row["id"], r["session"]) })
			}
		}},
		{"a row outside the dates", "A3", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(r, a object) {
				if x := firstAccount(a); x != nil && r["end_date"] != nil {
					x["transactions"] = append(x["transactions"].([]any), object{"id": "late", "posted": r["end_date"], "amount": "-1.00"})
				}
			}
		}},
		{"the first day missing", "A3", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(r, a object) {
				if x := firstAccount(a); x != nil && r["start_date"] != nil {
					x["transactions"] = slices.DeleteFunc(x["transactions"].([]any), func(row any) bool {
						posted, booked := row.(object)["posted"].(float64)
						return booked && posted < r["start_date"].(float64)+86400
					})
				}
			}
		}},
		{"a comma in amounts", "A4", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(_, a object) {
				eachRow(a, func(row object) { row["amount"] = strings.Replace(row["amount"].(string), ".", ",", 1) })
			}
		}},
		{"held and booked at once", "A5", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(_, a object) {
				if x := firstAccount(a); x != nil {
					if rows := x["transactions"].([]any); len(rows) > 1 {
						rows[len(rows)-1].(object)["id"] = rows[0].(object)["id"]
					}
				}
			}
		}},
		{"rows with balances_only", "A6", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(r, a object) {
				if x := firstAccount(a); x != nil && r["balances_only"] == true {
					x["transactions"] = []any{object{"id": "x", "posted": 1, "amount": "1.00"}}
				}
			}
		}},
		{"a redirect", "A7", "fake-hub", func(b *bridge, _ io.Writer) { b.status = http.StatusFound }},
		{"an error of its own", "A7", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(_, a object) {
				if a["error"] == "sign_in_again" {
					a["error"] = "expired"
				}
			}
		}},
		{"one id for all questions", "Q1", "fake-captcha", func(b *bridge, _ io.Writer) {
			real := map[any]any{}
			between(t, b, func(r object, open func(string) map[string]string) map[string]string {
				answers := open("q")
				if r["ask"] == "q" {
					r["ask"] = real[r["session"]]
				}
				return answers
			})
			b.answer = func(r, a object) {
				if q, ok := a["ask"].(object); ok {
					real[r["session"]], q["id"] = q["id"], "q"
				}
			}
		}},
		{"a question without the user", "Q3", "fake-sms", func(b *bridge, _ io.Writer) {
			b.request = func(r object) {
				if r["cancel"] == nil {
					r["interactive"] = true
				}
			}
		}},
		{"a link without state", "Q5", "fake-oauth", link(func(link object) { link["url"] = "https://login.fakebank.example/authorize" })},
		{"the same state for everybody", "Q5", "fake-oauth", link(func(link object) {
			link["url"] = "https://login.fakebank.example/authorize?state=" + strings.Repeat("a", 32)
		})},
		{"a state nobody checks", "Q5", "fake-oauth", func(b *bridge, _ io.Writer) {
			state := map[any]string{}
			between(t, b, func(r object, open func(string) map[string]string) map[string]string {
				answers := properly(r, open)
				if answers["callback_url"] != "" {
					answers["callback_url"] = callback + "?code=demo&state=" + state[r["session"]]
				}
				return answers
			})
			b.answer = func(r, a object) {
				if q, ok := a["ask"].(object); ok && q["link"] != nil {
					_, state[r["session"]], _ = strings.Cut(q["link"].(object)["url"].(string), "state=")
				}
			}
		}},
		{"fields and a returning link", "format", "fake-oauth", func(b *bridge, _ io.Writer) {
			b.answer = func(_, a object) {
				if q, ok := a["ask"].(object); ok && q["link"] != nil {
					q["fields"] = []any{object{"id": "login", "type": "text", "label": "Login"}}
				}
			}
		}},
		{"a link without https", "Q6", "fake-oauth", link(func(link object) {
			link["url"] = strings.Replace(link["url"].(string), "https:", "http:", 1)
		})},
		{"sessions of another connection_id", "N1", "fake-hub", func(b *bridge, _ io.Writer) {
			owner := map[any]any{}
			b.request = func(r object) {
				if owner[r["session"]] == nil {
					owner[r["session"]] = r["connection_id"]
				}
				r["connection_id"] = owner[r["session"]]
			}
		}},
		{"a second sign-in for a repeat", "N2", "fake-hub", func(b *bridge, _ io.Writer) {
			seen := map[any]int{}
			b.answer = func(r, a object) {
				if q, ok := a["ask"].(object); ok && r["ask"] == nil {
					if seen[r["session"]]++; seen[r["session"]] > 1 {
						q["id"] = "another"
					}
				}
			}
		}},
		{"answers used twice", "N3", "fake-sms", func(b *bridge, _ io.Writer) {
			used := map[any]bool{}
			b.answer = func(r, a object) {
				q, ok := a["ask"].(object)
				if ok && r["answers_sealed"] != nil {
					if used[r["answers_sealed"]] {
						q["id"] = "another"
					}
					used[r["answers_sealed"]] = true
				}
			}
		}},
		{"a sign-in for an unknown session", "N4", "fake-hub", func(b *bridge, _ io.Writer) {
			b.request = func(r object) {
				if r["ask"] == "unknown" {
					delete(r, "ask")
				}
			}
		}},
		{"a slow answer", "N5", "fake-hub", func(b *bridge, _ io.Writer) { b.delay = 31 * time.Second }},
		{"no answer at all", "N5", "fake-hub", func(b *bridge, _ io.Writer) {
			b.request = func(r object) {
				if r["ask"] == nil {
					time.Sleep(time.Hour)
				}
			}
		}},
		{"a forgotten result", "N6", "fake-hub", func(b *bridge, _ io.Writer) {
			done := map[any]bool{}
			b.answer = func(r, a object) {
				if done[r["session"]] {
					clear(a)
					a["error"] = "try_later"
				}
				done[r["session"]] = a["accounts"] != nil
			}
		}},
		{"cancel does nothing", "N7", "fake-hub", func(b *bridge, _ io.Writer) {
			b.request = func(r object) {
				if r["cancel"] == true {
					r["session"] = "nobody"
				}
			}
		}},
		{"sessions without a limit", "N8", "fake-hub", func(b *bridge, _ io.Writer) {
			next := b.next
			all := map[any]http.Handler{}
			b.next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				var sent object
				_ = json.Unmarshal(body, &sent)
				if sent == nil || r.Header.Get("Authorization") != "Bearer "+testSecret {
					next.ServeHTTP(w, r)
					return
				}
				if all[sent["session"]] == nil { // a bridge of its own
					all[sent["session"]], _ = core.NewHandler(core.Config{Secret: testSecret, Keys: []string{testKey}}, fakebank.New().Services()...)
				}
				all[sent["session"]].ServeHTTP(w, r)
			})
		}},
		{"endless tries", "N9", "fake-hub", func(b *bridge, _ io.Writer) {
			wrong := false
			between(t, b, func(r object, open func(string) map[string]string) map[string]string {
				answers := properly(r, open)
				if wrong = answers["token"] == "checker-wrong"; wrong {
					return nil // it does not open, so core does not count it
				}
				return answers
			})
			b.answer = func(_, a object) {
				if q, ok := a["ask"].(object); ok && wrong {
					q["error"] = "wrong_answer"
				}
			}
		}},
		{"a readable connection", "C1", "fake-sms", func(b *bridge, _ io.Writer) {
			b.request = func(r object) {
				if text, _ := r["connection"].(string); text != "" {
					if raw, err := base64.StdEncoding.DecodeString(text); err == nil {
						_, r["connection"], _ = strings.Cut(string(raw), "\n")
					}
				}
			}
			b.answer = func(_, a object) {
				if text, _ := a["connection"].(string); text != "" {
					a["connection"] = base64.StdEncoding.EncodeToString([]byte(fakebank.Password + "\n" + text))
				}
			}
		}},
		{"a connection for everybody", "C2", "fake-hub", func(b *bridge, _ io.Writer) {
			b.request = func(r object) {
				if text, _ := r["connection"].(string); len(text) > 10 {
					r["connection_id"] = connectionID
				}
			}
		}},
		{"a changed connection starts anew", "C3", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(_, a object) {
				if a["error"] == "sign_in_again" {
					a["error"] = "needs_user"
				}
			}
		}},
		{"a huge connection", "C4", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(_, a object) {
				if text, _ := a["connection"].(string); text != "" {
					a["connection"] = text + strings.Repeat("A", 1<<20)
				}
			}
		}},
		{"readable answers", "E1", "fake-hub", func(b *bridge, _ io.Writer) {
			between(t, b, func(r object, open func(string) map[string]string) map[string]string {
				if readable, ok := r["answers"].(object); ok {
					out := map[string]string{}
					for id, value := range readable {
						out[id] = value.(string)
					}
					return out
				}
				return properly(r, open)
			})
		}},
		{"answers for another question", "E2", "fake-hub", func(b *bridge, _ io.Writer) {
			between(t, b, func(r object, open func(string) map[string]string) map[string]string {
				if answers := open("another"); answers != nil {
					return answers
				}
				return properly(r, open)
			})
		}},
		{"an error for answers that do not open", "E3", "fake-hub", func(b *bridge, _ io.Writer) {
			b.answer = func(r, a object) {
				if q, ok := a["ask"].(object); ok && r["answers_sealed"] == strings.Repeat("A", 400) {
					q["error"] = "wrong_answer"
				}
			}
		}},
		{"a ticket that ends nothing twice", "D1", "fake-sms", func(b *bridge, _ io.Writer) {
			ended := false
			b.answer = func(r, a object) {
				if r["ticket"] != nil && len(a) == 0 {
					if ended {
						a["error"] = "unsupported"
					}
					ended = true
				}
			}
		}},
		{"a ticket for everybody", "D2", "fake-sms", func(b *bridge, _ io.Writer) {
			b.request = func(r object) {
				if r["ticket"] != nil {
					r["connection_id"] = connectionID
				}
			}
		}},
		{"a ticket that is not opened", "D2", "fake-sms", func(b *bridge, _ io.Writer) {
			b.answer = func(r, a object) {
				if r["ticket"] != nil {
					clear(a)
				}
			}
		}},
		{"a ticket that opens as a connection", "D2", "fake-sms", func(b *bridge, _ io.Writer) {
			tickets := map[any]any{}
			b.request = func(r object) {
				if connection := tickets[r["connection"]]; connection != nil {
					r["connection"] = connection
				}
			}
			b.answer = func(_, a object) {
				if a["disconnect_ticket"] != nil && a["connection"] != nil {
					tickets[a["disconnect_ticket"]] = a["connection"]
				}
			}
		}},
		{"a huge ticket", "D3", "fake-sms", func(b *bridge, _ io.Writer) {
			b.answer = func(_, a object) {
				if text, _ := a["disconnect_ticket"].(string); text != "" {
					a["disconnect_ticket"] = text + strings.Repeat("A", 16<<10)
				}
			}
		}},
	} {
		t.Run(m.rule+" "+m.name, func(t *testing.T) {
			r := check(t, m.change, m.service)
			if len(r.failed[m.rule]) == 0 {
				t.Errorf("not noticed; failed: %v", r.failed)
			}
			t.Log(slices.Sorted(maps.Keys(r.failed)))
		})
	}
}

func TestOutputShowsNothingPrivate(t *testing.T) {
	r := check(t, func(b *bridge, _ io.Writer) {
		b.answer = func(_, a object) {
			if x := firstAccount(a); x != nil {
				x["balance"] = "private,1"
				x["id"] = " private "
			}
			if q, ok := a["ask"].(object); ok && q["resend"] == true {
				q["text"] = fakebank.Password
			}
		}
	}, "fake-sms")
	var out bytes.Buffer
	if r.print(&out) {
		t.Error("nothing failed")
	}
	for _, private := range []string{fakebank.Password, fakebank.SMSCode, testSecret, "private"} {
		if strings.Contains(out.String(), private) {
			t.Errorf("the output shows %q", private)
		}
	}
}

func TestLogFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(file, []byte("Authorization: Bearer "+testSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	handler, err := core.NewHandler(core.Config{Secret: testSecret, Keys: []string{testKey}}, fakebank.New().Services()[4])
	if err != nil {
		t.Fatal(err)
	}
	c := newChecker("http://bridge/", testSecret, &bridge{next: handler}, nil)
	if err := c.run(file); err != nil {
		t.Fatal(err)
	}
	if len(c.failed["G4"]) == 0 || len(c.failed) != 1 {
		t.Error(c.failed)
	}
}

// A device id saved before the sign-in, and a question with fields and a link.
func TestCorrectButUnusualSignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := core.Service{ID: "unusual", Name: "Unusual", Run: func(ctx context.Context, c *core.Call) (core.Result, error) {
			if string(c.State) != "signed in" {
				c.Save([]byte("device"))
				got, err := c.Ask(ctx, core.Question{
					Text: "Sign in", Fields: []core.Field{{ID: "login", Type: core.Text, Label: "Login"}},
					Link: &core.Link{URL: "https://bank.example/register"},
				})
				if err != nil {
					return core.Result{}, err
				}
				if got["login"] != "demo" {
					return core.Result{}, core.ErrUnsupported
				}
				c.Save([]byte("signed in"))
			}
			return core.Result{Accounts: []core.Account{{ID: "a", Name: "A", Currency: "EUR", Balance: "1", Transactions: []core.Transaction{
				{ID: "two  spaces", Amount: "1", Time: time.Now().AddDate(0, 0, -3).Truncate(24 * time.Hour)},
			}}}}, nil
		}}
		handler, err := core.NewHandler(core.Config{Secret: testSecret, Keys: []string{testKey}}, service)
		if err != nil {
			t.Fatal(err)
		}
		c := newChecker("http://bridge", testSecret, &bridge{next: handler}, map[string]map[string]string{"unusual": {"login": "demo"}})
		c.wrongAnswers = true
		if err := c.run(""); err != nil || len(c.failed) != 0 || !c.passed["A3"] {
			t.Error(err, c.failed)
		}
		time.Sleep(time.Hour)
	})
}

func TestPartialErrorIsNoFailure(t *testing.T) {
	r := check(t, func(b *bridge, _ io.Writer) {
		syncs := 0
		b.answer = func(r, a object) {
			if accounts, _ := a["accounts"].([]any); accounts != nil && r["balances_only"] != true {
				if syncs++; syncs == 1 {
					a["accounts"], a["errors"] = accounts[1:], []any{"Card 1234 could not be read."}
				}
			}
		}
	}, "fake-hub")
	delete(r.failed, "N6") // the repeat of an answer is not cut here
	if len(r.failed) != 0 {
		t.Error(r.failed)
	}
}
