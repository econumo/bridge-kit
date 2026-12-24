package simplefin

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/econumo/econumo-bridges/bridgetest"
	"github.com/econumo/econumo-bridges/core"
)

const (
	claimAddress = "https://beta-bridge.simplefin.org/simplefin/claim/ABC"
	access       = "https://user:p%40ss@beta-bridge.simplefin.org/simplefin"
	oneAccount   = `{"errors": [], "accounts": [{"id": "ACT-1", "name": "Checking", "currency": "USD", "balance": "10.50", "org": {"name": "Lakeside Bank"}}]}`
)

func setupToken(address string) string { return base64.StdEncoding.EncodeToString([]byte(address)) }

type roundTrip func(*http.Request) (int, string)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := f(r)
	header := http.Header{}
	if status == http.StatusFound {
		header.Set("Location", body)
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// bridge has SimpleFIN's server replaced: claim and accounts answer for it.
func bridge(t *testing.T, claim, accounts roundTrip) *bridgetest.Bridge {
	p := provider{client: func(*core.Call) *http.Client {
		return &http.Client{Transport: roundTrip(func(r *http.Request) (int, string) {
			if r.Method == http.MethodPost {
				return claim(r)
			}
			return accounts(r)
		})}
	}}
	return bridgetest.New(t, p.service())
}

func always(status int, body string) roundTrip {
	return func(*http.Request) (int, string) { return status, body }
}

func never(t *testing.T) roundTrip {
	return func(r *http.Request) (int, string) {
		t.Errorf("unexpected request: %s %s", r.Method, r.URL.Redacted())
		return 500, ""
	}
}

func connected(t *testing.T, b *bridgetest.Bridge) *bridgetest.Session {
	t.Helper()
	s := b.Session("simplefin", nil)
	if a := s.Reply(s.Send(), map[string]string{"token": setupToken(claimAddress)}); a.Error != "" || a.Connection == "" {
		t.Fatalf("not connected: %+v", a)
	}
	return s
}

func syncChanges(s *bridgetest.Session, start, end time.Time) map[string]any {
	return map[string]any{"connection": s.Connection(), "balances_only": false, "start_date": start.Unix(), "end_date": end.Unix()}
}

func TestATokenIsClaimedOnceAndTheAccountsAreRead(t *testing.T) {
	claims := 0
	b := bridge(t, func(r *http.Request) (int, string) {
		claims++
		if r.URL.String() != claimAddress {
			t.Errorf("claimed %s", r.URL)
		}
		return 200, access + "\n"
	}, func(r *http.Request) (int, string) {
		user, password, _ := r.BasicAuth()
		if user != "user" || password != "p@ss" || r.URL.User != nil || r.URL.Path != "/simplefin/accounts" {
			t.Errorf("%s %s %s", user, password, r.URL)
		}
		if q := r.URL.Query(); q.Get("balances-only") != "1" || q.Get("version") != "1" {
			t.Errorf("query %v", q)
		}
		return 200, oneAccount
	})
	s := b.Session("simplefin", nil)
	a := s.Send()
	if a.Ask == nil || len(a.Ask.Fields) != 1 || a.Ask.Link == nil || a.Ask.Link.Returns {
		t.Fatalf("%+v", a)
	}
	// Copied out of a mail, a token may be broken into lines.
	token := setupToken(claimAddress)
	a = s.Reply(a, map[string]string{"token": " " + token[:20] + "\n" + strings.TrimRight(token[20:], "=") + " "})
	if len(a.Accounts) != 1 || a.Accounts[0].ID != "ACT-1" || a.Accounts[0].Org.Name != "Lakeside Bank" || a.Accounts[0].Balance != "10.50" {
		t.Errorf("%+v", a)
	}
	if s.Send(); claims != 1 {
		t.Errorf("%d claims", claims)
	}
}

func TestATokenThatIsNoAddressOfSimpleFINIsNeverSentAnywhere(t *testing.T) {
	for _, token := range []string{
		"", "nonsense", setupToken("not an address"), setupToken("http://beta-bridge.simplefin.org/claim/x"),
		setupToken("https://simplefin.org.evil.example/claim/x"), setupToken("https://evilsimplefin.org/claim/x"),
		setupToken("https://beta-bridge.simplefin.org:8443/claim/x"), setupToken("https://user:pass@beta-bridge.simplefin.org/claim/x"),
	} {
		s := bridge(t, never(t), never(t)).Session("simplefin", nil)
		if a := s.Reply(s.Send(), map[string]string{"token": token}); a.Ask == nil || a.Ask.Error != core.WrongAnswer {
			t.Errorf("%q: %+v", token, a)
		}
	}
}

func TestAUsedTokenIsRefusedWithAWarning(t *testing.T) {
	s := bridge(t, always(403, "Forbidden"), never(t)).Session("simplefin", nil)
	a := s.Reply(s.Send(), map[string]string{"token": setupToken(claimAddress)})
	if a.Ask == nil || a.Ask.Error != core.WrongAnswer || !strings.Contains(a.Ask.Text, "used already") {
		t.Errorf("%+v", a)
	}
}

func TestAnUnusableAnswerToAClaim(t *testing.T) {
	for name, claim := range map[string]roundTrip{
		"redirect":     always(302, "https://beta-bridge.simplefin.org/"),
		"down":         always(502, ""),
		"no password":  always(200, "https://user@beta-bridge.simplefin.org/simplefin"),
		"another host": always(200, "https://user:pass@evil.example/simplefin"),
		"a page":       always(200, "<html>"),
	} {
		s := bridge(t, claim, never(t)).Session("simplefin", nil)
		if a := s.Reply(s.Send(), map[string]string{"token": setupToken(claimAddress)}); a.Error != "try_later" {
			t.Errorf("%s: %+v", name, a)
		}
	}
}

func TestTheAccessIsKeptWhenTheAccountsFail(t *testing.T) {
	s := bridge(t, always(200, access), always(500, "")).Session("simplefin", nil)
	if a := s.Reply(s.Send(), map[string]string{"token": setupToken(claimAddress)}); a.Error != "try_later" || a.Connection == "" {
		t.Errorf("the token is spent, so the access must reach the user: %+v", a)
	}
}

func TestALongSyncIsAskedInPiecesOf45Days(t *testing.T) {
	end := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	start := end.AddDate(0, 0, -90)
	var asked []string
	b := bridge(t, always(200, access), func(r *http.Request) (int, string) {
		q := r.URL.Query()
		if q.Get("balances-only") == "1" {
			return 200, oneAccount
		}
		from, _ := strconv.ParseInt(q.Get("start-date"), 10, 64)
		to, _ := strconv.ParseInt(q.Get("end-date"), 10, 64)
		asked = append(asked, fmt.Sprintf("%d days, pending %q", (to-from)/86400, q.Get("pending")))
		hold := ""
		if q.Get("pending") == "1" {
			hold = `{"id": "hold", "posted": 0, "transacted_at": ` + strconv.FormatInt(to-60, 10) + `, "pending": true, "amount": "-3.00", "description": "Fuel"},`
		}
		return 200, fmt.Sprintf(`{"errors": ["Lakeside Bank needs attention"], "accounts": [{"id": "ACT-1", "name": "Checking", "currency": "USD", "balance": "%d.00",
			"transactions": [%s {"id": "T%d", "posted": %d, "amount": "-4.50", "payee": "Corner Coffee", "description": "CARD"}]}]}`, to, hold, from, from)
	})
	a := b.Session("simplefin", syncChanges(connected(t, b), start, end)).Send()
	if want := []string{`45 days, pending "1"`, `45 days, pending ""`}; !slices.Equal(asked, want) {
		t.Errorf("asked %q", asked)
	}
	if len(a.Accounts) != 1 || len(a.Accounts[0].Transactions) != 3 || a.Accounts[0].Balance != strconv.FormatInt(end.Unix(), 10)+".00" {
		t.Fatalf("%+v", a)
	}
	if rows := a.Accounts[0].Transactions; !rows[0].Pending || rows[2].Posted != start.Unix() || rows[2].Payee != "Corner Coffee" || rows[2].Amount != "-4.50" {
		t.Errorf("%+v", rows)
	}
	if !slices.Equal(a.Errors, []string{"Lakeside Bank needs attention"}) {
		t.Errorf("errors %q", a.Errors)
	}
}

func TestASyncOfDecadesIsCutToTheLongestHistory(t *testing.T) {
	end := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	requests := 0
	b := bridge(t, always(200, access), func(*http.Request) (int, string) { requests++; return 200, oneAccount })
	s := connected(t, b)
	requests = 0
	if a := b.Session("simplefin", syncChanges(s, time.Unix(0, 0), end)).Send(); len(a.Accounts) != 1 || requests != 3 { // 91 days
		t.Errorf("%d requests, %+v", requests, a)
	}
}

func Test90DaysWithAClockChangeKeepTheirFirstHour(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	end := time.Date(2026, 12, 1, 0, 0, 0, 0, zone)
	start := end.AddDate(0, 0, -90)
	b := bridge(t, always(200, access), always(200, fmt.Sprintf(`{"accounts": [{"id": "A", "name": "Checking", "currency": "USD", "balance": "1.00",
		"transactions": [{"id": "1", "posted": %d, "amount": "-1.00"}]}]}`, start.Add(time.Minute).Unix())))
	a := b.Session("simplefin", syncChanges(connected(t, b), start, end)).Send()
	if len(a.Accounts) != 1 || len(a.Accounts[0].Transactions) != 1 {
		t.Errorf("%+v", a)
	}
}

func TestOneBadAccountOrRowDoesNotSpoilTheRest(t *testing.T) {
	end := time.Now().Truncate(time.Second)
	posted := end.Add(-time.Hour).Unix()
	b := bridge(t, always(200, access), always(200, fmt.Sprintf(`{"accounts": [
		{"id": "A", "name": "Good", "currency": "USD", "balance": "1.00", "transactions": [
			{"id": "1", "posted": %d, "amount": "-1.00"}, {"id": 7, "posted": "x"}, {"id": "2", "posted": 0, "amount": "-1.00"}]},
		{"id": "a", "name": "The same id", "currency": "USD", "balance": "1.00"},
		{"id": "B", "name": "", "currency": "USD", "balance": "1.00"},
		{"id": "C", "name": "Points", "currency": "USD", "balance": "many"}]}`, posted)))
	a := b.Session("simplefin", syncChanges(connected(t, b), end.AddDate(0, 0, -30), end)).Send()
	if len(a.Accounts) != 1 || len(a.Accounts[0].Transactions) != 1 {
		t.Errorf("%+v", a.Accounts)
	}
	if !slices.Equal(a.Errors, []string{"Transactions without a usable id or amount were left out: 2.", "Accounts that could not be read were left out: 3."}) {
		t.Errorf("%q", a.Errors)
	}
}

func TestNoBankAddedYet(t *testing.T) {
	s := bridge(t, always(200, access), always(200, `{"errors": [], "accounts": []}`)).Session("simplefin", nil)
	a := s.Reply(s.Send(), map[string]string{"token": setupToken(claimAddress)})
	if a.Error != "" || a.Connection == "" || len(a.Errors) != 1 || !strings.Contains(a.Errors[0], "Add your bank") {
		t.Errorf("%+v", a)
	}
}

func TestAccessThatWasTurnedOff(t *testing.T) {
	for _, status := range []int{401, 403} {
		off := false
		b := bridge(t, always(200, access), func(*http.Request) (int, string) {
			if off {
				return status, `{"errors": ["Forbidden"], "accounts": []}`
			}
			return 200, oneAccount
		})
		s := connected(t, b)
		off = true
		if a := b.Session("simplefin", map[string]any{"connection": s.Connection()}).Send(); a.Error != "sign_in_again" {
			t.Errorf("%d: %+v", status, a)
		}
	}
}

func TestAnEndedSubscriptionIsToldAndTriedAgain(t *testing.T) {
	paid := true
	b := bridge(t, always(200, access), func(*http.Request) (int, string) {
		if !paid {
			return 402, ""
		}
		return 200, oneAccount
	})
	s := connected(t, b)
	paid = false
	if a := b.Session("simplefin", map[string]any{"connection": s.Connection(), "interactive": false}).Send(); a.Error != "needs_user" {
		t.Errorf("nobody there: %+v", a)
	}
	next := b.Session("simplefin", map[string]any{"connection": s.Connection()})
	a := next.Send()
	if a.Ask == nil || !a.Ask.OK || a.Ask.Link == nil {
		t.Fatalf("%+v", a)
	}
	paid = true
	if a = next.Reply(a, map[string]string{}); len(a.Accounts) != 1 {
		t.Errorf("%+v", a)
	}
}

func TestTheServiceSaysThatTheUserNeedsAnAccount(t *testing.T) {
	s := Service(false)
	if s.SignupURL == "" || s.BanksURL == "" || !s.Background || s.MaxDays != 90 || s.SearchBanks != nil {
		t.Errorf("%+v", s)
	}
	if Service(true).SearchBanks == nil {
		t.Error("no search")
	}
	for _, search := range []bool{false, true} {
		if !slices.Contains(Service(search).Banks, "RBC Royal Bank of Canada") {
			t.Error("the popular banks are not listed")
		}
	}
	for _, address := range []string{s.SignupURL, s.BanksURL} {
		if u, err := url.Parse(address); err != nil || !allowed(u) {
			t.Error(address)
		}
	}
}
