package core

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the container image has no time zones
	"unicode/utf8"
)

const (
	searchWithin = 4500 * time.Millisecond // the protocol allows 5 s
	maxBanks     = 50
)

type Config struct {
	Secret string   // BRIDGE_SECRET
	Keys   []string // BRIDGE_KEY: the first encrypts, all of them open
	Logger *slog.Logger
}

type bridge struct {
	secret   []byte
	keys     []string
	answers  answerKeys
	services map[string]Service
	list     []byte
	sessions *sessions
	log      *slog.Logger
}

// Version is set by the build, for the log:
// -ldflags "-X github.com/econumo/bridge-kit/core.Version=v1.0.0".
var Version = "dev"

// listenAddress is every address of the machine unless HOST names one: a
// container is reached from outside, a service next to Econumo is not.
func listenAddress(get func(string) string) string {
	return net.JoinHostPort(get("HOST"), cmp.Or(get("PORT"), "8192"))
}

// Serve runs a bridge until SIGTERM. It reads BRIDGE_SECRET, BRIDGE_KEY, HOST and PORT.
func Serve(services ...Service) {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	handler, err := NewHandler(Config{
		Secret: os.Getenv("BRIDGE_SECRET"),
		Keys:   strings.Split(os.Getenv("BRIDGE_KEY"), ","),
		Logger: logger,
	}, services...)
	if err != nil {
		logger.Error(err.Error())
		os.Exit(1)
	}
	server := &http.Server{
		Addr:              listenAddress(os.Getenv),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		// Go writes parts of broken requests here.
		ErrorLog: log.New(discard{}, "", 0),
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	listener, err := net.Listen("tcp", server.Addr)
	if err == nil {
		logger.Info("bridge started", "version", Version, "address", server.Addr, "services", len(services))
		err = serve(ctx, server, listener)
	}
	if err != nil {
		logger.Error("bridge stopped", "error", err)
		os.Exit(1)
	}
}

// serve lets open requests finish: one may carry a token the bank has just replaced.
func serve(ctx context.Context, server *http.Server, listener net.Listener) error {
	var stopped error
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		short, cancel := context.WithTimeout(context.Background(), answerWithin+3*time.Second)
		defer cancel()
		stopped = server.Shutdown(short)
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-drained
	return stopped
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// NewHandler is Serve without the environment and the listener, for tests.
func NewHandler(cfg Config, services ...Service) (http.Handler, error) {
	for _, key := range cfg.Keys {
		if len(cfg.Secret) < 32 || len(key) < 32 || key == cfg.Secret {
			return nil, errors.New("BRIDGE_SECRET and BRIDGE_KEY need at least 32 characters each and must differ")
		}
	}
	if len(cfg.Keys) == 0 {
		return nil, errors.New("BRIDGE_KEY is missing")
	}
	keys, err := newAnswerKeys(cfg.Keys)
	if err != nil {
		return nil, err
	}
	b := &bridge{
		secret: []byte("Bearer " + cfg.Secret), keys: cfg.Keys, answers: keys, services: map[string]Service{},
		sessions: &sessions{all: map[sessionKey]*session{}}, log: cfg.Logger,
	}
	if b.log == nil {
		b.log = slog.New(slog.DiscardHandler)
	}
	if b.list, err = serviceList(keys.public(), services); err != nil {
		return nil, err
	}
	for _, s := range services {
		if s.roots, err = rootPool(s.Roots); err != nil {
			return nil, err
		}
		b.services[s.ID] = s
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/services", b.getServices)
	mux.HandleFunc("GET /v1/banks", b.getBanks)
	mux.HandleFunc("POST /v1/accounts", b.postAccounts)
	mux.HandleFunc("POST /v1/disconnect", b.postDisconnect)
	return b.guard(mux), nil
}

type wireService struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Aliases    []string `json:"aliases,omitempty"`
	Countries  []string `json:"countries,omitempty"`
	Logo       string   `json:"logo,omitempty"`
	Background bool     `json:"background"`
	MaxDays    int      `json:"max_days,omitempty"`
	Banks      []string `json:"banks,omitempty"`
	BankSearch bool     `json:"bank_search,omitempty"`
	BanksURL   string   `json:"banks_url,omitempty"`
	SignupURL  string   `json:"signup_url,omitempty"`
}

func serviceList(answerKey string, services []Service) ([]byte, error) {
	list := []wireService{}
	seen := map[string]bool{}
	for _, s := range services {
		switch {
		case !serviceID.MatchString(s.ID) || seen[s.ID]:
			return nil, fmt.Errorf("service %q: the id is not valid or not unique", s.ID)
		case s.Name == "" || !short(s.Name, maxTitle):
			return nil, fmt.Errorf("service %q: name", s.ID)
		case s.Run == nil:
			return nil, fmt.Errorf("service %q: no Run", s.ID)
		case s.Logo != "" && !isPicture(s.Logo, maxLogo):
			return nil, fmt.Errorf("service %q: logo", s.ID)
		case len(s.Banks) > 20000:
			return nil, fmt.Errorf("service %q: banks", s.ID)
		case s.BanksURL != "" && !isHTTPS(s.BanksURL), s.SignupURL != "" && !isHTTPS(s.SignupURL):
			return nil, fmt.Errorf("service %q: addresses must be https", s.ID)
		}
		seen[s.ID] = true
		list = append(list, wireService{
			ID: s.ID, Name: s.Name, Aliases: s.Aliases, Countries: s.Countries, Logo: s.Logo, Background: s.Background, MaxDays: s.MaxDays,
			Banks: s.Banks, BankSearch: s.SearchBanks != nil, BanksURL: s.BanksURL, SignupURL: s.SignupURL,
		})
	}
	body, err := json.Marshal(map[string]any{"answer_key": answerKey, "services": list})
	if err == nil && len(body) > maxServices {
		err = errors.New("the list of services is too long")
	}
	return body, err
}

func (b *bridge) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), b.secret) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (b *bridge) getServices(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(b.list) }

func (b *bridge) getBanks(w http.ResponseWriter, r *http.Request) {
	banks := b.searchBanks(r.Context(), r.URL.Query().Get("service"), r.URL.Query().Get("query"))
	_ = json.NewEncoder(w).Encode(map[string]any{"banks": banks})
}

func (b *bridge) searchBanks(ctx context.Context, service, query string) []Bank {
	search := b.services[service].SearchBanks
	if n := utf8.RuneCountInString(query); search == nil || n < 3 || n > 100 || !utf8.ValidString(query) {
		return []Bank{}
	}
	ctx, cancel := context.WithTimeout(ctx, searchWithin)
	defer cancel()
	found := make(chan []Bank, 1)
	go func() {
		banks, err := []Bank(nil), error(nil)
		defer func() {
			if p := recover(); p != nil {
				err = panicked{p}
			}
			if err != nil {
				b.log.Warn("bank search failed", "service", service, "type", errorTypes(err))
				banks = nil
			}
			found <- banks
		}()
		banks, err = search(ctx, query)
	}()
	out := []Bank{}
	select {
	case <-ctx.Done():
	case banks := <-found:
		for _, bank := range banks {
			if bank.Name == "" || len(out) == maxBanks {
				continue
			}
			if bank.Logo != "" && !isPicture(bank.Logo, maxLogo) {
				bank.Logo = ""
			}
			out = append(out, bank)
		}
	}
	return out
}

func (b *bridge) postAccounts(w http.ResponseWriter, r *http.Request) {
	var req wireRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest)).Decode(&req) != nil || !req.valid() {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var body []byte
	if req.Cancel {
		if s := b.sessions.get(req.key()); s != nil {
			b.sessions.end(s)
		}
		body = []byte("{}")
	} else {
		body, _ = json.Marshal(b.handle(r.Context(), &req))
	}
	_, _ = w.Write(body)
}

func (r *wireRequest) key() sessionKey { return sessionKey{r.Service, r.ConnectionID, r.Session} }

func (b *bridge) handle(ctx context.Context, r *wireRequest) answer {
	service, ok := b.services[r.Service]
	if !ok {
		return answer{Error: "unsupported"}
	}
	var state []byte
	var runContext context.Context
	s, isNew, err := b.sessions.join(r.key(), r.Ask == "", func() (*session, error) {
		if r.Connection != "" {
			if state, ok = openConnection(b.keys, r.Connection, r.Service, r.ConnectionID); !ok {
				return nil, ErrSignInAgain
			}
		}
		var stop context.CancelCauseFunc
		runContext, stop = context.WithCancelCause(context.Background())
		created := &session{
			key: r.key(), stop: stop, changed: make(chan struct{}), state: state, told: state != nil,
			seal: func(state []byte) string { return sealConnection(b.keys[0], state, r.Service, r.ConnectionID) },
		}
		if service.Disconnect != nil {
			created.sealed = func(ticket []byte) string { return sealTicket(b.keys[0], ticket, r.Service, r.ConnectionID) }
			created.disconnect = func(ticket []byte) { b.endUntold(service, ticket) }
		}
		return created, nil
	})
	if err != nil {
		if errors.Is(err, errFull) {
			b.log.Warn("too many sessions")
		}
		return errorAnswer(err)
	}
	if isNew {
		request := r.request()
		// A day more, or a change of the clocks would cost the first hour.
		if first := request.End.AddDate(0, 0, -service.MaxDays-1); service.MaxDays > 0 && !r.BalancesOnly && request.Start.Before(first) {
			request.Start = first
		}
		call := &Call{Request: request, State: state, session: s, client: newClient(service.roots, service.Hosts...)}
		go b.run(runContext, service, call)
	} else {
		s.answer(r, b.answers)
	}
	return s.wait(ctx, r)
}

type panicked struct{ value any }

func (panicked) Error() string { return "panic" }

func (b *bridge) run(ctx context.Context, service Service, c *Call) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, longestSession)
	defer cancel()
	result, err := func() (result Result, err error) {
		defer func() {
			if p := recover(); p != nil {
				err = panicked{p}
			}
		}()
		return service.Run(ctx, c)
	}()
	if cause := context.Cause(ctx); cause != nil {
		err = cause
	}
	s := c.session
	var a answer
	if err == nil {
		if a, err = resultAnswer(c.Request, result, time.Now()); err == nil {
			s.mu.Lock()
			state := s.state
			a.Ticket = s.ticket
			s.mu.Unlock()
			a.Connection = s.seal(state)
			if body, _ := json.Marshal(a); len(body) > maxAnswer {
				err = errTooLarge
			}
		}
	}
	outcome := "accounts"
	if err != nil {
		s.mu.Lock()
		a = errorAnswer(err)
		a.Connection, a.Ticket = s.newest, s.ticket
		s.mu.Unlock()
		outcome = a.Error
	}
	attrs := []any{"service", service.ID, "outcome", outcome, "seconds", int(time.Since(start).Seconds())}
	if outcome == "try_later" {
		attrs = append(attrs, "type", errorTypes(err))
	}
	b.log.Info("session finished", attrs...)
	s.finish(a)
	s.stop(errEnded)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ran = true
	s.endUntold()
}

func (b *bridge) postDisconnect(w http.ResponseWriter, r *http.Request) {
	var req wireDisconnect
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*maxTicket)).Decode(&req) != nil || !anyID.MatchString(req.ConnectionID) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	body, _ := json.Marshal(b.disconnect(r.Context(), req))
	_, _ = w.Write(body)
}

func (b *bridge) disconnect(ctx context.Context, r wireDisconnect) answer {
	service := b.services[r.Service]
	ticket, ok := openTicket(b.keys, r.Ticket, r.Service, r.ConnectionID)
	if !ok || service.Disconnect == nil {
		return answer{Error: "unsupported"}
	}
	if !b.endConnection(ctx, service, ticket) {
		return answer{Error: "try_later"}
	}
	return answer{}
}

func (b *bridge) endConnection(ctx context.Context, service Service, ticket []byte) bool {
	ctx, cancel := context.WithTimeout(ctx, answerWithin)
	defer cancel()
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = panicked{p}
			}
		}()
		return service.Disconnect(ctx, newClient(service.roots, service.Hosts...), ticket)
	}()
	if err != nil {
		b.log.Warn("connection not ended", "service", service.ID, "type", errorTypes(err))
		return false
	}
	b.log.Info("connection ended", "service", service.ID)
	return true
}

// endUntold ends a connection Econumo has no ticket for, so nobody else will.
func (b *bridge) endUntold(service Service, ticket []byte) {
	for _, pause := range []time.Duration{0, time.Minute, 10 * time.Minute, time.Hour} {
		time.Sleep(pause)
		if b.endConnection(context.Background(), service, ticket) {
			return
		}
	}
}

func errorAnswer(err error) answer {
	if later, ok := errors.AsType[TryLater](err); ok {
		return answer{Error: "try_later", RetryAfter: int64(later.RetryAfter / time.Second)}
	}
	switch {
	case errors.Is(err, errFull):
		return answer{Error: "try_later", RetryAfter: 60}
	case errors.Is(err, ErrSignInAgain):
		return answer{Error: "sign_in_again"}
	case errors.Is(err, ErrNeedsUser):
		return answer{Error: "needs_user"}
	case errors.Is(err, ErrUnsupported):
		return answer{Error: "unsupported"}
	}
	return answer{Error: "try_later"}
}

// errorTypes names an error without its text, which may hold a user's data.
// Errors made here have fixed texts.
func errorTypes(err error) string {
	if m, ok := errors.AsType[mistake](err); ok {
		return m.Error()
	}
	for _, own := range []error{errTooLarge, errEnded, errHost, errAddress, context.DeadlineExceeded} {
		if errors.Is(err, own) {
			return own.Error()
		}
	}
	var types []string
	for ; err != nil && len(types) < 5; err = errors.Unwrap(err) {
		if p, ok := err.(panicked); ok {
			return fmt.Sprintf("panic(%T)", p.value)
		}
		types = append(types, fmt.Sprintf("%T", err))
	}
	return strings.Join(types, " > ")
}
