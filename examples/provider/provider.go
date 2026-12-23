// Package provider is the example of docs/writing-a-provider.md.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/econumo/econumo-bridges/core"
)

// Service connects Hilltop Bank, which wants a password and a code from an SMS.
func Service() core.Service {
	return core.Service{
		ID: "hilltop", Name: "Hilltop Bank", Countries: []string{"IE"}, Background: true, MaxDays: 90,
		Hosts: []string{"api.hilltop.example"}, // Call.HTTP reaches nothing else
		Run:   run,
	}
}

// run is called once for each connect and each sync.
func run(ctx context.Context, c *core.Call) (core.Result, error) {
	if c.State == nil { // the user connects
		if err := signIn(ctx, c); err != nil {
			return core.Result{}, err
		}
	}
	return read(ctx, c)
}

func signIn(ctx context.Context, c *core.Call) error {
	q := core.Question{Text: "Sign in to Hilltop Bank.", Fields: []core.Field{
		{ID: "login", Type: core.Text, Label: "Login"},
		{ID: "password", Type: core.Password, Label: "Password"},
	}}
	var started struct{ SignIn string }
	for {
		user, err := c.Ask(ctx, q) // waits until the user has answered
		if err != nil {
			return err
		}
		// The bank sends the SMS now. Never repeat this request by yourself.
		err = call(ctx, c, "/sign-in", "", map[string]string{"login": user["login"], "password": user["password"]}, &started)
		if err == nil {
			break
		}
		if !errors.Is(err, errRefused) {
			return err
		}
		q.Error = core.WrongAnswer
	}
	q = core.Question{Text: "Code from the SMS", Fields: []core.Field{{ID: "code", Type: core.Code, Label: "Code"}}}
	for {
		sms, err := c.Ask(ctx, q)
		if err != nil {
			return err
		}
		var done struct{ Token string }
		err = call(ctx, c, "/confirm", "", map[string]string{"sign_in": started.SignIn, "code": sms["code"]}, &done)
		if err == nil {
			c.State = []byte(done.Token)
			c.Save(c.State) // encrypted, and kept in the user's browser
			return nil
		}
		if !errors.Is(err, errRefused) {
			return err
		}
		q.Error = core.WrongAnswer
	}
}

func read(ctx context.Context, c *core.Call) (core.Result, error) {
	ask := map[string]any{}
	if !c.Request.BalancesOnly {
		// A day more on both sides: the bank filters by its own dates. core
		// drops what is outside the user's.
		ask["from"] = c.Request.Start.AddDate(0, 0, -1).Format(time.DateOnly)
		ask["to"] = c.Request.End.AddDate(0, 0, 1).Format(time.DateOnly)
	}
	var bank struct {
		Accounts []struct {
			ID, Name, Currency string
			Cents              int64
			Rows               []struct {
				ID, Shop string
				Cents    int64
				Booked   time.Time
				Hold     bool
			}
		}
	}
	err := call(ctx, c, "/accounts", string(c.State), ask, &bank)
	if errors.Is(err, errRefused) {
		return core.Result{}, core.ErrSignInAgain
	}
	if err != nil {
		return core.Result{}, err // the user reads "try later"
	}
	var result core.Result
	for _, a := range bank.Accounts {
		account := core.Account{ID: a.ID, Name: a.Name, Currency: a.Currency, Balance: core.Minor(a.Cents, 2)}
		for _, r := range a.Rows {
			account.Transactions = append(account.Transactions, core.Transaction{
				ID: r.ID, Amount: core.Minor(r.Cents, 2), Time: r.Booked, Pending: r.Hold, Payee: r.Shop,
			})
		}
		result.Accounts = append(result.Accounts, account)
	}
	return result, nil
}

var errRefused = errors.New("refused")

func call(ctx context.Context, c *core.Call, path, token string, body, into any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.hilltop.example"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	w, err := c.HTTP().Do(r)
	if err != nil {
		return err
	}
	defer w.Body.Close()
	switch w.StatusCode {
	case http.StatusOK:
		return json.NewDecoder(w.Body).Decode(into)
	case http.StatusUnauthorized:
		return errRefused
	case http.StatusTooManyRequests:
		return core.TryLater{RetryAfter: 10 * time.Minute}
	}
	return errors.New("unexpected status")
}
