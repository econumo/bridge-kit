package fakebank

import (
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/econumo/bridge-kit/bridgetest"
)

type answers = map[string]string

var password = answers{"login": Login, "password": Password}

// signIns connect each service. Every one ends with accounts.
var signIns = map[string]func(t *testing.T, s *bridgetest.Session, a bridgetest.Answer) bridgetest.Answer{
	"fake-sms": func(t *testing.T, s *bridgetest.Session, a bridgetest.Answer) bridgetest.Answer {
		return s.Reply(s.Reply(a, password), answers{"code": SMSCode})
	},
	"fake-approval": func(t *testing.T, s *bridgetest.Session, a bridgetest.Answer) bridgetest.Answer {
		if !a.Ask.OK {
			t.Errorf("%+v", a.Ask)
		}
		return s.Reply(a, answers{})
	},
	"fake-captcha": func(t *testing.T, s *bridgetest.Session, a bridgetest.Answer) bridgetest.Answer {
		if !strings.HasPrefix(a.Ask.Image, "data:image/png") {
			t.Error("no picture")
		}
		return s.Reply(s.Reply(a, answers{"captcha": "7k2m"}), answers{"kind": "personal"})
	},
	"fake-oauth": func(t *testing.T, s *bridgetest.Session, a bridgetest.Answer) bridgetest.Answer {
		link, err := url.Parse(a.Ask.Link.URL)
		if err != nil {
			t.Fatal(err)
		}
		back := link.Query().Get("redirect_uri") + "?code=demo&state="
		if again := s.Reply(a, answers{"callback_url": back + "forged"}); again.Ask == nil || again.Ask.ID != a.Ask.ID {
			t.Errorf("a forged state was taken: %+v", again)
		}
		return s.Reply(a, answers{"callback_url": back + link.Query().Get("state")})
	},
	"fake-hub": func(t *testing.T, s *bridgetest.Session, a bridgetest.Answer) bridgetest.Answer {
		return s.Reply(a, answers{"token": Token})
	},
	"fake-search": func(t *testing.T, s *bridgetest.Session, a bridgetest.Answer) bridgetest.Answer {
		return s.Reply(a, answers{"token": Token})
	},
	"fake-trouble": func(t *testing.T, s *bridgetest.Session, a bridgetest.Answer) bridgetest.Answer {
		return s.Reply(s.Reply(a, password), answers{"code": SMSCode})
	},
}

func connect(t *testing.T, b *bridgetest.Bridge, service string) any {
	t.Helper()
	s := b.Session(service, nil)
	a := signIns[service](t, s, s.Settle(s.Send()))
	if len(a.Accounts) != 2 || a.Accounts[0].Transactions == nil || len(a.Accounts[0].Transactions) != 0 {
		t.Fatalf("%s: %+v", service, a)
	}
	return s.Connection()
}

func syncOnce(b *bridgetest.Bridge, service string, connection any, start, end time.Time, interactive bool) (*bridgetest.Session, bridgetest.Answer) {
	s := b.Session(service, map[string]any{
		"connection": connection, "balances_only": false, "start_date": start.Unix(), "end_date": end.Unix(), "interactive": interactive,
	})
	return s, s.Settle(s.Send())
}

func TestConnectAndSyncEveryService(t *testing.T) {
	bank := New()
	for _, service := range bank.Services() {
		t.Run(service.ID, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				bank := New()
				b := bridgetest.New(t, bank.Services()...)
				time.Sleep(time.Until(time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)))
				connection := connect(t, b, service.ID)
				sent := bank.CodesSent()
				_, a := syncOnce(b, service.ID, connection, time.Now().AddDate(0, 0, -30), time.Now().Add(12*time.Hour), false)
				if len(a.Accounts) != 2 {
					t.Fatalf("%+v", a)
				}
				if n := len(a.Accounts[0].Transactions); n < 55 || !a.Accounts[0].Transactions[n-1].Pending {
					t.Errorf("%d rows", n)
				}
				if bank.CodesSent() != sent {
					t.Error("a sync alone sent a code")
				}
				time.Sleep(time.Hour)
			})
		})
	}
}

func TestPasswordArrivesUnchanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bank := New()
		s := bridgetest.New(t, bank.Services()...).Session("fake-sms", nil)
		a := s.Send()
		for _, wrong := range []string{strings.TrimSpace(strings.ReplaceAll(Password, " ", "")), strings.ToLower(Password) + " ", ""} {
			if a = s.Reply(a, answers{"login": Login, "password": wrong}); a.Ask.Error != "wrong_answer" || bank.CodesSent() != 0 {
				t.Fatalf("%q: %+v", wrong, a.Ask)
			}
		}
		if a = s.Reply(a, password); !a.Ask.Resend || bank.CodesSent() != 1 {
			t.Fatalf("%+v", a.Ask)
		}
		if a = s.Reply(a, answers{"code": "4217"}); a.Ask.Error != "wrong_answer" {
			t.Fatalf("%+v", a.Ask)
		}
		if a = s.Reply(a, answers{"resend": "1"}); a.Ask.Error != "" || bank.CodesSent() != 2 {
			t.Fatalf("%+v, %d codes", a.Ask, bank.CodesSent())
		}
		if a = s.Reply(a, answers{"code": SMSCode}); len(a.Accounts) != 2 {
			t.Fatalf("%+v", a)
		}
		time.Sleep(time.Hour)
	})
}

func TestTicket(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bank := New()
		b := bridgetest.New(t, bank.Services()...)
		s := b.Session("fake-sms", nil)
		a := signIns["fake-sms"](t, s, s.Send())
		start, end := time.Now().AddDate(0, 0, -3), time.Now()
		if _, again := syncOnce(b, "fake-sms", s.Connection(), start, end, false); len(again.Accounts) != 2 || again.Ticket == "" || a.Ticket == "" {
			t.Fatalf("%+v", again)
		}
		for range 2 {
			if got := b.Disconnect("fake-sms", a.Ticket); got != "" || bank.Ended() != 1 {
				t.Fatalf("%q, %d ended", got, bank.Ended())
			}
		}
		if _, after := syncOnce(b, "fake-sms", s.Connection(), start, end, false); after.Error != "sign_in_again" {
			t.Errorf("%+v", after)
		}
		time.Sleep(time.Hour)
	})
}

func TestRangeEdges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := bridgetest.New(t, New().Services()...)
		time.Sleep(time.Until(time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)))
		kyiv, err := time.LoadLocation("Europe/Kyiv")
		if err != nil {
			t.Fatal(err)
		}
		day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, kyiv) }
		connection := connect(t, b, "fake-sms")
		ids := func(from, to time.Time) (out []string) {
			_, a := syncOnce(b, "fake-sms", connection, from, to, false)
			for _, r := range a.Accounts[0].Transactions {
				if r.Pending {
					continue
				}
				if r.Posted < from.Unix() || r.Posted >= to.Unix() {
					t.Errorf("%s is outside", r.ID)
				}
				out = append(out, r.ID)
			}
			return out
		}
		// The clocks change on 29 March: that day has 23 hours.
		whole := ids(day(25), day(32))
		parts := append(ids(day(25), day(29)), append(ids(day(29), day(30)), ids(day(30), day(32))...)...)
		slices.Sort(whole) // the order of rows means nothing
		slices.Sort(parts)
		if !slices.Equal(whole, parts) || len(parts) != 14 {
			t.Errorf("%s\n%s", whole, parts)
		}
		time.Sleep(time.Hour)
	})
}

func TestTrouble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bank := New()
		b := bridgetest.New(t, bank.Services()...)
		start, end := time.Now().AddDate(0, 0, -3), time.Now()
		first := connect(t, b, "fake-trouble")
		connection := first
		for range 2 {
			s, a := syncOnce(b, "fake-trouble", connection, start, end, false)
			if len(a.Errors) != 1 || s.Connection() == connection {
				t.Fatalf("%+v", a)
			}
			connection = s.Connection()
		}
		if _, a := syncOnce(b, "fake-trouble", first, start, end, false); a.Error != "sign_in_again" {
			t.Fatalf("a used token worked: %+v", a)
		}
		sent := bank.CodesSent()
		if _, a := syncOnce(b, "fake-trouble", connection, start, end, false); a.Error != "needs_user" || bank.CodesSent() != sent {
			t.Fatalf("%+v, %d codes", a, bank.CodesSent()-sent)
		}
		s, a := syncOnce(b, "fake-trouble", connection, start, end, true)
		if a = s.Reply(a, answers{"code": SMSCode}); len(a.Accounts) != 2 || bank.CodesSent() != sent+1 {
			t.Fatalf("%+v", a)
		}
		time.Sleep(time.Hour)
	})
}

func TestBanks(t *testing.T) {
	b := bridgetest.New(t, New().Services()...)
	var list struct {
		Services []struct {
			ID         string
			Banks      []string
			BankSearch bool `json:"bank_search"`
		}
	}
	b.Do("GET", "/v1/services", nil, &list)
	if hub, finder := list.Services[4], list.Services[5]; len(hub.Banks) != 5000 || !finder.BankSearch || finder.Banks != nil {
		t.Errorf("%d banks, %+v", len(hub.Banks), finder)
	}
	var found struct{ Banks []struct{ Name string } }
	if b.Do("GET", "/v1/banks?service=fake-search&query=lakeside", nil, &found); len(found.Banks) != 50 || found.Banks[0].Name != "Lakeside Bank" {
		t.Errorf("%+v", found)
	}
}
