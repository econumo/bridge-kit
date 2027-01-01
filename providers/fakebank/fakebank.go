// Package fakebank is a bank that does not exist. Its services use every kind
// of question of the protocol, for tests, the checker and trying out Econumo.
package fakebank

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/econumo/bridge-kit/core"
)

// What the services accept.
const (
	Login    = "demo"
	Password = `pä ss"wörd`
	SMSCode  = "004217"
	Captcha  = "7K2M"
	Token    = "demo-token"
)

// Bank counts what a real bank would do.
type Bank struct {
	// SlowSync is how long fake-trouble takes for the first sync.
	SlowSync time.Duration

	mu    sync.Mutex
	codes int
	used  map[string]bool // tokens fake-trouble has replaced
	ended map[string]bool // connections of fake-sms
}

func New() *Bank {
	return &Bank{SlowSync: 40 * time.Second, used: map[string]bool{}, ended: map[string]bool{}}
}

// CodesSent is the number of SMS codes so far.
func (b *Bank) CodesSent() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.codes
}

func (b *Bank) sendCode() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.codes++
}

// Ended is the number of connections a ticket has ended.
func (b *Bank) Ended() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.ended)
}

func (b *Bank) disconnect(_ context.Context, _ *http.Client, ticket []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	remember(b.ended, string(ticket))
	return nil
}

func (b *Bank) isOver(connection string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ended[connection]
}

// remember forgets everything now and then: growing for ever is worse.
func remember(set map[string]bool, key string) {
	if len(set) >= 10000 {
		clear(set)
	}
	set[key] = true
}

func (b *Bank) Services() []core.Service {
	countries := []string{"IE"}
	return []core.Service{
		{ID: "fake-sms", Name: "Fake Bank: SMS code", Aliases: []string{"Фейк Банк"}, Countries: countries, Background: true, MaxDays: 90, Run: b.sms, Disconnect: b.disconnect},
		{ID: "fake-approval", Name: "Fake Bank: approval in the app", Countries: countries, Run: approval},
		{ID: "fake-captcha", Name: "Fake Bank: captcha", Countries: countries, Background: true, Run: captcha},
		{ID: "fake-oauth", Name: "Fake Bank: the bank's own page", Countries: countries, Background: true, Run: oauth},
		{ID: "fake-hub", Name: "Fake Hub", Background: true, Run: hub, Banks: bankNames(), BanksURL: "https://hub.example.com/banks", SignupURL: "https://hub.example.com"},
		{ID: "fake-search", Name: "Fake Finder", Background: true, Run: hub, SearchBanks: search, BanksURL: "https://finder.example.com/banks", SignupURL: "https://finder.example.com"},
		{ID: "fake-trouble", Name: "Fake Bank: trouble", Countries: countries, Background: true, Run: b.trouble},
	}
}

// signedIn is the state of the services that need nothing but a sign-in.
var signedIn = []byte("signed in")

func (b *Bank) sms(ctx context.Context, c *core.Call) (core.Result, error) {
	connection := string(c.State)
	if c.State == nil {
		if err := b.signIn(ctx, c); err != nil {
			return core.Result{}, err
		}
		connection = rand.Text()
	} else if b.isOver(connection) {
		return core.Result{}, core.ErrSignInAgain
	}
	c.Ticket([]byte(connection))
	c.Save([]byte(connection))
	return accounts(c, "sms"), nil
}

// signIn asks for the password and then for the code.
func (b *Bank) signIn(ctx context.Context, c *core.Call) error {
	q := core.Question{
		Title: "Fake Bank", Text: "Sign in to Fake Bank. The login is " + Login + ".",
		Fields: []core.Field{
			{ID: "login", Type: core.Text, Label: "Login", Hint: "Not your real one"},
			{ID: "password", Type: core.Password, Label: "Password"},
		},
	}
	for {
		got, err := c.Ask(ctx, q)
		if err != nil {
			return err
		}
		if got["login"] == Login && got["password"] == Password {
			return b.askCode(ctx, c)
		}
		q.Error = core.WrongAnswer
	}
}

func (b *Bank) askCode(ctx context.Context, c *core.Call) error {
	if !c.Request.Interactive { // before the code is sent, not after
		return core.ErrNeedsUser
	}
	b.sendCode()
	q := core.Question{Text: "Code from the SMS to •• 17", Fields: []core.Field{{ID: "code", Type: core.Code, Label: "Code"}}, Resend: true}
	for {
		got, err := c.Ask(ctx, q)
		if err != nil {
			return err
		}
		switch {
		case got["resend"] != "":
			b.sendCode()
			q.Error = ""
		case got["code"] == SMSCode:
			return nil
		default:
			q.Error = core.WrongAnswer
		}
	}
}

func approval(ctx context.Context, c *core.Call) (core.Result, error) {
	if c.State == nil {
		if _, err := c.Ask(ctx, core.Question{Text: "Have the Fake Bank app ready. You will approve the sign-in there.", OK: true}); err != nil {
			return core.Result{}, err
		}
		c.Waiting("Approve the sign-in in the Fake Bank app.")
		if err := sleep(ctx, 3*time.Second); err != nil {
			return core.Result{}, err
		}
		c.Save(signedIn)
	}
	return accounts(c, "approval"), nil
}

func captcha(ctx context.Context, c *core.Call) (core.Result, error) {
	kind := string(c.State)
	if c.State == nil {
		q := core.Question{Text: "Type the characters from the picture", Image: captchaImage(), Fields: []core.Field{{ID: "captcha", Type: core.Text, Label: "Characters"}}}
		for {
			got, err := c.Ask(ctx, q)
			if err != nil {
				return core.Result{}, err
			}
			if strings.EqualFold(strings.TrimSpace(got["captcha"]), Captcha) {
				break
			}
			q.Error = core.WrongAnswer
		}
		got, err := c.Ask(ctx, core.Question{Text: "Which accounts do you want to see?", Fields: []core.Field{{
			ID: "kind", Type: core.Choice, Label: "Accounts",
			Options: []core.Option{{Value: "personal", Label: "Personal"}, {Value: "business", Label: "Business"}},
		}}})
		if err != nil {
			return core.Result{}, err
		}
		if kind = got["kind"]; kind != "personal" && kind != "business" {
			return core.Result{}, core.ErrUnsupported
		}
		c.Save([]byte(kind))
	}
	return accounts(c, kind), nil
}

func oauth(ctx context.Context, c *core.Call) (core.Result, error) {
	if c.State == nil {
		link := "https://login.fakebank.example/authorize?" + url.Values{
			"client_id": {"econumo"}, "redirect_uri": {c.Request.CallbackURL}, "response_type": {"code"}, "state": {rand.Text()},
		}.Encode()
		got, err := c.Ask(ctx, core.Question{
			Text: "Sign in on Fake Bank's page. It does not exist, so paste the return address with code=demo and the same state.",
			Link: &core.Link{URL: link, Returns: true},
		})
		if err != nil {
			return core.Result{}, err
		}
		back, err := url.Parse(got["callback_url"]) // core has compared the state
		if err != nil || back.Query().Get("code") != "demo" {
			return core.Result{}, core.ErrSignInAgain
		}
		c.Save(signedIn)
	}
	return accounts(c, "oauth"), nil
}

func hub(ctx context.Context, c *core.Call) (core.Result, error) {
	if c.State == nil {
		q := core.Question{Text: "Create a token on the site and paste it here. It is " + Token + ".", Fields: []core.Field{{ID: "token", Type: core.Password, Label: "Token"}}}
		for {
			got, err := c.Ask(ctx, q)
			if err != nil {
				return core.Result{}, err
			}
			if strings.TrimSpace(got["token"]) == Token {
				break
			}
			q.Error = core.WrongAnswer
		}
		c.Save(signedIn)
	}
	result := accounts(c, "hub")
	for i := range result.Accounts {
		result.Accounts[i].Org = bankNames()[i]
	}
	return result, nil
}

type troubleState struct {
	Token string
	Syncs int
}

// trouble replaces its token at every sync, is slow at the first one, reports
// problems, and wants a code again at every third.
func (b *Bank) trouble(ctx context.Context, c *core.Call) (core.Result, error) {
	var s troubleState
	if c.State == nil {
		if err := b.signIn(ctx, c); err != nil {
			return core.Result{}, err
		}
	} else if err := json.Unmarshal(c.State, &s); err != nil {
		return core.Result{}, core.ErrSignInAgain
	} else if !c.Request.BalancesOnly && s.Syncs%3 == 2 {
		if err := b.askCode(ctx, c); err != nil {
			return core.Result{}, err
		}
	}
	if !b.spend(s.Token) {
		return core.Result{}, core.ErrSignInAgain
	}
	s.Token = rand.Text()
	if !c.Request.BalancesOnly {
		s.Syncs++
	}
	state, err := json.Marshal(s)
	if err != nil {
		return core.Result{}, err
	}
	c.Save(state)
	result := accounts(c, "trouble")
	if !c.Request.BalancesOnly {
		if s.Syncs == 1 {
			c.Waiting("Fake Bank is slow today.")
			if err := sleep(ctx, b.SlowSync); err != nil {
				return core.Result{}, err
			}
		}
		result.Errors = []string{"Card 1234 could not be read."}
	}
	return result, nil
}

// spend reports whether a token was still good. Tokens from before a restart are.
func (b *Bank) spend(token string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if token == "" {
		return true
	}
	if b.used[token] {
		return false
	}
	remember(b.used, token)
	return true
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

var shops = []string{"Corner Coffee", "Book Store", "Green Grocer", "Night Pharmacy", "City Transport", "Кав'ярня"}

// accounts gives every day the same rows in every answer: they depend only on
// the day and the service.
func accounts(c *core.Call, seed string) core.Result {
	checking := core.Account{ID: seed + "-checking", Name: "Checking", Currency: "EUR", Balance: "1520.37"}
	savings := core.Account{ID: seed + "-savings", Name: "Savings", Currency: "USD", Balance: "9000.00"}
	if c.Request.BalancesOnly {
		return core.Result{Accounts: []core.Account{checking, savings}}
	}
	now := time.Now().UTC()
	// A day more on both sides, as with a real bank. core drops what is outside.
	last := c.Request.End.AddDate(0, 0, 1)
	if last.After(now) {
		last = now
	}
	for day := c.Request.Start.UTC().Truncate(24*time.Hour).AddDate(0, 0, -1); day.Before(last); day = day.AddDate(0, 0, 1) {
		date := day.Format("20060102")
		for n := range 2 {
			h := number(seed, date, n)
			at := day.Add(time.Duration(h%86400) * time.Second)
			if at.After(now) {
				continue
			}
			checking.Transactions = append(checking.Transactions, core.Transaction{
				ID: fmt.Sprintf("%s-%d", date, n), Time: at, Amount: core.Minor(-int64(100+h%9900), 2), Payee: shops[h%uint32(len(shops))], Description: "Card payment",
			})
		}
		if day.Day() == 1 {
			savings.Transactions = append(savings.Transactions, core.Transaction{ID: date + "-interest", Time: day.Add(9 * time.Hour), Amount: "12.50", Description: "Interest"})
		}
	}
	today := now.Truncate(24 * time.Hour)
	checking.Transactions = append(checking.Transactions, core.Transaction{
		ID: "hold-" + today.Format("20060102"), Pending: true, Time: today, Amount: "-12.00", Payee: "Fuel Station",
	})
	return core.Result{Accounts: []core.Account{checking, savings}}
}

func number(seed, date string, n int) uint32 {
	h := fnv.New32a()
	fmt.Fprint(h, seed, date, n)
	return h.Sum32()
}

var bankNames = sync.OnceValue(func() []string {
	first := []string{"Lakeside", "Hilltop", "Riverside", "Harbour", "Old Mill", "Northern", "Prairie", "Maple", "Granite", "Sunrise"}
	kind := []string{"Bank", "Credit Union", "Savings", "Trust", "Federal"}
	names := make([]string, 0, 5000)
	for i := range 100 {
		for _, f := range first {
			for _, k := range kind {
				name := f + " " + k
				if i > 0 {
					name = fmt.Sprintf("%s %d", name, i+1)
				}
				names = append(names, name)
			}
		}
	}
	return names
})

func search(_ context.Context, query string) ([]core.Bank, error) {
	var out []core.Bank
	for _, name := range bankNames() {
		if strings.Contains(strings.ToLower(name), strings.ToLower(query)) {
			out = append(out, core.Bank{Name: name})
		}
	}
	return out, nil
}

// glyphs draws the captcha, five rows of three dots per character.
var glyphs = map[rune]string{
	'7': "###..#.#..#..#.", 'K': "#.##.###.#.##.#", '2': "##...#.#.#..###", 'M': "#.#####.##.##.#",
}

var captchaImage = sync.OnceValue(func() string {
	const dot = 12
	img := image.NewGray(image.Rect(0, 0, (len(Captcha)*4+1)*dot, 7*dot))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	for i, char := range Captcha {
		for j, mark := range glyphs[char] {
			if mark != '#' {
				continue
			}
			x, y := (1+i*4+j%3)*dot, (1+j/3)*dot
			for dy := range dot {
				for dx := range dot {
					img.SetGray(x+dx, y+dy, color.Gray{Y: 0x30})
				}
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
})
