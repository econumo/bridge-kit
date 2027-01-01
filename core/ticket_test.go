package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// plaidLike keeps something at the bank that has to be ended there.
type plaidLike struct {
	mu    sync.Mutex
	ended []string
	err   error
	slow  time.Duration
}

func (b *plaidLike) service() Service {
	s := run(func(_ context.Context, c *Call) (Result, error) {
		c.Ticket([]byte("item 1"))
		c.Save([]byte("token"))
		return account(), nil
	})
	s.Disconnect = func(ctx context.Context, client *http.Client, ticket []byte) error {
		if client == nil {
			return errors.New("no client")
		}
		select {
		case <-time.After(b.slow):
		case <-ctx.Done():
			return ctx.Err()
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		b.ended = append(b.ended, string(ticket))
		return b.err
	}
	return s
}

func (h *harness) disconnect(service, connectionID, ticket string) string {
	h.t.Helper()
	body, _ := json.Marshal(map[string]string{"service": service, "connection_id": connectionID, "ticket": ticket})
	w := h.raw("POST", "/v1/disconnect", body)
	if w.Code != http.StatusOK {
		h.t.Fatalf("status %d", w.Code)
	}
	return strings.TrimSpace(w.Body.String())
}

func TestTicketEndsTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bank := &plaidLike{}
		h := start(t, bank.service())
		a := h.post(req())
		if a.Accounts == nil || a.Connection == "" || a.Ticket == "" || strings.Contains(a.Ticket, "item") {
			t.Fatalf("%+v", a)
		}
		for range 2 { // the confirmation may have been lost
			if got := h.disconnect("bank", "user-1.0", a.Ticket); got != "{}" {
				t.Fatal(got)
			}
		}
		if len(bank.ended) != 2 || bank.ended[0] != "item 1" {
			t.Errorf("%q", bank.ended)
		}
		time.Sleep(time.Hour)
	})
}

func TestTicketFitsNothingElse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bank, other := &plaidLike{}, &plaidLike{}
		second := other.service()
		second.ID = "bank-2"
		h := start(t, bank.service(), second)
		a := h.post(req())
		middle := len(a.Ticket) / 2
		changed := a.Ticket[:middle] + string('A'+(a.Ticket[middle]-'A'+1)%2) + a.Ticket[middle+1:]
		for what, try := range map[string][3]string{
			"another connection_id": {"bank", "user-1.1", a.Ticket}, "another service": {"bank-2", "user-1.0", a.Ticket},
			"an unknown service": {"nobody", "user-1.0", a.Ticket}, "a changed ticket": {"bank", "user-1.0", changed},
			"a connection": {"bank", "user-1.0", a.Connection}, "nothing": {"bank", "user-1.0", ""},
		} {
			if got := h.disconnect(try[0], try[1], try[2]); got != `{"error":"unsupported"}` {
				t.Errorf("%s: %s", what, got)
			}
		}
		if len(bank.ended)+len(other.ended) != 0 {
			t.Errorf("ended %q %q", bank.ended, other.ended)
		}
		r := req()
		r.Session, r.Connection = "session-2", a.Ticket
		wantError(t, h.post(r), "sign_in_again")
		time.Sleep(time.Hour)
	})
}

func TestDisconnectFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bank := &plaidLike{}
		h := start(t, bank.service())
		ticket := h.post(req()).Ticket
		bank.err = errors.New("private text")
		if got := h.disconnect("bank", "user-1.0", ticket); got != `{"error":"try_later"}` {
			t.Error(got)
		}
		bank.err = ErrSignInAgain // means nothing here: only an empty answer ends the retries
		if got := h.disconnect("bank", "user-1.0", ticket); got != `{"error":"try_later"}` {
			t.Error(got)
		}
		bank.slow = time.Hour
		begin := time.Now()
		if got := h.disconnect("bank", "user-1.0", ticket); got != `{"error":"try_later"}` || time.Since(begin) > 25*time.Second {
			t.Error(got, time.Since(begin))
		}
		if strings.Contains(h.log.String(), "private") || strings.Contains(h.log.String(), ticket) {
			t.Error(h.log.String())
		}
		time.Sleep(time.Hour)
	})
}

func TestDisconnectPanics(t *testing.T) {
	s := run(func(_ context.Context, c *Call) (Result, error) { return account(), nil })
	s.Disconnect = func(context.Context, *http.Client, []byte) error { panic("private text") }
	h := start(t, s)
	ticket := sealTicket(testKey, []byte("x"), "bank", "user-1.0")
	if got := h.disconnect("bank", "user-1.0", ticket); got != `{"error":"try_later"}` || strings.Contains(h.log.String(), "private") {
		t.Error(got, h.log.String())
	}
}

func TestTicketOfAnOlderKeyOpens(t *testing.T) {
	bank := &plaidLike{}
	h := startWith(t, []string{otherKey, testKey}, bank.service())
	if got := h.disconnect("bank", "user-1.0", sealTicket(testKey, []byte("item 1"), "bank", "user-1.0")); got != "{}" {
		t.Error(got)
	}
}

// Without its ticket a connection at the bank could never be ended.
func TestTicketSurvivesAFailedSignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := (&plaidLike{}).service()
		s.Run = func(_ context.Context, c *Call) (Result, error) {
			c.Ticket([]byte("item 1"))
			c.Save([]byte("token"))
			return Result{}, errors.New("the bank is down")
		}
		if a := start(t, s).post(req()); a.Error != "try_later" || a.Ticket == "" || a.Connection == "" {
			t.Errorf("%+v", a)
		}
		time.Sleep(time.Hour)
	})
}

func TestTicketMistakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		withTicket := func(size int) Service {
			return run(func(ctx context.Context, c *Call) (Result, error) {
				c.Ticket(make([]byte, size))
				return account(), nil
			})
		}
		h := start(t, withTicket(1))
		if a := h.post(req()); a.Error != "try_later" || !strings.Contains(h.log.String(), "Disconnect") {
			t.Errorf("a ticket nobody can use: %+v, %s", a, h.log.String())
		}
		s := withTicket(16 << 10)
		s.Disconnect = (&plaidLike{}).service().Disconnect
		if a := start(t, s).post(req()); a.Error != "try_later" || a.Ticket != "" {
			t.Errorf("a ticket that is too long: %+v", a)
		}
		time.Sleep(time.Hour)
	})
}

func TestDisconnectWithoutTickets(t *testing.T) {
	h := start(t, (&smsBank{}).service())
	if got := h.disconnect("bank", "user-1.0", "v1.x"); got != `{"error":"unsupported"}` {
		t.Error(got)
	}
	if w := h.raw("POST", "/v1/disconnect", []byte("{")); w.Code != http.StatusBadRequest {
		t.Error(w.Code)
	}
}

// The user closed the dialog, or never came back for the answer.
func TestASignInNobodyCollectsIsEnded(t *testing.T) {
	for name, tc := range map[string]struct {
		cancel, saved bool
		want          int
	}{"cancelled": {true, false, 1}, "forgotten": {false, false, 1}, "told already": {true, true, 0}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				bank := &plaidLike{err: errors.New("down")}
				s := bank.service()
				s.Run = func(ctx context.Context, c *Call) (Result, error) {
					c.Waiting("Approve it in the app")
					time.Sleep(time.Minute) // the bank does not hear of a cancelled ctx
					c.Ticket([]byte("item 1"))
					c.Save([]byte("token"))
					time.Sleep(time.Minute)
					return account(), nil
				}
				h := start(t, s)
				a := h.post(req())
				if a.Ask == nil || a.Ticket != "" {
					t.Fatalf("%+v", a)
				}
				if tc.saved {
					time.Sleep(61 * time.Second)
					r := req()
					r.Ask = a.Ask.ID
					if a = h.post(r); a.Ticket == "" || a.Connection == "" {
						t.Fatalf("%+v", a)
					}
				}
				if tc.cancel {
					r := req()
					r.Cancel = true
					h.post(r)
				}
				time.Sleep(20 * time.Minute)
				bank.mu.Lock()
				if tc.want > 0 && len(bank.ended) < 2 {
					t.Errorf("tried %d times", len(bank.ended))
				}
				bank.err, bank.ended = nil, nil
				bank.mu.Unlock()
				time.Sleep(3 * time.Hour)
				bank.mu.Lock()
				defer bank.mu.Unlock()
				if len(bank.ended) != tc.want {
					t.Errorf("ended %q", bank.ended)
				}
			})
		})
	}
}

// Econumo ends what it has no connection for.
func TestATicketIsNotSentBeforeTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := (&plaidLike{}).service()
		s.Run = func(ctx context.Context, c *Call) (Result, error) {
			c.Ticket([]byte("item 1"))
			_, err := c.Ask(ctx, Question{Text: "Done?", OK: true})
			return Result{}, err
		}
		if a := start(t, s).post(req()); a.Ask == nil || a.Ticket != "" {
			t.Errorf("%+v", a)
		}
		time.Sleep(3 * time.Hour)
	})
}
