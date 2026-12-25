# Writing a provider

A provider is one Go function that signs in to a bank and returns accounts. `core` does everything
around it: the requests, sessions, encryption, limits and logging. The rules it follows are in
Econumo's guide, `docs/econumo-bridges.md`.

This is a whole provider for a bank that does not exist. It asks for a password, the bank sends a
code, and the token is kept for the next sync. It is also in
[examples/provider](../examples/provider/provider.go).

```go
// Package provider is the example of docs/writing-a-provider.md.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/econumo/bridge-kit/core"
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
			c.Save(c.State) // encrypted, and kept by Econumo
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
```

## What to know

- **`Run` is called once** for each connect and each sync, however often Econumo repeats a request.
  It may wait at `Ask` for minutes. When the user closes the dialog, `ctx` ends.
- **`Ask` returns exactly what the user typed.** It may be empty. Do not turn a code into a number.
- **Nobody there?** With `Request.Interactive` false, `Ask` returns `core.ErrNeedsUser`: pass it on.
  If the bank sends a code before you ask for it, check `Interactive` before that request.
- **`Save` as soon as the bank replaces a token**, before anything slow. Econumo stores the state at
  once, encrypted. Do not save the password if there is a token.
- **Does something stay open at the bank**, such as an item an aggregator bills for? Call `Ticket`
  with its id or token right before `Save`, in every `Run`, and set `Service.Disconnect`, which ends
  it. Econumo calls that after the user signed out, and again until it returns nil.
- **`Waiting`** shows a text while you wait for an approval or a slow bank. **`WaitingAt`** adds a button
  for a page of the bank that does not send the user back to Econumo.
- **Ids never change.** Use the bank's. Without one, build it from things that stay the same. Econumo
  skips transactions by their id.
- **Amounts**: `core.Minor` for cents. Never use floating-point numbers.
- **Something could not be read?** Name it in `Result.Errors` and return the rest. If nothing could
  be read, return an error.
- **Errors**: `ErrSignInAgain` if the bank no longer takes the state, `ErrNeedsUser`,
  `ErrUnsupported`, `TryLater`. Any other error is "try later" to the user, and only its Go type is
  logged. Do not log by yourself.

## Test it

Your bridge is a repository of its own: `go get github.com/econumo/bridge-kit@main`, the provider, and a
`main.go` with `core.Serve`, like [bridges/example](../bridges/example/main.go). Package [`bridgetest`](../bridgetest) plays Econumo in
your tests, and the [checker](../checker) tests the running bridge.
[fakebank_test.go](../providers/fakebank/fakebank_test.go) shows both ends: sign-ins, wrong codes, and
the edges of the dates.
