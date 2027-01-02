package core

import (
	"bytes"
	"context"
	"crypto/hpke"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const (
	testSecret = "test-only-secret-0123456789-0123456789"
	testKey    = "test-only-key-0123456789-0123456789-01"
	otherKey   = "test-only-key-9876543210-9876543210-98"
)

type harness struct {
	t       *testing.T
	handler http.Handler
	keys    answerKeys
	log     *bytes.Buffer
	logMu   sync.Mutex
}

type lockedWriter struct{ h *harness }

func (l lockedWriter) Write(p []byte) (int, error) {
	l.h.logMu.Lock()
	defer l.h.logMu.Unlock()
	return l.h.log.Write(p)
}

func start(t *testing.T, services ...Service) *harness {
	return startWith(t, []string{testKey}, services...)
}

func startWith(t *testing.T, keys []string, services ...Service) *harness {
	t.Helper()
	h := &harness{t: t, log: &bytes.Buffer{}}
	var err error
	logger := slog.New(slog.NewTextHandler(lockedWriter{h}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if h.handler, err = NewHandler(Config{Secret: testSecret, Keys: keys, Logger: logger}, services...); err != nil {
		t.Fatal(err)
	}
	if h.keys, err = newAnswerKeys(keys); err != nil {
		t.Fatal(err)
	}
	return h
}

func run(f func(ctx context.Context, c *Call) (Result, error)) Service {
	return Service{ID: "bank", Name: "Bank", Run: f}
}

func req() *wireRequest {
	return &wireRequest{Service: "bank", ConnectionID: "user-1.0", Session: "session-1", Interactive: true, StartDate: 1000, EndDate: 2000, Timezone: "Europe/Kyiv"}
}

func (h *harness) raw(method, path string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testSecret)
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

func (h *harness) post(r *wireRequest) answer {
	h.t.Helper()
	body, _ := json.Marshal(r)
	w := h.raw("POST", "/v1/accounts", body)
	if w.Code != 200 {
		h.t.Fatalf("status %d", w.Code)
	}
	var a answer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		h.t.Fatal(err)
	}
	return a
}

func (h *harness) sealed(r *wireRequest, ask string, answers map[string]string) *wireRequest {
	h.t.Helper()
	out := *r
	out.Ask = ask
	text, _ := json.Marshal(answers)
	text = append(text, bytes.Repeat([]byte(" "), (256-len(text)%256)%256)...)
	raw, err := hpke.Seal(h.keys[0].PublicKey(), hpke.HKDFSHA256(), hpke.AES256GCM(), answersInfo(out.Service, out.ConnectionID, out.Session, ask), text)
	if err != nil {
		h.t.Fatal(err)
	}
	out.AnswersSealed = base64.RawURLEncoding.EncodeToString(raw)
	return &out
}

func (h *harness) reply(r *wireRequest, ask string, answers map[string]string) answer {
	h.t.Helper()
	return h.post(h.sealed(r, ask, answers))
}

func question(t *testing.T, a answer) *wireQuestion {
	t.Helper()
	if a.Ask == nil {
		t.Fatalf("no question: %+v", a)
	}
	return a.Ask
}

func wantError(t *testing.T, a answer, code string) {
	t.Helper()
	if a.Error != code {
		t.Fatalf("got %+v, want error %s", a, code)
	}
}

var codeField = []Field{{ID: "code", Type: Code, Label: "Code"}}

func account(rows ...Transaction) Result {
	return Result{Accounts: []Account{{ID: "a", Name: "A", Currency: "EUR", Balance: "1.00", Transactions: rows}}}
}

// smsBank counts what a real bank would do for each run.
type smsBank struct{ runs, answers int }

func (b *smsBank) service() Service {
	return run(func(ctx context.Context, c *Call) (Result, error) {
		b.runs++
		q := Question{Text: "Code", Fields: codeField, Resend: true}
		for {
			got, err := c.Ask(ctx, q)
			if err != nil {
				return Result{}, err
			}
			b.answers++
			if got["code"] == "004217" {
				c.Save([]byte("token"))
				return account(), nil
			}
			q.Error = WrongAnswer
			if got["resend"] != "" {
				q.Error = ""
			}
		}
	})
}

func TestAskPausesAndGoesOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &smsBank{}
		h := start(t, b.service())
		q := question(t, h.post(req()))
		time.Sleep(9 * time.Minute)
		done := h.reply(req(), q.ID, map[string]string{"code": "004217", "other": "x"})
		if len(done.Accounts) != 1 || done.Connection == "" || b.runs != 1 {
			t.Fatalf("%+v, runs %d", done, b.runs)
		}
		time.Sleep(time.Hour)
	})
}

func TestFirstRequestTwiceIsOneSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &smsBank{}
		h := start(t, b.service())
		var wg sync.WaitGroup
		ids := make([]string, 5)
		for i := range ids {
			wg.Go(func() { ids[i] = h.post(req()).Ask.ID })
		}
		wg.Wait()
		again := h.post(req()).Ask.ID
		for _, id := range ids {
			if id != again {
				t.Fatal("different questions")
			}
		}
		if b.runs != 1 {
			t.Fatalf("runs %d", b.runs)
		}
		time.Sleep(time.Hour)
	})
}

func TestAnswerReachesRunOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &smsBank{}
		h := start(t, b.service())
		q := question(t, h.post(req()))
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() { h.reply(req(), q.ID, map[string]string{"code": "wrong"}) })
		}
		wg.Wait()
		h.reply(req(), q.ID, map[string]string{"code": "wrong"})
		if b.answers != 1 {
			t.Fatalf("answers %d", b.answers)
		}
		time.Sleep(time.Hour)
	})
}

func TestWrongCodeGetsANewID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, (&smsBank{}).service())
		first := question(t, h.post(req()))
		second := question(t, h.reply(req(), first.ID, map[string]string{"code": "4217"}))
		if second.ID == first.ID || second.Error != WrongAnswer {
			t.Fatalf("%+v", second)
		}
		if again := question(t, h.post(&wireRequest{Service: "bank", ConnectionID: "user-1.0", Session: "session-1", Ask: second.ID})); again.ID != second.ID {
			t.Fatal("asking again must repeat the question")
		}
		time.Sleep(time.Hour)
	})
}

func TestTriesAreLimited(t *testing.T) {
	for name, c := range map[string]struct {
		answers map[string]string
		allowed int
	}{
		"wrong":  {map[string]string{"code": "no"}, maxWrong - 1},
		"resend": {map[string]string{"resend": "1"}, maxResends},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := start(t, (&smsBank{}).service())
				a := h.post(req())
				for range c.allowed {
					a = h.reply(req(), question(t, a).ID, c.answers)
				}
				wantError(t, h.reply(req(), question(t, a).ID, c.answers), "try_later")
				time.Sleep(time.Hour)
			})
		})
	}
}

func TestAskingAgainRepeatsTheResultForFiveMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runs := 0
		h := start(t, run(func(context.Context, *Call) (Result, error) { runs++; return account(), nil }))
		first := h.post(req())
		time.Sleep(resultTime - time.Second)
		again := h.post(req())
		if again.Connection != first.Connection || again.FetchedAt != first.FetchedAt || runs != 1 {
			t.Fatalf("%+v %+v runs %d", first, again, runs)
		}
		time.Sleep(2 * time.Second)
		if h.post(req()); runs != 2 {
			t.Fatal("a repeat must not keep a result longer")
		}
		time.Sleep(time.Hour)
	})
}

func TestSlowRunAnswersWithinThirtySeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, run(func(context.Context, *Call) (Result, error) { time.Sleep(70 * time.Second); return account(), nil }))
		r := req()
		r.Interactive = false
		began := time.Now()
		a := h.post(r)
		polls := 0
		for ; a.Ask != nil; polls++ {
			if took := time.Since(began); took > 30*time.Second {
				t.Fatalf("took %s", took)
			}
			if a.Ask.Fields != nil || a.Ask.OK || a.Ask.Link != nil {
				t.Fatalf("%+v", a.Ask)
			}
			r.Ask = a.Ask.ID
			began = time.Now()
			a = h.post(r)
		}
		if len(a.Accounts) != 1 || polls != 2 {
			t.Fatalf("%+v after %d", a, polls)
		}
		time.Sleep(time.Hour)
	})
}

func TestWaitingIsShownAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
			c.Waiting("Approve in the app")
			time.Sleep(40 * time.Second)
			return account(), nil
		}))
		began := time.Now()
		a := h.post(req())
		if question(t, a).Text != "Approve in the app" || time.Since(began) > 0 {
			t.Fatalf("%+v", a)
		}
		r := req()
		r.Ask = a.Ask.ID
		if b := h.post(r); question(t, b).ID != a.Ask.ID || time.Since(began) != answerWithin {
			t.Fatalf("%+v after %s", b, time.Since(began))
		}
		time.Sleep(time.Hour)
	})
}

func TestWaitingAtShowsThePage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
			c.WaitingAt("Sign in on the page", "https://bank.example/sign-in")
			time.Sleep(10 * time.Second)
			c.Waiting("Reading your accounts")
			time.Sleep(10 * time.Second)
			return account(), nil
		}))
		a := h.post(req())
		if q := question(t, a); q.Text != "Sign in on the page" || q.Link == nil || q.Link.URL != "https://bank.example/sign-in" || q.Link.Returns || q.OK {
			t.Fatalf("%+v", q)
		}
		r := req()
		r.Ask = a.Ask.ID
		if q := question(t, h.post(r)); q.Text != "Reading your accounts" || q.Link != nil {
			t.Fatalf("%+v", q)
		}
		time.Sleep(time.Hour)
	})
}

func TestWaitingAtWantsHTTPS(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
			c.WaitingAt("Sign in on the page", "http://bank.example/sign-in")
			return account(), nil
		}))
		if a := h.post(req()); a.Error != "try_later" {
			t.Fatalf("%+v", a)
		}
		time.Sleep(time.Hour)
	})
}

func TestSessionOfAnotherConnectionIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &smsBank{}
		h := start(t, b.service())
		q := question(t, h.post(req()))
		for _, change := range []func(*wireRequest){
			func(r *wireRequest) { r.ConnectionID = "user-2.0" },
			func(r *wireRequest) { r.Session = "session-2" },
		} {
			r := req()
			change(r)
			wantError(t, h.reply(r, q.ID, map[string]string{"code": "004217"}), "try_later")
			r.Cancel = true
			h.raw("POST", "/v1/accounts", must(json.Marshal(r)))
		}
		if b.runs != 1 || b.answers != 0 {
			t.Fatalf("%+v", b)
		}
		question(t, h.post(req()))
		time.Sleep(time.Hour)
	})
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestSessionEnds(t *testing.T) {
	for name, end := range map[string]func(h *harness){
		"cancel": func(h *harness) {
			r := req()
			r.Cancel = true
			for range 2 {
				if body := h.raw("POST", "/v1/accounts", must(json.Marshal(r))).Body.String(); body != "{}" {
					h.t.Fatal(body)
				}
			}
		},
		"idle": func(*harness) { time.Sleep(idleTime + time.Second) },
		"long": func(h *harness) {
			for range 5 {
				time.Sleep(idleTime - time.Minute)
				h.post(req())
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				before := runtime.NumGoroutine()
				var cause error
				runs := 0
				h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
					if runs++; runs > 1 {
						return account(), nil
					}
					_, err := c.Ask(ctx, Question{Text: "?", Fields: codeField})
					cause = err
					return Result{}, err
				}))
				q := question(t, h.post(req()))
				end(h)
				synctest.Wait()
				if cause == nil || runtime.NumGoroutine() > before {
					t.Fatalf("Run goes on: %v", cause)
				}
				if name != "long" {
					wantError(t, h.reply(req(), q.ID, map[string]string{"code": "1"}), "try_later")
				}
				time.Sleep(time.Hour)
			})
		})
	}
}

func TestCancelAnswersAWaitingRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, run(func(ctx context.Context, c *Call) (Result, error) { <-ctx.Done(); return Result{}, ctx.Err() }))
		got := make(chan answer)
		go func() { got <- h.post(req()) }()
		synctest.Wait()
		r := req()
		r.Cancel = true
		h.raw("POST", "/v1/accounts", must(json.Marshal(r)))
		wantError(t, <-got, "try_later")
	})
}

func TestReplacedConnectionIsAnsweredAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
			c.Save([]byte("new"))
			time.Sleep(20 * time.Second)
			return account(), nil
		}))
		r := req()
		r.Connection = sealConnection(testKey, []byte("old"), "bank", "user-1.0")
		began := time.Now()
		a := h.post(r)
		state, ok := openConnection([]string{testKey}, a.Connection, "bank", "user-1.0")
		if question(t, a); time.Since(began) > time.Second || !ok || string(state) != "new" {
			t.Fatalf("%q after %s", state, time.Since(began))
		}
		r.Connection, r.Ask = a.Connection, a.Ask.ID
		if done := h.post(r); done.Accounts == nil || time.Since(began) != 20*time.Second {
			t.Fatalf("%+v after %s", done, time.Since(began))
		}
		time.Sleep(time.Hour)
	})
}

func TestSaveIsInTheNextAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
			c.Save([]byte("device"))
			if _, err := c.Ask(ctx, Question{Text: "?", Fields: codeField}); err != nil {
				return Result{}, err
			}
			return Result{}, TryLater{RetryAfter: 90 * time.Second}
		}))
		a := h.post(req())
		if a.Connection == "" {
			t.Fatal("no connection with the question")
		}
		r := req()
		r.Connection = a.Connection
		for a.Ask.Fields == nil {
			r.Ask = a.Ask.ID
			a = h.post(r)
		}
		b := h.reply(r, a.Ask.ID, map[string]string{"code": "1"})
		if b.Connection == "" || b.Error != "try_later" || b.RetryAfter != 90 {
			t.Fatalf("%+v", b)
		}
		time.Sleep(time.Hour)
	})
}

func TestStateComesBack(t *testing.T) {
	var states []string
	h := startWith(t, []string{otherKey, testKey}, run(func(ctx context.Context, c *Call) (Result, error) {
		states = append(states, fmt.Sprintf("%v %q", c.State == nil, c.State))
		return account(), nil
	}))
	r := req()
	a := h.post(r)
	r.Session, r.Connection = "s2", a.Connection
	h.post(r)
	r.Session, r.Connection = "s3", sealConnection(testKey, []byte("x"), "bank", "user-1.0")
	moved := h.post(r).Connection
	if _, ok := openConnection([]string{otherKey}, moved, "bank", "user-1.0"); !ok {
		t.Error("not moved to the first key")
	}
	if got := strings.Join(states, ", "); got != `true "", false "", false "x"` {
		t.Error(got)
	}
}

func TestConnectionIsBound(t *testing.T) {
	runs := 0
	h := start(t, run(func(context.Context, *Call) (Result, error) { runs++; return account(), nil }))
	good := sealConnection(testKey, []byte("x"), "bank", "user-1.0")
	for _, bad := range []string{
		sealConnection(testKey, []byte("x"), "bank", "user-2.0"), sealConnection(testKey, []byte("x"), "bank2", "user-1.0"),
		sealConnection(otherKey, []byte("x"), "bank", "user-1.0"), good[:len(good)-4], good + "AAAA", "v1.", "x", strings.Replace(good, "v1.", "v2.", 1),
	} {
		r := req()
		r.Connection = bad
		wantError(t, h.post(r), "sign_in_again")
	}
	if runs != 0 {
		t.Fatal("Run was called")
	}
}

func TestLinkState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const state = "0123456789012345678901"
		h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
			got, err := c.Ask(ctx, Question{Text: "?", Link: &Link{URL: "https://bank.example/?state=" + state, Returns: true}})
			if err != nil || !strings.Contains(got["callback_url"], "code=good") {
				t.Errorf("%v %v", got, err)
			}
			return account(), err
		}))
		q := question(t, h.post(req()))
		for _, back := range []string{"", "https://e.example/cb?code=bad", "https://e.example/cb?code=bad&state=other", "::"} {
			if a := h.reply(req(), q.ID, map[string]string{"callback_url": back}); question(t, a).ID != q.ID {
				t.Fatalf("%q was taken", back)
			}
		}
		if a := h.reply(req(), q.ID, map[string]string{"callback_url": "https://e.example/cb?code=good&state=" + state}); a.Accounts == nil {
			t.Fatalf("%+v", a)
		}
		time.Sleep(time.Hour)
	})
}

func TestInvalidQuestions(t *testing.T) {
	many := make([]Field, maxFields+1)
	for i := range many {
		many[i] = Field{ID: fmt.Sprint("f", i), Label: "x"}
	}
	for name, q := range map[string]Question{
		"no text": {Fields: codeField}, "nothing to answer": {Text: "x"}, "resend alone": {Text: "x", OK: true, Resend: true},
		"error": {Text: "x", OK: true, Error: "The password hunter2 is wrong"}, "too many": {Text: "x", Fields: many},
		"taken id": {Text: "x", Fields: []Field{{ID: "resend"}}}, "same id": {Text: "x", Fields: append(codeField[:1:1], codeField...)},
		"http link": {Text: "x", Link: &Link{URL: "http://bank.example"}}, "no state": {Text: "x", Link: &Link{URL: "https://bank.example", Returns: true}},
		"a link nobody comes back from": {Text: "x", Link: &Link{URL: "https://bank.example"}},
		"fields and ok":                 {Text: "x", Fields: codeField, OK: true},
		"fields and coming back":        {Text: "x", Fields: codeField, Link: &Link{URL: "https://bank.example/?state=" + strings.Repeat("a", 32), Returns: true}},
		"short state":                   {Text: "x", Link: &Link{URL: "https://bank.example?state=1", Returns: true}},
		"image":                         {Text: "x", OK: true, Image: "https://bank.example/captcha.png"}, "svg": {Text: "x", OK: true, Image: "data:image/png;base64,PHN2Zz4="},
		"long": {Text: strings.Repeat("x", maxText+1), OK: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := start(t, run(func(ctx context.Context, c *Call) (Result, error) { _, err := c.Ask(ctx, q); return Result{}, err }))
			wantError(t, h.post(req()), "try_later")
			if log := h.log.String(); !strings.Contains(log, "invalid question") || strings.Contains(log, "hunter2") {
				t.Error(log)
			}
		})
	}
}

func TestNotInteractiveAsksNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, (&smsBank{}).service())
		r := req()
		r.Interactive = false
		wantError(t, h.post(r), "needs_user")
		time.Sleep(time.Hour)
	})
}

func TestErrors(t *testing.T) {
	const private = "password hunter2"
	for want, err := range map[string]error{
		"sign_in_again": fmt.Errorf("%s: %w", private, ErrSignInAgain), "unsupported": ErrUnsupported,
		"needs_user": ErrNeedsUser, "try_later": fmt.Errorf("x: %w", errors.New(private)),
	} {
		h := start(t, run(func(context.Context, *Call) (Result, error) { return Result{}, err }))
		wantError(t, h.post(req()), want)
		if strings.Contains(h.log.String(), "hunter2") {
			t.Error("the log holds the error text")
		}
	}
}

func TestPanicIsTryLater(t *testing.T) {
	h := start(t, run(func(context.Context, *Call) (Result, error) { panic("password hunter2") }))
	wantError(t, h.post(req()), "try_later")
	if log := h.log.String(); !strings.Contains(log, "panic(string)") || strings.Contains(log, "hunter2") {
		t.Error(log)
	}
}

func TestResultIsCleaned(t *testing.T) {
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	rows := []Transaction{
		{ID: "before", Amount: "1", Time: at(999)}, {ID: "first", Amount: "-1.50", Time: at(1000)}, {ID: "last", Amount: "1", Time: at(1999)},
		{ID: "end", Amount: "1", Time: at(2000)}, {ID: "first", Amount: "2", Time: at(1500)}, {ID: "", Amount: "1", Time: at(1500)},
		{ID: "amount", Amount: "1,50", Time: at(1500)}, {ID: "notime", Amount: "1"}, {ID: "hold", Amount: "-3", Pending: true, Time: at(5)},
		{ID: "hold2", Amount: "-3", Pending: true}, {ID: "last", Amount: "1", Pending: true},
	}
	h := start(t, run(func(context.Context, *Call) (Result, error) { return account(rows...), nil }))
	a := h.post(req())
	var ids []string
	for _, r := range a.Accounts[0].Transactions {
		ids = append(ids, fmt.Sprint(r.ID, r.Pending))
	}
	if got := strings.Join(ids, " "); got != "firstfalse lastfalse holdtrue hold2true" {
		t.Error(got)
	}
	if len(a.Errors) != 1 || !strings.Contains(a.Errors[0], ": 4.") {
		t.Error(a.Errors)
	}
	r := req()
	r.Session, r.BalancesOnly = "s2", true
	if a := h.post(r); len(a.Accounts[0].Transactions) != 0 || a.Errors != nil {
		t.Errorf("%+v", a)
	}
}

func TestInvalidAccounts(t *testing.T) {
	good := Account{ID: "a", Name: "A", Currency: "EUR", Balance: "1"}
	for name, change := range map[string]func(*Account){
		"id": func(a *Account) { a.ID = "" }, "space": func(a *Account) { a.ID = " a" }, "double space": func(a *Account) { a.ID = "a  b" },
		"same id": func(a *Account) { a.ID = "B" }, "balance": func(a *Account) { a.Balance = "" }, "name": func(a *Account) { a.Name = "" },
	} {
		bad := good
		change(&bad)
		h := start(t, run(func(context.Context, *Call) (Result, error) {
			return Result{Accounts: []Account{{ID: "b", Name: "B", Currency: "EUR", Balance: "1"}, bad}}, nil
		}))
		if a := h.post(req()); a.Error != "try_later" {
			t.Errorf("%s: %+v", name, a)
		}
	}
}

func TestLimits(t *testing.T) {
	h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
		if c.Request.Language == "state" {
			c.Save(make([]byte, maxConnection))
		}
		if c.Request.Language == "answer" {
			return account(Transaction{ID: "x", Amount: "1", Time: time.Unix(1500, 0), Payee: strings.Repeat("x", maxAnswer)}), nil
		}
		return Result{Accounts: account().Accounts, Errors: slicesOf(strings.Repeat("я", 400), 60)}, nil
	}))
	for i, limit := range []string{"state", "answer"} {
		r := req()
		r.Session, r.Language = fmt.Sprint("l", i), limit
		wantError(t, h.post(r), "try_later")
	}
	if a := h.post(req()); len(a.Errors) != maxErrors || len([]rune(a.Errors[0])) != maxErrorText || a.Errors[maxErrors-1] != "And 11 more problems." {
		t.Errorf("%d errors, last %q", len(a.Errors), a.Errors[len(a.Errors)-1])
	}
	for name, body := range map[string]string{
		"too long": `{"connection":"` + strings.Repeat("x", maxRequest) + `"}`, "not json": "{", "no ids": "{}",
		"line feed": `{"service":"bank","connection_id":"a\nb","session":"s"}`,
	} {
		if w := h.raw("POST", "/v1/accounts", []byte(body)); w.Code != 400 {
			t.Errorf("%s: status %d", name, w.Code)
		}
	}
}

func slicesOf(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}

func TestSessionsAreLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &smsBank{}
		h := start(t, b.service())
		post := func(user, session string) answer {
			r := req()
			r.ConnectionID, r.Session = user, session
			time.Sleep(time.Millisecond)
			return h.post(r)
		}
		first := question(t, post("u.0", "s0"))
		for i := 1; i <= maxPerUser; i++ {
			question(t, post("u.0", fmt.Sprint("s", i)))
		}
		r := req()
		r.ConnectionID, r.Session = "u.0", "s0"
		wantError(t, h.reply(r, first.ID, map[string]string{"code": "1"}), "try_later")
		for i := maxPerUser; i < maxSessions; i++ {
			question(t, post(fmt.Sprint("v", i), "s"))
		}
		wantError(t, post("w.0", "s"), "try_later")
		question(t, post("u.0", "s9")) // one's own oldest makes room
		time.Sleep(time.Hour)
	})
}

func TestReadableAnswersAreRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &smsBank{}
		h := start(t, b.service())
		q := question(t, h.post(req()))
		both := h.sealed(req(), q.ID, map[string]string{"code": "004217"})
		both.Answers = map[string]string{"code": "004217"}
		next := question(t, h.post(both))
		r := req()
		r.Ask, r.Answers = next.ID, map[string]string{"code": "004217"}
		last := question(t, h.post(r))
		if next.ID == q.ID || last.ID == next.ID || last.Error != "" || b.answers != 0 {
			t.Fatalf("%+v %+v", last, b)
		}
		time.Sleep(time.Hour)
	})
}

func TestSealedAnswerFitsOnlyItsQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &smsBank{}
		h := start(t, b.service())
		q := question(t, h.post(req()))
		for name, change := range map[string]func(*wireRequest){
			"service": func(r *wireRequest) { r.Service = "bank2" }, "connection": func(r *wireRequest) { r.ConnectionID = "user-2.0" },
			"session": func(r *wireRequest) { r.Session = "s2" },
		} {
			r := req()
			change(r)
			stolen := h.sealed(r, q.ID, map[string]string{"code": "004217"}).AnswersSealed
			mine := req()
			mine.Ask, mine.AnswersSealed = q.ID, stolen
			if q = question(t, h.post(mine)); b.answers != 0 {
				t.Fatalf("%s: taken", name)
			}
		}
		mine := req()
		mine.Ask, mine.AnswersSealed = q.ID, h.sealed(req(), "other-question", map[string]string{"code": "004217"}).AnswersSealed
		if question(t, h.post(mine)); b.answers != 0 {
			t.Fatal("ask: taken")
		}
		time.Sleep(time.Hour)
	})
}

func TestAnswerVectorsAndKeyRotation(t *testing.T) {
	var v struct {
		BridgeKey string `json:"bridge_key"`
		AnswerKey string `json:"answer_key"`
		Cases     []struct {
			wireRequest
			Answers     string `json:"answers"`
			SealedByGo  string `json:"sealed_by_go"`
			SealedByWeb string `json:"sealed_by_web"`
		}
	}
	if err := json.Unmarshal(must(os.ReadFile("testdata/answer-vectors.json")), &v); err != nil || len(v.Cases) == 0 {
		t.Fatal(err)
	}
	only, rotated := must(newAnswerKeys([]string{v.BridgeKey})), must(newAnswerKeys([]string{otherKey, v.BridgeKey}))
	if only.public() != v.AnswerKey || rotated.public() == v.AnswerKey {
		t.Fatal("answer key")
	}
	for _, c := range v.Cases {
		for _, sealed := range []string{c.SealedByGo, c.SealedByWeb} {
			r := c.wireRequest
			r.AnswersSealed = sealed
			got, ok := rotated.open(&r)
			var want map[string]string
			if json.Unmarshal([]byte(c.Answers), &want) != nil || !ok || fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("%+v", got)
			}
		}
	}
}

func TestBankSearch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mode := ""
		s := run(func(context.Context, *Call) (Result, error) { return account(), nil })
		s.SearchBanks = func(ctx context.Context, q string) ([]Bank, error) {
			switch mode {
			case "error":
				return []Bank{{Name: "x"}}, errors.New("private-query")
			case "panic":
				panic("private-query")
			case "slow":
				time.Sleep(time.Minute)
			}
			out := make([]Bank, 60)
			for i := range out {
				out[i] = Bank{Name: "Bank", Logo: "https://other.example/logo.png"}
			}
			return out, nil
		}
		h := start(t, s)
		count := func(query string) int {
			w := h.raw("GET", "/v1/banks?service=bank&query="+query, nil)
			var got struct{ Banks []Bank }
			if json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Banks == nil || strings.Contains(w.Body.String(), "other.example") {
				t.Fatal(w.Body.String())
			}
			return len(got.Banks)
		}
		for query, want := range map[string]int{"private-query": maxBanks, "ab": 0, strings.Repeat("a", 101): 0, "%D1%89%D1%89%D1%89": maxBanks} {
			if got := count(query); got != want {
				t.Errorf("%s: %d", query, got)
			}
		}
		for _, mode = range []string{"error", "panic", "slow"} {
			began := time.Now()
			if n := count("private-query"); n != 0 || time.Since(began) > 5*time.Second {
				t.Errorf("%s: %d after %s", mode, n, time.Since(began))
			}
		}
		if strings.Contains(h.log.String(), "private-query") {
			t.Error("the log holds the query")
		}
		time.Sleep(time.Hour)
	})
}

func TestLogsHoldNoSecrets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
			got, err := c.Ask(ctx, Question{Text: "private-text", Fields: []Field{{ID: "p", Type: Password, Label: "private-label"}}})
			c.Save([]byte("private-token"))
			return account(Transaction{ID: "private-row", Amount: "1", Time: time.Unix(1500, 0)}), errors.Join(err, map[bool]error{true: errors.New(got["p"])}[c.Request.Language == "fail"])
		}))
		for _, language := range []string{"", "fail"} {
			r := req()
			r.Session, r.Language = "private-session"+language, language
			a := h.reply(r, question(t, h.post(r)).ID, map[string]string{"p": "private-password"})
			if a.Connection != "" && strings.Contains(h.log.String(), a.Connection) {
				t.Error("the log holds the connection")
			}
		}
		if log := h.log.String(); strings.Contains(log, "private") || strings.Contains(log, testSecret) || strings.Contains(log, "user-1") || !strings.Contains(log, "outcome=accounts") {
			t.Error(log)
		}
		time.Sleep(time.Hour)
	})
}

func TestSecret(t *testing.T) {
	h := start(t, (&smsBank{}).service())
	for _, given := range []string{"", "Bearer ", "Bearer x", testSecret, "Bearer " + testSecret + "x"} {
		for _, path := range []string{"/v1/services", "/v1/accounts", "/other"} {
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("Authorization", given)
			w := httptest.NewRecorder()
			if h.handler.ServeHTTP(w, r); w.Code != 401 || w.Body.Len() != 0 {
				t.Errorf("%q %s: %d", given, path, w.Code)
			}
		}
	}
}

func TestNewHandlerRefuses(t *testing.T) {
	ok := run(func(context.Context, *Call) (Result, error) { return Result{}, nil })
	with := func(f func(*Service)) []Service { s := ok; f(&s); return []Service{s} }
	good := Config{Secret: testSecret, Keys: []string{testKey}}
	for name, c := range map[string]struct {
		cfg      Config
		services []Service
	}{
		"short secret": {Config{Secret: "x", Keys: good.Keys}, nil}, "no key": {Config{Secret: testSecret}, nil},
		"empty second key": {Config{Secret: testSecret, Keys: []string{testKey, ""}}, nil}, "same": {Config{Secret: testKey, Keys: good.Keys}, nil},
		"twice": {good, []Service{ok, ok}}, "id": {good, with(func(s *Service) { s.ID = "Bank" })},
		"http": {good, with(func(s *Service) { s.BanksURL = "http://bank.example" })}, "no run": {good, with(func(s *Service) { s.Run = nil })},
		"logo": {good, with(func(s *Service) { s.Logo = "https://bank.example/logo.png" })},
	} {
		if _, err := NewHandler(c.cfg, c.services...); err == nil {
			t.Error(name)
		}
	}
	if _, err := NewHandler(good, ok); err != nil {
		t.Error(err)
	}
}

func TestMinor(t *testing.T) {
	for want, got := range map[string]string{
		"-4.50": Minor(-450, 2), "0.05": Minor(5, 2), "-0.05": Minor(-5, 2), "0.00": Minor(0, 2), "12": Minor(12, 0), "1.234": Minor(1234, 3), "-92233720368547758.08": Minor(-1<<63, 2),
	} {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestGivenUpQuestionIsGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
			short, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			if _, err := c.Ask(short, Question{Text: "Code", Fields: codeField}); !errors.Is(err, context.DeadlineExceeded) {
				t.Error(err)
			}
			_, err := c.Ask(ctx, Question{Text: "Too late", OK: true})
			return account(), err
		}))
		first := question(t, h.post(req()))
		time.Sleep(2 * time.Minute)
		if now := question(t, h.post(req())); now.ID == first.ID || now.Text != "Too late" {
			t.Errorf("%+v", now)
		}
		time.Sleep(time.Hour)
	})
}

func TestJoinNeverCreatesForAnAsk(t *testing.T) {
	m := &sessions{all: map[sessionKey]*session{}}
	_, _, err := m.join(sessionKey{"bank", "user", "ended"}, false, func() (*session, error) {
		t.Error("a new sign-in")
		return nil, errFull
	})
	if !errors.Is(err, TryLater{}) {
		t.Error(err)
	}
}

func TestResendNextToALink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
			got, err := c.Ask(ctx, Question{Text: "Code", Fields: codeField, Resend: true, Link: &Link{URL: "https://bank.example/help"}})
			if got["resend"] != "1" {
				t.Errorf("%v", got)
			}
			return account(), err
		}))
		if a := h.reply(req(), question(t, h.post(req())).ID, map[string]string{"resend": "1"}); a.Accounts == nil {
			t.Errorf("%+v", a)
		}
		time.Sleep(time.Hour)
	})
}

func TestPlusSignIsDropped(t *testing.T) {
	h := start(t, run(func(context.Context, *Call) (Result, error) {
		return account(Transaction{ID: "1", Amount: "+5.00", Time: time.Unix(1500, 0)}), nil
	}))
	if a := h.post(req()); a.Accounts[0].Transactions[0].Amount != "5.00" {
		t.Errorf("%+v", a)
	}
}

func TestStoppingLetsRequestsFinish(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	finished := false
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stop()
		time.Sleep(200 * time.Millisecond)
		finished = true
	})}
	go func() {
		if r, err := http.Get("http://" + listener.Addr().String()); err == nil {
			r.Body.Close()
		}
	}()
	if err := serve(ctx, server, listener); err != nil || !finished {
		t.Errorf("%v, finished %v", err, finished)
	}
}

func TestNothingAtAllIsNoSuccess(t *testing.T) {
	h := start(t, run(func(context.Context, *Call) (Result, error) { return Result{}, nil }))
	wantError(t, h.post(req()), "try_later")
}

func TestEndedSessionStillBringsTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := start(t, run(func(ctx context.Context, c *Call) (Result, error) {
			c.Save([]byte("replaced"))
			<-ctx.Done()
			return Result{}, ctx.Err()
		}))
		go func() {
			time.Sleep(100 * time.Millisecond) // before the saved state is answered
			h.raw("POST", "/v1/accounts", []byte(`{"service":"bank","connection_id":"user-1.0","session":"session-1","cancel":true}`))
		}()
		if a := h.post(req()); a.Error != "try_later" || a.Connection == "" {
			t.Errorf("%+v", a)
		}
	})
}

func TestListenAddress(t *testing.T) {
	for want, env := range map[string]map[string]string{
		":8192":          {},
		"127.0.0.1:8193": {"HOST": "127.0.0.1", "PORT": "8193"},
		"[::1]:8192":     {"HOST": "::1"},
	} {
		if got := listenAddress(func(name string) string { return env[name] }); got != want {
			t.Errorf("%v: %q, want %q", env, got, want)
		}
	}
}
