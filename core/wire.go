package core

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxRequest   = 2 << 20
	maxAnswer    = 16 << 20
	maxServices  = 4 << 20
	maxLogo      = 32 << 10
	maxImage     = 512 << 10
	maxFields    = 8
	maxOptions   = 100
	maxText      = 2000
	maxTitle     = 100
	maxLabel     = 200
	minState     = 22
	maxErrors    = 50
	maxErrorText = 300
)

var (
	serviceID = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	anyID     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	decimal   = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?$`)
)

type wireRequest struct {
	Service       string            `json:"service"`
	ConnectionID  string            `json:"connection_id"`
	Connection    string            `json:"connection"`
	Session       string            `json:"session"`
	BalancesOnly  bool              `json:"balances_only"`
	StartDate     int64             `json:"start_date"`
	EndDate       int64             `json:"end_date"`
	Interactive   bool              `json:"interactive"`
	Language      string            `json:"language"`
	Timezone      string            `json:"timezone"`
	CallbackURL   string            `json:"callback_url"`
	Ask           string            `json:"ask"`
	Answers       map[string]string `json:"answers"`
	AnswersSealed string            `json:"answers_sealed"`
	Cancel        bool              `json:"cancel"`
}

func (r *wireRequest) answered() bool { return r.Answers != nil || r.AnswersSealed != "" }

func (r *wireRequest) valid() bool {
	return anyID.MatchString(r.ConnectionID) && anyID.MatchString(r.Session) &&
		(r.Ask == "" || anyID.MatchString(r.Ask))
}

func (r *wireRequest) request() Request {
	out := Request{BalancesOnly: r.BalancesOnly, Interactive: r.Interactive, Language: r.Language, CallbackURL: r.CallbackURL}
	if !r.BalancesOnly {
		out.Start, out.End = time.Unix(r.StartDate, 0).UTC(), time.Unix(r.EndDate, 0).UTC()
	}
	zone, err := time.LoadLocation(r.Timezone)
	if err != nil {
		zone = time.UTC
	}
	out.Timezone = zone
	return out
}

type answer struct {
	Accounts   []wireAccount `json:"accounts,omitzero"`
	Errors     []string      `json:"errors,omitempty"`
	FetchedAt  int64         `json:"fetched_at,omitempty"`
	Ask        *wireQuestion `json:"ask,omitempty"`
	Error      string        `json:"error,omitempty"`
	RetryAfter int64         `json:"retry_after,omitempty"`
	Connection string        `json:"connection,omitempty"`
	Ticket     string        `json:"disconnect_ticket,omitempty"`
}

type wireDisconnect struct {
	Service      string `json:"service"`
	ConnectionID string `json:"connection_id"`
	Ticket       string `json:"ticket"`
}

type wireQuestion struct {
	ID     string  `json:"id"`
	Title  string  `json:"title,omitempty"`
	Text   string  `json:"text"`
	Error  string  `json:"error,omitempty"`
	Fields []Field `json:"fields,omitempty"`
	Image  string  `json:"image,omitempty"`
	Link   *Link   `json:"link,omitempty"`
	OK     bool    `json:"ok,omitempty"`
	Resend bool    `json:"resend,omitempty"`
}

func (q Question) wire(id string) *wireQuestion {
	return &wireQuestion{ID: id, Title: q.Title, Text: q.Text, Error: q.Error, Fields: q.Fields, Image: q.Image, Link: q.Link, OK: q.OK, Resend: q.Resend}
}

// pick keeps only what was asked for. A field left empty is there and empty.
func (q Question) pick(given map[string]string) map[string]string {
	out := map[string]string{}
	if q.Resend && given["resend"] != "" {
		return map[string]string{"resend": "1"}
	}
	for _, f := range q.Fields {
		out[f.ID] = given[f.ID]
	}
	if q.Link != nil && q.Link.Returns {
		out["callback_url"] = given["callback_url"]
	}
	return out
}

func short(text string, limit int) bool {
	return utf8.ValidString(text) && utf8.RuneCountInString(text) <= limit
}

func checkQuestion(q Question) (state string, err error) {
	bad := func(what string) (string, error) { return "", mistake("invalid question: " + what) }
	if q.Text == "" || !short(q.Text, maxText) || !short(q.Title, maxTitle) {
		return bad("text or title")
	}
	if q.Error != "" && q.Error != WrongAnswer && q.Error != CodeExpired {
		return bad("error")
	}
	kinds := 0
	for _, is := range []bool{len(q.Fields) > 0, q.OK, q.Link != nil && q.Link.Returns} {
		if is {
			kinds++
		}
	}
	if kinds == 0 {
		return bad("nothing to answer: use Waiting")
	}
	if kinds > 1 {
		return bad("only one of fields, ok and a returning link")
	}
	if q.Resend && len(q.Fields) == 0 {
		return bad("resend without fields")
	}
	if len(q.Fields) > maxFields {
		return bad("too many fields")
	}
	seen := map[string]bool{"resend": true, "callback_url": true}
	for _, f := range q.Fields {
		if !anyID.MatchString(f.ID) || seen[f.ID] || !short(f.Label, maxLabel) || !short(f.Hint, maxLabel) || len(f.Options) > maxOptions {
			return bad("field")
		}
		seen[f.ID] = true
		for _, o := range f.Options {
			if !short(o.Label, maxLabel) {
				return bad("option")
			}
		}
	}
	if q.Image != "" && !isPicture(q.Image, maxImage) {
		return bad("image")
	}
	if q.Link != nil {
		u, err := url.Parse(q.Link.URL)
		if err != nil || !isHTTPS(q.Link.URL) {
			return bad("link")
		}
		if q.Link.Returns {
			if state = u.Query().Get("state"); len(state) < minState {
				return bad("link without a random state")
			}
		}
	}
	return state, nil
}

func isHTTPS(address string) bool {
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func isPicture(dataURL string, limit int) bool {
	for prefix, magic := range map[string]string{
		"data:image/png;base64,":  "\x89PNG\r\n\x1a\n",
		"data:image/jpeg;base64,": "\xff\xd8\xff",
	} {
		if text, ok := strings.CutPrefix(dataURL, prefix); ok && len(dataURL) <= limit {
			raw, err := base64.StdEncoding.DecodeString(text)
			return err == nil && bytes.HasPrefix(raw, []byte(magic))
		}
	}
	return false
}

type wireAccount struct {
	Org          *wireOrg          `json:"org,omitempty"`
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Currency     string            `json:"currency"`
	Balance      string            `json:"balance"`
	Transactions []wireTransaction `json:"transactions"`
}

type wireOrg struct {
	Name string `json:"name"`
}

type wireTransaction struct {
	ID           string `json:"id"`
	Posted       int64  `json:"posted,omitempty"`
	TransactedAt int64  `json:"transacted_at,omitempty"`
	Pending      bool   `json:"pending,omitempty"`
	Amount       string `json:"amount"`
	Payee        string `json:"payee,omitempty"`
	Description  string `json:"description,omitempty"`
}

// resultAnswer keeps the rules a provider could easily miss: only booked rows
// inside the dates, no row without a usable id or amount, no id twice.
func resultAnswer(r Request, result Result, now time.Time) (answer, error) {
	if len(result.Accounts) == 0 && len(result.Errors) == 0 {
		return answer{}, mistake("no accounts and no errors")
	}
	out := answer{Accounts: []wireAccount{}, FetchedAt: now.Unix()}
	accounts := map[string]bool{}
	dropped := 0
	for _, a := range result.Accounts {
		id := strings.ToLower(a.ID)
		if a.ID == "" || strings.Join(strings.Fields(a.ID), " ") != a.ID || accounts[id] || a.Name == "" || a.Currency == "" || !decimal.MatchString(a.Balance) {
			return answer{}, mistake("invalid account: id, name, currency or balance")
		}
		accounts[id] = true
		w := wireAccount{ID: a.ID, Name: a.Name, Currency: a.Currency, Balance: strings.TrimPrefix(a.Balance, "+"), Transactions: []wireTransaction{}}
		if a.Org != "" {
			w.Org = &wireOrg{Name: a.Org}
		}
		if !r.BalancesOnly {
			var bad int
			w.Transactions, bad = rows(r, a.Transactions)
			dropped += bad
		}
		out.Accounts = append(out.Accounts, w)
	}
	for _, e := range result.Errors {
		if runes := []rune(e); len(runes) > maxErrorText {
			e = string(runes[:maxErrorText])
		}
		out.Errors = append(out.Errors, e)
	}
	if dropped > 0 {
		out.Errors = append([]string{fmt.Sprintf("Transactions without a usable id or amount were left out: %d.", dropped)}, out.Errors...)
	}
	if len(out.Errors) > maxErrors {
		more := len(out.Errors) - maxErrors + 1
		out.Errors = append(out.Errors[:maxErrors-1], fmt.Sprintf("And %d more problems.", more))
	}
	return out, nil
}

func rows(r Request, all []Transaction) (out []wireTransaction, dropped int) {
	booked := map[string]wireTransaction{}
	held := map[string]wireTransaction{}
	var order []string
	for _, t := range all {
		inside := !t.Time.Before(r.Start) && t.Time.Before(r.End)
		if !t.Pending && !t.Time.IsZero() && !inside {
			continue
		}
		w := wireTransaction{ID: t.ID, Pending: t.Pending, Amount: strings.TrimPrefix(t.Amount, "+"), Payee: t.Payee, Description: t.Description}
		_, seen := booked[t.ID]
		if t.Pending {
			_, seen = held[t.ID]
			if !t.Time.IsZero() {
				w.TransactedAt = t.Time.Unix()
			}
		} else {
			w.Posted = t.Time.Unix()
		}
		if t.ID == "" || strings.TrimSpace(t.ID) != t.ID || !decimal.MatchString(t.Amount) || seen || (!t.Pending && t.Time.IsZero()) {
			dropped++
			continue
		}
		if t.Pending {
			held[t.ID] = w
		} else {
			booked[t.ID] = w
		}
		order = append(order, t.ID)
	}
	all2 := maps.Clone(held)
	maps.Copy(all2, booked) // a hold that is also booked is booked
	out = []wireTransaction{}
	for _, id := range order {
		if w, ok := all2[id]; ok {
			out = append(out, w)
			delete(all2, id)
		}
	}
	return out, dropped
}
