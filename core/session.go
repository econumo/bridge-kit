package core

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"sync"
	"time"
)

const (
	answerWithin   = 25 * time.Second // the protocol allows 30
	idleTime       = 10 * time.Minute
	resultTime     = 5 * time.Minute
	longestSession = 30 * time.Minute
	maxSessions    = 200
	afterSave      = 200 * time.Millisecond // Run often ends right after Save
	maxPerUser     = 3
	maxWrong       = 5
	maxResends     = 3
	stillWorking   = "The bank is still working."
)

type sessionKey struct{ service, connectionID, session string }

type openQuestion struct {
	id       string
	question Question
	state    string // expected in the returned address
	answers  chan map[string]string
}

// session is one sign-in or sync. Its Run goes on between Econumo's requests.
type session struct {
	key    sessionKey
	seal   func(state []byte) string
	sealed func(ticket []byte) string // nil for a service that cannot use one
	// disconnect tries for a while to end a connection at the bank
	disconnect func(ticket []byte)
	stop       context.CancelCauseFunc
	number     uint64 // rises with every session
	mu         sync.Mutex
	changed    chan struct{} // closed and replaced whenever something changes
	open       *openQuestion
	waitID     string
	waitText   string
	waitLink   *Link
	state      []byte
	newest     string // the connection Econumo should have; empty while it is unchanged
	ticket     string // sealed, sent with every answer from the first Save on
	end        func() // ends at the bank what ticket stands for; nil without a ticket
	told       bool   // Econumo has a ticket of this connection
	ran        bool   // Run has returned
	over       bool   // nobody can ask for the answer any more
	final      *answer
	timer      *time.Timer
	wrong      int
	resends    int
}

func (s *session) notify() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *session) save(state []byte) {
	sealed := s.seal(state)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(sealed) > maxConnection {
		s.stop(errTooLarge)
		return
	}
	s.state = append([]byte{}, state...)
	s.newest = sealed
	s.notify()
}

func (s *session) keepTicket(data []byte) {
	if s.sealed == nil {
		s.stop(mistake("a ticket needs Service.Disconnect"))
		return
	}
	sealed := s.sealed(data)
	if len(sealed) > maxTicket {
		s.stop(errTooLarge)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ticket = sealed
	data = append([]byte{}, data...)
	s.end = func() { s.disconnect(data) }
}

// endUntold ends a sign-in that Econumo never heard of: the user closed the
// dialog, or did not come back. It needs s.mu.
func (s *session) endUntold() {
	if s.ran && s.over && !s.told && s.end != nil {
		go s.end()
		s.end = nil
	}
}

func (s *session) waiting(text string, page *Link) {
	if page != nil && !isHTTPS(page.URL) {
		s.stop(mistake("invalid question: link"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waitID, s.waitText, s.waitLink = rand.Text(), text, page
	s.notify()
}

func (s *session) ask(ctx context.Context, q Question, interactive bool) (map[string]string, error) {
	if !interactive {
		return nil, ErrNeedsUser
	}
	state, err := checkQuestion(q)
	if err != nil {
		return nil, err
	}
	open := &openQuestion{id: rand.Text(), question: q, state: state, answers: make(chan map[string]string, 1)}
	s.mu.Lock()
	if q.Error == WrongAnswer {
		s.wrong++
	}
	if s.wrong >= maxWrong {
		s.mu.Unlock()
		return nil, TryLater{}
	}
	s.open = open
	s.notify()
	s.mu.Unlock()

	select {
	case <-ctx.Done():
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.open == open { // Run may go on after a time limit of its own
			s.open = nil
			s.notify()
		}
		return nil, context.Cause(ctx)
	case answers := <-open.answers:
		if answers["resend"] != "" {
			if s.resends++; s.resends > maxResends { // only Run's goroutine touches it
				return nil, TryLater{}
			}
		}
		return answers, nil
	}
}

// answer takes the answers of a request, if they are for the open question.
func (s *session) answer(r *wireRequest, keys answerKeys) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil || s.open.id != r.Ask || !r.answered() {
		return
	}
	given, ok := keys.open(r)
	if !ok {
		// Readable answers, or ones sealed to an old key: the same question
		// again. Nothing the user typed was wrong.
		s.open.id = rand.Text()
		s.open.question.Error = ""
		return
	}
	answers := s.open.question.pick(given)
	if s.open.state != "" && answers["resend"] == "" {
		returned, err := url.Parse(answers["callback_url"])
		if err != nil || returned.Query().Get("state") != s.open.state {
			return // not the answer to this question: it stays open
		}
	}
	open := s.open
	s.open, s.waitID, s.waitText, s.waitLink = nil, "", "", nil
	open.answers <- answers
}

// wait returns what to tell Econumo now, within the time a request may take.
func (s *session) wait(ctx context.Context, r *wireRequest) answer {
	timeout := time.NewTimer(answerWithin)
	defer timeout.Stop()
	var saved <-chan time.Time
	for expired := false; ; {
		s.mu.Lock()
		changed := s.changed
		a := answer{Connection: s.newest}
		if s.state != nil { // without a connection Econumo would end it at once
			a.Ticket = s.ticket
		}
		tell := func(a answer) answer {
			s.told = s.told || a.Ticket != ""
			s.mu.Unlock()
			return a
		}
		switch {
		case s.final != nil:
			return tell(*s.final)
		case s.open != nil:
			a.Ask = s.open.question.wire(s.open.id)
			return tell(a)
		case expired, s.waitID != "" && s.waitID != r.Ask:
			if s.waitID == "" {
				s.waitID, s.waitText = rand.Text(), stillWorking
			}
			a.Ask = &wireQuestion{ID: s.waitID, Text: s.waitText, Link: s.waitLink}
			return tell(a)
		case saved == nil && s.newest != "" && s.newest != r.Connection:
			saved = time.After(afterSave)
		}
		s.mu.Unlock()
		select {
		case <-changed:
		case <-saved:
			expired = true
		case <-timeout.C:
			expired = true
		case <-ctx.Done():
			return answer{Error: "try_later"}
		}
	}
}

type sessions struct {
	mu   sync.Mutex
	all  map[sessionKey]*session
	last uint64
}

var errFull = errors.New("too many sessions")

func (m *sessions) get(key sessionKey) *session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.all[key]
}

// join returns the session of a request, and whether it is new. Looking for it
// and creating it are one step: a request with an "ask" must never start a
// sign-in because its session ended a moment ago.
func (m *sessions) join(key sessionKey, mayCreate bool, create func() (*session, error)) (s *session, isNew bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.all[key]; s != nil {
		s.touch()
		return s, false, nil
	}
	if !mayCreate {
		return nil, false, TryLater{}
	}
	if s, err = create(); err != nil {
		return nil, false, err
	}
	var oldest *session
	same := 0
	for k, other := range m.all {
		if k.service == key.service && k.connectionID == key.connectionID {
			same++
			if oldest == nil || other.number < oldest.number {
				oldest = other
			}
		}
	}
	if same >= maxPerUser {
		m.drop(oldest)
	}
	if len(m.all) >= maxSessions {
		s.stop(errEnded)
		return nil, false, errFull
	}
	m.last++
	s.number = m.last
	s.timer = time.AfterFunc(idleTime, func() { m.end(s) })
	m.all[key] = s
	return s, true, nil
}

// touch puts off the end of an unfinished session.
func (s *session) touch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.final == nil {
		s.timer.Reset(idleTime)
	}
}

func (s *session) finish(a answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.final != nil {
		return
	}
	s.open = nil
	s.final = &a
	s.timer.Reset(resultTime)
	s.notify()
}

func (m *sessions) end(s *session) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drop(s)
}

// drop needs m.mu. A request that still waits gets "try later" from finish.
func (m *sessions) drop(s *session) {
	if m.all[s.key] == s {
		delete(m.all, s.key)
	}
	s.mu.Lock()
	newest, ticket := s.newest, s.ticket // the bank may have replaced a token a moment ago
	s.over = true
	s.endUntold()
	s.mu.Unlock()
	s.finish(answer{Error: "try_later", Connection: newest, Ticket: ticket})
	s.timer.Stop()
	s.stop(errEnded)
}
