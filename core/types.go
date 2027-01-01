// Package core does the protocol work of an Econumo bridge, so that a provider
// is one plain function that asks questions and returns accounts.
//
// The protocol is described in the Econumo repository, docs/econumo-bridges.md.
// Nothing here is required: a bridge may be written without this package.
package core

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Service is one way to connect: a bank, or an intermediary that reaches many.
type Service struct {
	ID        string
	Name      string
	Logo      string // PNG or JPEG data URL, up to 32 KiB
	Aliases   []string
	Countries []string

	// An intermediary lists its banks, or searches them, or lists the popular ones and searches the rest.
	Banks       []string
	SearchBanks func(ctx context.Context, query string) ([]Bank, error)
	BanksURL    string
	SignupURL   string

	Background bool // a sync normally runs without the user
	MaxDays    int  // the longest history; core cuts a longer request to it

	// Hosts are the only hosts Call.HTTP reaches: exact names, or "*.bank.example".
	// Only port 443, unless the host names another: "api.bank.example:8443".
	Hosts []string

	// Roots are certificates (PEM) that Call.HTTP trusts for these Hosts besides the
	// public ones, for a bank whose certificate browsers do not know.
	Roots []byte

	roots *x509.CertPool

	// Run signs in if it has to and reads the bank. It runs once per session,
	// however often Econumo repeats a request, and ctx ends with the session.
	Run func(ctx context.Context, c *Call) (Result, error)

	// Disconnect ends a connection at the bank. Only a service whose Run calls
	// Ticket needs it. It gets what Ticket kept, some time after the user signed
	// out, and nobody is there. Return nil once the connection is over, also when
	// it was gone before; after an error Econumo tries again.
	Disconnect func(ctx context.Context, client *http.Client, ticket []byte) error
}

type Bank struct {
	Name string `json:"name"`
	Logo string `json:"logo,omitempty"`
}

// Request is what the user wants. Start and End are zero with BalancesOnly.
type Request struct {
	BalancesOnly bool
	Start        time.Time
	End          time.Time // exclusive
	Interactive  bool      // the user is there to answer questions
	Language     string
	Timezone     *time.Location
	CallbackURL  string
}

type Result struct {
	Accounts []Account
	// Errors says what could not be read, one short sentence each. Econumo then
	// keeps the holds it no longer sees.
	Errors []string
}

type Account struct {
	ID       string
	Name     string
	Currency string
	Balance  string // booked, without the holds
	Org      string // the bank, when the service reaches several
	// Transactions may cover more than the requested dates: core drops the rest.
	Transactions []Transaction
}

type Transaction struct {
	ID          string
	Amount      string    // signed, such as "-4.50"; see Minor
	Time        time.Time // when it was booked, or, for a hold, made (may be zero)
	Pending     bool
	Payee       string
	Description string
}

// Minor writes an amount given in cents or similar: Minor(-450, 2) is "-4.50".
func Minor(units int64, digits int) string {
	text := strconv.FormatInt(units, 10)
	sign := ""
	if strings.HasPrefix(text, "-") {
		sign, text = "-", text[1:]
	}
	if digits <= 0 {
		return sign + text
	}
	if missing := digits + 1 - len(text); missing > 0 {
		text = strings.Repeat("0", missing) + text
	}
	return sign + text[:len(text)-digits] + "." + text[len(text)-digits:]
}

// Question is shown to the user by Econumo as plain text. It has exactly one of
// Fields, OK and a Link that returns; a Link that does not return may go with
// the other two.
type Question struct {
	Title  string
	Text   string
	Error  string // WrongAnswer or CodeExpired, when you ask again
	Fields []Field
	Image  string // PNG or JPEG data URL, up to 512 KiB
	Link   *Link
	OK     bool // a message with an OK button
	Resend bool // adds "Send the code again", answered with {"resend": "1"}
}

const (
	WrongAnswer = "wrong_answer"
	CodeExpired = "code_expired"
)

type Field struct {
	ID      string   `json:"id"`
	Type    string   `json:"type"` // Text, Password, Code, Choice or Date
	Label   string   `json:"label"`
	Hint    string   `json:"hint,omitempty"`
	Options []Option `json:"options,omitempty"`
}

const (
	Text     = "text"
	Password = "password"
	Code     = "code"
	Choice   = "choice"
	Date     = "date"
)

type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Link is a page of the bank. With Returns the bank sends the user back to
// Request.CallbackURL, and the answer "callback_url" is that whole address. URL
// must then carry a new random state (crypto/rand.Text); core compares it.
type Link struct {
	URL     string `json:"url"`
	Returns bool   `json:"returns,omitempty"`
}

// TryLater is an error for a bank that wants to be left alone for a while.
type TryLater struct{ RetryAfter time.Duration }

func (TryLater) Error() string { return "try later" }

// Any other error is told to the user as "try later". Its text goes nowhere;
// only its Go type is logged.
var (
	ErrSignInAgain = errors.New("sign in again")     // the bank no longer accepts the state
	ErrNeedsUser   = errors.New("needs the user")    // not interactive, but the bank wants the user
	ErrUnsupported = errors.New("cannot be used")    // this bank or account
	errTooLarge    = errors.New("limit exceeded")    // state or answer
	errEnded       = errors.New("the session ended") // cancelled, idle or too long
)

// mistake is made by the provider's author. Its text is fixed, so it is logged.
type mistake string

func (m mistake) Error() string { return string(m) }

// Call is one connect or one sync.
type Call struct {
	Request Request
	// State is what the last Save kept, and nil when the user connects.
	State []byte

	session *session
	client  *http.Client
}

// HTTP reaches only the service's Hosts, over https, and never repeats a request.
func (c *Call) HTTP() *http.Client { return c.client }

// Save replaces the state for next time: a token, cookies, a device id. Econumo
// gets it at once, so call it as soon as the bank has replaced a token, before
// anything that takes time.
func (c *Call) Save(state []byte) { c.session.save(state) }

// Ticket keeps what Service.Disconnect needs to end this connection at the bank.
// Call it right before the Save of the sign-in, so that both go out together,
// and in every later Run too: a ticket sealed with an old BRIDGE_KEY is replaced
// by that. Up to 10 KiB. When the user leaves before Econumo has the ticket,
// core ends the connection itself.
func (c *Call) Ticket(data []byte) { c.session.keepTicket(data) }

// Ask shows a question and waits for the answers, keyed by field id. They are
// exactly what the user typed, and may be empty.
//
// When nobody is there it returns ErrNeedsUser. That is too late for a bank that
// has already sent a code: check Request.Interactive before the bank request
// that sends one.
func (c *Call) Ask(ctx context.Context, q Question) (map[string]string, error) {
	return c.session.ask(ctx, q, c.Request.Interactive)
}

// Waiting shows a text while Run goes on: "Approve the sign-in in the app".
func (c *Call) Waiting(text string) { c.session.waiting(text, nil) }

// WaitingAt also opens a page of the bank, over https, that does not send the
// user back: Run finds out by itself when they have finished there.
func (c *Call) WaitingAt(text, page string) { c.session.waiting(text, &Link{URL: page}) }
