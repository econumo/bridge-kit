// Package simplefin connects banks in the US and Canada through SimpleFIN
// Bridge, where the user has an account of their own.
package simplefin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/econumo/econumo-bridges/core"
)

const (
	home       = "https://beta-bridge.simplefin.org/"
	create     = home + "simplefin/create"
	banksPage  = home + "search-institutions"
	maxBody    = 16 << 20
	maxDays    = 90                  // SimpleFIN cuts longer requests
	maxAtOnce  = 45 * 24 * time.Hour // it warns in "errors" above this
	hostSuffix = ".simplefin.org"
)

type provider struct {
	client func(*core.Call) *http.Client
	search *search
}

// Service is SimpleFIN. withSearch looks banks up on its website.
func Service(withSearch bool) core.Service {
	p := provider{client: (*core.Call).HTTP}
	if withSearch {
		p.search = &search{client: core.NewClient("beta-bridge.simplefin.org", logoHost), pages: map[string]cachedPage{}, logos: map[string]string{}, turn: make(chan struct{}, 1)}
	}
	return p.service()
}

func (p provider) service() core.Service {
	s := core.Service{
		ID: "simplefin", Name: "SimpleFIN", Countries: []string{"US", "CA"}, Background: true, MaxDays: maxDays,
		BanksURL: banksPage, SignupURL: home, Banks: popular, Hosts: []string{"*" + hostSuffix}, Run: p.run,
	}
	if p.search != nil {
		s.SearchBanks = p.search.banks
	}
	return s
}

func (p provider) run(ctx context.Context, c *core.Call) (core.Result, error) {
	if c.State == nil {
		access, err := p.connect(ctx, c)
		if err != nil {
			return core.Result{}, err
		}
		c.State = []byte(access)
		c.Save(c.State) // at once: the token cannot be used again
	}
	for {
		result, err := p.read(ctx, c)
		if !errors.Is(err, errPayment) {
			return result, err
		}
		if _, err := c.Ask(ctx, core.Question{
			Text: "SimpleFIN wants a payment before it returns your accounts. Check your subscription on its website, then go on here.",
			Link: &core.Link{URL: home}, OK: true,
		}); err != nil {
			return core.Result{}, err
		}
	}
}

var (
	errRefused    = errors.New("refused")
	errPayment    = errors.New("payment required")
	errUnexpected = errors.New("unexpected answer")
)

// connect asks for the setup token and exchanges it, which works only once.
func (p provider) connect(ctx context.Context, c *core.Call) (string, error) {
	q := core.Question{
		Text: "Create a setup token in your SimpleFIN account, where your banks are already added, and paste it here.",
		Link: &core.Link{URL: create}, Fields: []core.Field{{ID: "token", Type: core.Password, Label: "Setup token"}},
	}
	for {
		got, err := c.Ask(ctx, q)
		if err != nil {
			return "", err
		}
		q.Error = core.WrongAnswer
		address, ok := readToken(got["token"])
		if !ok {
			continue
		}
		body, err := p.do(ctx, c, http.MethodPost, address, nil)
		if errors.Is(err, errRefused) {
			q.Text = "SimpleFIN did not accept this setup token. Each one works once, so it was probably used already. If that was not you, " +
				"turn it off in your SimpleFIN account. Then create a new one and paste it here."
			continue
		}
		if err != nil {
			return "", err
		}
		access := strings.TrimSpace(string(body))
		if _, _, err := splitAccess(access); err != nil {
			return "", err
		}
		return access, nil
	}
}

func allowed(u *url.URL) bool {
	return u.Scheme == "https" && strings.HasSuffix(strings.ToLower(u.Host), hostSuffix)
}

func readToken(token string) (*url.URL, bool) {
	token = strings.TrimRight(strings.Join(strings.Fields(token), ""), "=")
	raw, err := base64.RawStdEncoding.DecodeString(token)
	if err != nil {
		return nil, false
	}
	u, err := url.Parse(strings.TrimSpace(string(raw)))
	if err != nil || !allowed(u) || u.User != nil {
		return nil, false
	}
	return u, true
}

func splitAccess(access string) (*url.URL, *url.Userinfo, error) {
	u, err := url.Parse(access)
	if err != nil || !allowed(u) || u.User == nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, nil, errUnexpected
	}
	if _, ok := u.User.Password(); !ok {
		return nil, nil, errUnexpected
	}
	user := u.User
	u.User = nil
	return u, user, nil
}

func (p provider) do(ctx context.Context, c *core.Call, method string, address *url.URL, user *url.Userinfo) ([]byte, error) {
	r, err := http.NewRequestWithContext(ctx, method, address.String(), nil)
	if err != nil {
		return nil, errUnexpected
	}
	if user != nil {
		password, _ := user.Password()
		r.SetBasicAuth(user.Username(), password)
	}
	client := *p.client(c)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	w, err := client.Do(r)
	if err != nil {
		return nil, err
	}
	defer w.Body.Close()
	switch w.StatusCode {
	case http.StatusOK:
		return io.ReadAll(io.LimitReader(w.Body, maxBody))
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errRefused
	case http.StatusPaymentRequired:
		return nil, errPayment
	}
	return nil, errUnexpected
}

type document struct {
	Errors   []json.RawMessage
	Accounts []account
}

type account struct {
	ID, Name, Currency, Balance string
	Org                         struct{ Name string }
	Transactions                []json.RawMessage
}

type transaction struct {
	ID           string
	Posted       int64
	TransactedAt int64 `json:"transacted_at"`
	Pending      bool
	Amount       string
	Payee        string
	Description  string
}

func (p provider) fetch(ctx context.Context, c *core.Call, query url.Values) (document, error) {
	var d document
	address, user, err := splitAccess(string(c.State))
	if err != nil {
		return d, core.ErrSignInAgain
	}
	query.Set("version", "1")
	address = address.JoinPath("accounts")
	address.RawQuery = query.Encode()
	body, err := p.do(ctx, c, http.MethodGet, address, user)
	if errors.Is(err, errRefused) {
		return d, core.ErrSignInAgain
	}
	if err != nil {
		return d, err
	}
	return d, json.Unmarshal(body, &d)
}

func (p provider) read(ctx context.Context, c *core.Call) (core.Result, error) {
	if c.Request.BalancesOnly {
		d, err := p.fetch(ctx, c, url.Values{"balances-only": {"1"}})
		if err != nil {
			return core.Result{}, err
		}
		return result([]document{d}), nil
	}
	// The newest piece first: it has today's balances, and only it is asked
	// for holds, or they would come twice.
	var pieces []document
	for end := c.Request.End; end.After(c.Request.Start); {
		start := end.Add(-maxAtOnce)
		if start.Before(c.Request.Start) {
			start = c.Request.Start
		}
		query := url.Values{"start-date": {strconv.FormatInt(start.Unix(), 10)}, "end-date": {strconv.FormatInt(end.Unix(), 10)}}
		if len(pieces) == 0 {
			query.Set("pending", "1")
		}
		d, err := p.fetch(ctx, c, query)
		if err != nil {
			return core.Result{}, err
		}
		pieces = append(pieces, d)
		end = start
	}
	return result(pieces), nil
}

var decimal = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?$`)

// result joins the pieces. An account core would refuse is left out here, so
// that one of them does not stop all the others.
func result(pieces []document) core.Result {
	var out core.Result
	at := map[string]int{} // account id to its place in out.Accounts
	unreadable := map[string]bool{}
	for _, d := range pieces {
		for _, raw := range d.Errors {
			text := "SimpleFIN reported a problem."
			_ = json.Unmarshal(raw, &text)
			if !slices.Contains(out.Errors, text) {
				out.Errors = append(out.Errors, text)
			}
		}
		inPiece := map[string]bool{}
		for i, a := range d.Accounts {
			key := strings.ToLower(a.ID)
			if a.ID == "" || strings.Join(strings.Fields(a.ID), " ") != a.ID || inPiece[key] || a.Name == "" || a.Currency == "" || !decimal.MatchString(a.Balance) {
				unreadable[fmt.Sprintf("%d %s", i, a.ID)] = true
				continue
			}
			inPiece[key] = true
			place, seen := at[key]
			if !seen {
				place = len(out.Accounts)
				at[key] = place
				out.Accounts = append(out.Accounts, core.Account{ID: a.ID, Name: a.Name, Currency: a.Currency, Balance: a.Balance, Org: a.Org.Name})
			}
			for _, raw := range a.Transactions {
				out.Accounts[place].Transactions = append(out.Accounts[place].Transactions, readRow(raw))
			}
		}
	}
	if len(unreadable) > 0 {
		out.Errors = append(out.Errors, fmt.Sprintf("Accounts that could not be read were left out: %d.", len(unreadable)))
	}
	if len(out.Accounts) == 0 && len(out.Errors) == 0 {
		out.Errors = []string{"SimpleFIN has no accounts for you yet. Add your bank on its website first."}
	}
	return out
}

// readRow returns an empty transaction for one it cannot read: core counts it.
func readRow(raw json.RawMessage) core.Transaction {
	var t transaction
	if json.Unmarshal(raw, &t) != nil {
		return core.Transaction{}
	}
	out := core.Transaction{ID: t.ID, Amount: t.Amount, Pending: t.Pending, Payee: t.Payee, Description: t.Description}
	seconds := t.Posted
	if t.Pending && t.TransactedAt > 0 {
		seconds = t.TransactedAt
	}
	if seconds > 0 {
		out.Time = time.Unix(seconds, 0)
	}
	return out
}
