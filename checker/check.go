package main

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/econumo/bridge-kit/internal/seal"
)

const (
	mostQuestions = 20 // of one sign-in; more is a bridge that goes round in circles

	connectionID = "0197a1c2-7d1e-7c44-9b0a-3f5d2c1b0a99.0"
	otherID      = "0197a1c2-7d1e-7c44-9b0a-3f5d2c1b0a99.1"
)

// run does all checks. An error means that the bridge could not be checked.
func (c *checker) run(logFile string) error {
	services, err := c.services()
	if err != nil {
		return err
	}
	c.secrets(services)
	c.banks(services)
	for _, s := range services {
		c.service(s, services)
	}
	if logFile == "" {
		c.skip("needs --log-file", "G4")
		return nil
	}
	log, err := os.ReadFile(logFile)
	if err != nil {
		return err
	}
	c.log(log)
	return nil
}

func (c *checker) services() ([]service, error) {
	status, raw, err := c.send("GET", "/v1/services", c.bearer(), nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("GET /v1/services: status %d. Is BRIDGE_SECRET the bridge's?", status)
	}
	c.check("G3", len(raw) < 4<<20, "/v1/services is too large")
	var list struct {
		AnswerKey string    `json:"answer_key"`
		Services  []service `json:"services"`
	}
	if json.Unmarshal(raw, &list) != nil || len(list.Services) == 0 {
		return nil, fmt.Errorf("GET /v1/services: no services in the answer")
	}
	if list.AnswerKey == "" {
		c.skip("the bridge has no answer_key", "E1", "E2", "E3")
	} else if c.key, err = seal.Key(list.AnswerKey); err != nil {
		return nil, fmt.Errorf("answer_key is not a base64url X25519 public key")
	}
	seen := map[string]bool{}
	for i, s := range list.Services {
		if !c.check("S1", validService.MatchString(s.ID), "service %d: the id is not valid", i+1) {
			return nil, fmt.Errorf("cannot go on with a service id that is not valid")
		}
		c.check("S1", !seen[s.ID], "%s is there twice", s.ID)
		seen[s.ID] = true
		c.check("format", s.Name != "" && short(s.Name, 100), "%s: name", s.ID)
		c.check("format", s.BanksURL == "" || isHTTPS(s.BanksURL), "%s: banks_url is not https", s.ID)
		c.check("format", s.SignupURL == "" || isHTTPS(s.SignupURL), "%s: signup_url is not https", s.ID)
		c.check("format", s.Logo == "" || isPicture(s.Logo, 32<<10), "%s: logo", s.ID)
		c.check("format", len(s.Banks) <= 20000, "%s: more than 20,000 banks", s.ID)
	}
	return list.Services, nil
}

func (c *checker) secrets(services []service) {
	request := c.session(services[0].ID, connectionID, map[string]any{"interactive": false}).request
	for _, authorization := range []string{"", "Bearer ", "Bearer wrong", "Bearer " + c.secret + "x", "Bearer " + c.secret[:len(c.secret)-1], c.secret} {
		for _, r := range []struct {
			method, path string
			body         any
		}{{"GET", "/v1/services", nil}, {"POST", "/v1/accounts", request}} {
			status, raw, err := c.send(r.method, r.path, authorization, r.body)
			c.check("G1", err == nil && status == http.StatusUnauthorized, "%s %s: status %d", r.method, r.path, status)
			c.check("G1", len(raw) < 100 && !bytes.Contains(raw, []byte("services")), "%s %s: the 401 says too much", r.method, r.path)
		}
	}
}

func (c *checker) banks(services []service) {
	for _, s := range services {
		if !s.BankSearch {
			continue
		}
		for _, query := range []string{"ban", "zzzzzz", "Банк №1 & co"} {
			start := time.Now()
			status, raw, err := c.send("GET", "/v1/banks?"+url.Values{"service": {s.ID}, "query": {query}}.Encode(), c.bearer(), nil)
			var found struct{ Banks []struct{ Name string } }
			ok := err == nil && status == http.StatusOK && json.Unmarshal(raw, &found) == nil && found.Banks != nil
			c.check("S3", ok, "%s: no list of banks", s.ID)
			c.check("S3", len(found.Banks) <= 50, "%s: %d banks", s.ID, len(found.Banks))
			c.check("S3", time.Since(start) <= 5*time.Second, "%s: slower than 5 seconds", s.ID)
			for _, bank := range found.Banks {
				c.check("S3", bank.Name != "", "%s: a bank without a name", s.ID)
			}
		}
	}
}

func (c *checker) service(s service, all []service) {
	c.absent(s)
	if c.noSessions {
		c.skip("--no-sessions", "N1", "N2", "N3", "N4", "N6", "N7", "N8", "N9")
	} else {
		c.sessions(s)
	}
	answers, ok := c.answers[s.ID]
	if !ok {
		c.skip("needs --answers", "sign-in", "A1", "A2", "A3", "A4", "A5", "A6", "C1", "C2", "C3", "C4", "G5", "Q2", "N3", "N6", "D1", "D2", "D3")
		return
	}
	for _, value := range answers {
		if len(value) >= 6 {
			c.private[value] = true
		}
	}
	connect := c.session(s.ID, connectionID, map[string]any{"checker_does_not_know": map[string]any{"a": 1}})
	a, err := connect.signIn(answers)
	if err != nil {
		connect.cancel()
		return
	}
	if !c.check("sign-in", a.Accounts != nil, "%s: ended with %q", s.ID, a.Error) {
		return
	}
	c.check("G2", true, "")
	if slices.ContainsFunc(connect.typed, func(v string) bool { return strings.ContainsAny(v, ` "\`) || strings.HasPrefix(v, "0") }) {
		c.check("Q2", true, "")
	} else {
		c.skip("needs an answer with a space, a quote or a zero in front", "Q2")
	}
	if !c.check("format", a.Connection != "", "%s: accounts came without a connection", s.ID) {
		return
	}
	connection := connect.request["connection"].(string)
	c.connection(s, all, connection)
	connection = c.syncs(s, connection, answers, a)
	c.disconnect(s, all, connection)
}

// disconnect comes last: it ends the connection.
func (c *checker) disconnect(s service, all []service, connection string) {
	ticket := c.tickets[s.ID]
	if ticket == "" {
		c.skip("needs a service that sends disconnect_ticket", "D1", "D2", "D3")
		return
	}
	send := func(service, id, ticket, authorization string) (int, string) {
		status, raw, err := c.send("POST", "/v1/disconnect", authorization, map[string]any{"service": service, "connection_id": id, "ticket": ticket})
		if err != nil {
			return 0, ""
		}
		return status, strings.TrimSpace(string(raw))
	}
	status, _ := send(s.ID, connectionID, ticket, "Bearer wrong")
	c.check("G1", status == http.StatusUnauthorized, "POST /v1/disconnect: status %d", status)

	another := cmp.Or(otherService(s, all), "unknown")
	for _, try := range []struct{ what, service, id, ticket string }{
		{"a ticket of another connection_id", s.ID, otherID, ticket},
		{"a ticket of another service", another, connectionID, ticket},
		{"a changed ticket", s.ID, connectionID, changed(ticket)},
		{"a connection", s.ID, connectionID, connection},
	} {
		status, body := send(try.service, try.id, try.ticket, c.bearer())
		var a struct{ Error string }
		ok := status == http.StatusOK && json.Unmarshal([]byte(body), &a) == nil && a.Error == "unsupported"
		c.check("D2", ok, "%s: %s in place of the ticket did not get unsupported", s.ID, try.what)
	}
	try := func(connection string) string {
		v := c.session(s.ID, connectionID, map[string]any{"connection": connection, "interactive": false})
		defer v.cancel()
		a, err := v.send()
		if err == nil {
			a, err = v.settle(a)
		}
		if err != nil {
			return ""
		}
		return a.Error
	}
	c.check("D2", try(ticket) == "sign_in_again", "%s: a ticket in place of the connection did not get sign_in_again", s.ID)
	c.check("D2", try(connection) != "sign_in_again", "%s: tickets that do not open have ended the connection", s.ID)

	for _, when := range []string{"", " the second time"} {
		status, body := send(s.ID, connectionID, ticket, c.bearer())
		c.check("D1", status == http.StatusOK && body == "{}", "%s: a ticket did not get {}%s", s.ID, when)
	}
}

func otherService(s service, all []service) string {
	for _, other := range all {
		if other.ID != s.ID {
			return other.ID
		}
	}
	return ""
}

// changed replaces one character in the middle.
func changed(sealed string) string {
	middle := len(sealed) / 2
	other := "A"
	if sealed[middle] == 'A' {
		other = "B"
	}
	return sealed[:middle] + other + sealed[middle+1:]
}

// absent checks that nobody is asked when nobody is there.
func (c *checker) absent(s service) {
	v := c.session(s.ID, connectionID, map[string]any{"interactive": false})
	if a, err := v.send(); err == nil {
		c.check("Q3", a.Error == "needs_user", "%s: without a connection and without the user the answer has to be needs_user", s.ID)
	}
	v.cancel()
}

// sessions checks what can be seen with the first question alone, so that the
// bank has nothing to do.
func (c *checker) sessions(s service) {
	v := c.session(s.ID, connectionID, map[string]any{"ask": "unknown"})
	if a, err := v.send(); err == nil {
		c.check("N4", a.Error == "try_later", "%s: an ask for an unknown session did not get try_later", s.ID)
	}
	v.cancel()

	first := c.session(s.ID, connectionID, nil)
	defer first.cancel()
	a, err := first.send()
	if err != nil || a.Ask == nil || a.Ask.waiting() {
		c.skip("needs a service that starts with a question", "N1", "N2", "N7", "N8", "N9")
		return
	}
	again, err := first.send()
	c.check("N2", err == nil && again.Ask != nil && again.Ask.ID == a.Ask.ID, "%s: the first request again got something else", s.ID)

	other := c.session(s.ID, otherID, map[string]any{"session": first.request["session"]})
	b, err := other.send()
	c.check("N1", err == nil && b.Ask != nil && b.Ask.ID != a.Ask.ID, "%s: a session was open to another connection_id", s.ID)
	other.cancel()
	still, err := first.post(with(first.request, map[string]any{"ask": a.Ask.ID}))
	c.check("N1", err == nil && still.Ask != nil && still.Ask.ID == a.Ask.ID, "%s: another connection_id ended the session", s.ID)

	c.unreadable(s, first, a.Ask)

	status, raw, err := c.send("POST", "/v1/accounts", c.bearer(), map[string]any{
		"service": s.ID, "connection_id": connectionID, "session": first.request["session"], "cancel": true,
	})
	c.check("N7", err == nil && status == http.StatusOK && strings.TrimSpace(string(raw)) == "{}", "%s: cancel did not get {}", s.ID)
	c.ended(s, "N7", first, a.Ask.ID, "a cancelled session went on")

	var open []*session
	var oldest string
	for i := range 4 {
		v := c.session(s.ID, connectionID, nil)
		open = append(open, v)
		if a, err := v.send(); err == nil && a.Ask != nil && i == 0 {
			oldest = a.Ask.ID
		}
	}
	c.ended(s, "N8", open[0], oldest, "four sessions were open for one connection_id")
	for _, v := range open {
		v.cancel()
	}
	c.guesses(s)
}

func (c *checker) ended(s service, rule string, v *session, ask, problem string) {
	a, err := v.post(with(v.request, map[string]any{"ask": ask}))
	c.check(rule, err == nil && a.Error == "try_later", "%s: %s", s.ID, problem)
}

// unreadable sends answers the bridge has to refuse. All are empty, so that a
// bridge which takes them has nothing to send to the bank.
func (c *checker) unreadable(s service, v *session, q *question) {
	if c.key == nil {
		return
	}
	empty := map[string]string{}
	for _, f := range q.Fields {
		empty[f.ID] = ""
	}
	if q.Link != nil {
		empty["callback_url"] = ""
	}
	info := func(connectionID, session, ask string) []byte { return seal.Info(s.ID, connectionID, session, ask) }
	own := v.request["session"].(string)
	for _, try := range []struct {
		rule, problem string
		request       func(ask string) (map[string]any, error)
	}{
		{"E1", "readable answers", func(ask string) (map[string]any, error) {
			return with(v.request, map[string]any{"ask": ask, "answers": empty}), nil
		}},
		{"E2", "answers sealed for another question", func(ask string) (map[string]any, error) {
			return v.sealed(ask, empty, info(connectionID, own, "another"))
		}},
		{"E2", "answers sealed for another session", func(ask string) (map[string]any, error) {
			return v.sealed(ask, empty, info(connectionID, "another", ask))
		}},
		{"E2", "answers sealed for another connection_id", func(ask string) (map[string]any, error) {
			return v.sealed(ask, empty, info(otherID, own, ask))
		}},
		{"E3", "answers that are no encryption at all", func(ask string) (map[string]any, error) {
			return with(v.request, map[string]any{"ask": ask, "answers_sealed": strings.Repeat("A", 400)}), nil
		}},
	} {
		request, err := try.request(q.ID)
		if err != nil {
			c.check("format", false, "answers could not be sealed")
			return
		}
		a, err := v.post(request)
		same := err == nil && a.Ask != nil && a.Ask.Error == "" && a.Ask.texts() == q.texts()
		if !c.check(try.rule, same, "%s: %s did not get the same question without an error", s.ID, try.problem) {
			return
		}
		c.check("E3", a.Ask.ID != q.ID, "%s: after %s the question kept its id", s.ID, try.problem)
		q = a.Ask
	}
}

// guesses types five wrong answers. A real bank might lock the account.
func (c *checker) guesses(s service) {
	if !c.wrongAnswers {
		c.skip("needs --wrong-answers", "N9")
		return
	}
	v := c.session(s.ID, connectionID, nil)
	defer v.cancel()
	a, err := v.send()
	wrong := 0
	// Some replies may be accepted, such as a login that is asked for alone.
	for range 10 {
		if err != nil || a.Ask == nil || len(a.Ask.Fields) == 0 || a.Ask.Link != nil || wrong == 5 {
			break
		}
		typed := map[string]string{}
		for _, f := range a.Ask.Fields {
			typed[f.ID] = "checker-wrong"
		}
		if a, err = v.reply(a.Ask, typed); a.Error != "" || (a.Ask != nil && a.Ask.Error == "wrong_answer") {
			wrong++
		}
	}
	if err == nil && a.Error == "" && wrong < 5 {
		c.skip("needs a service that starts with fields", "N9")
		return
	}
	c.check("N9", err == nil && a.Error != "", "%s: a sixth try was possible", s.ID)
}

// signIn answers every question until there are accounts or an error.
func (s *session) signIn(answers map[string]string) (reply, error) {
	a, err := s.send()
	if err == nil {
		a, err = s.settle(a)
	}
	first := true
	for questions := 1; err == nil && a.Ask != nil; questions++ {
		if !s.c.check("sign-in", questions <= mostQuestions, "%s: more than %d questions", s.name, mostQuestions) {
			return a, errStop
		}
		q := a.Ask
		if !s.c.check("sign-in", q.Error == "", "%s: an answer from the file was refused", s.name) {
			return a, errStop
		}
		given := map[string]string{}
		for _, f := range q.Fields {
			value, ok := answers[f.ID]
			if !s.c.check("sign-in", ok, "%s: the file has no answer for the field %q", s.name, f.ID) {
				return a, errStop
			}
			given[f.ID] = value
			if f.Type != "choice" && !strings.Contains(s.shown+q.texts(), value) {
				s.typed = append(s.typed, value)
			}
		}
		if q.Link != nil && q.Link.Returns {
			back, err := s.follow(q, answers["callback_url"])
			if err != nil {
				return a, err
			}
			given["callback_url"] = back
		}
		s.shown += q.texts()
		if a, err = s.reply(q, given); err != nil {
			return a, err
		}
		if first && !s.c.noSessions {
			first = false
			if a.Ask != nil {
				s.repeat("N3", a)
			}
		}
	}
	if err == nil && a.Accounts != nil && s.last != nil && !s.c.noSessions {
		s.repeat("N6", a)
	}
	return a, err
}

// repeat sends the last answers a second time.
func (s *session) repeat(rule string, want reply) {
	got, err := s.post(s.last)
	same := err == nil && got.Error == want.Error && len(got.Accounts) == len(want.Accounts) && (got.Ask == nil) == (want.Ask == nil)
	if same && want.Ask != nil {
		same = got.Ask.ID == want.Ask.ID
	}
	s.c.check(rule, same, "%s: the same answers again got something else", s.name)
}

// follow makes the address the bank would send the user back to, after trying
// one with another state.
func (s *session) follow(q *question, result string) (string, error) {
	link, err := url.Parse(q.Link.URL)
	connected := s.request["connection"] != nil // a device id may be saved before the sign-in
	if !s.c.check("sign-in", err == nil && result != "", "%s: the file has no callback_url", s.name) {
		return "", errStop
	}
	back := callback + "?" + result + "&state="
	forged, err := s.sealed(q.ID, map[string]string{"callback_url": back + strings.Repeat("x", 26)}, nil)
	if err != nil {
		return "", err
	}
	// The question may stay open under its id: a forged address is no answer.
	a, err := s.post(forged)
	if err == nil {
		a, err = s.settle(a)
	}
	if !s.c.check("Q5", err == nil && a.Accounts == nil && (connected || a.Connection == "") && (a.Ask != nil || a.Error != ""), "%s: an address with another state was accepted", s.name) {
		return "", errStop
	}
	if a.Ask == nil {
		return "", errStop // refused for good, which is safe
	}
	if a.Ask.Link != nil {
		*q = *a.Ask
		if link, err = url.Parse(q.Link.URL); err != nil {
			return "", errStop
		}
	}
	return back + url.QueryEscape(link.Query().Get("state")), nil
}

func (c *checker) connection(s service, all []service, connection string) {
	refused := func(rule, problem, service, id, connection string) {
		v := c.session(service, id, map[string]any{"connection": connection, "interactive": false})
		a, err := v.send()
		c.check(rule, err == nil && a.Error == "sign_in_again", "%s: %s did not get sign_in_again", s.ID, problem)
		v.cancel()
	}
	refused("C2", "a connection of another connection_id", s.ID, otherID, connection)
	if other := otherService(s, all); other != "" {
		refused("C2", "a connection of another service", other, connectionID, connection)
	}
	refused("C3", "a changed connection", s.ID, connectionID, changed(connection))
	refused("C3", "a text that is no connection", s.ID, connectionID, "nonsense")
}

// syncs reads a month at once and then in two halves. It returns the newest connection.
func (c *checker) syncs(s service, connection string, answers map[string]string, connected reply) string {
	days := 30
	if s.MaxDays > 0 {
		days = min(days, s.MaxDays)
	}
	kyiv, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		kyiv = time.UTC
	}
	now := c.started.In(kyiv)
	day := func(back int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day()+1-back, 0, 0, 0, 0, kyiv)
	}
	read := func(from, to time.Time, interactive bool) (reply, bool) {
		v := c.session(s.ID, connectionID, map[string]any{
			"connection": connection, "balances_only": false, "start_date": from.Unix(), "end_date": to.Unix(), "interactive": interactive,
		})
		a, err := v.signIn(answers)
		if text, ok := v.request["connection"].(string); ok {
			connection = text
		}
		return a, err == nil
	}
	var parts [3]reply
	for i, r := range [][2]int{{days, 0}, {days, days / 2}, {days / 2, 0}} {
		a, ok := read(day(r[0]), day(r[1]), true)
		if !ok || !c.check("sign-in", a.Accounts != nil, "%s: a sync ended with %q", s.ID, a.Error) {
			return connection
		}
		parts[i] = a
	}
	c.compare(s, connected, parts)
	if s.Background {
		if a, ok := read(day(days), day(0), false); ok {
			c.check("Q3", a.Ask == nil && (a.Accounts != nil || a.Error == "needs_user" || a.Error == "try_later"), "%s: a sync without the user", s.ID)
		}
	}
	return connection
}

// compare looks for ids that changed and rows that are missing.
func (c *checker) compare(s service, connected reply, parts [3]reply) {
	ids := func(a reply) (out []string) {
		for _, x := range a.Accounts {
			out = append(out, x.ID)
		}
		slices.Sort(out)
		return out
	}
	rows := func(withID bool, answers ...reply) (out []string) {
		for _, a := range answers {
			for _, x := range a.Accounts {
				for _, t := range x.Transactions {
					if t.Pending {
						continue
					}
					row := fmt.Sprintf("%d %s %q", t.Posted, t.Amount, t.Payee)
					if withID {
						row += " " + x.ID + " " + t.ID
					}
					out = append(out, row)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	for _, a := range append(parts[:], connected) {
		if len(a.Errors) > 0 {
			return // something may rightly be missing
		}
	}
	for _, part := range parts {
		c.check("A1", slices.Equal(ids(connected), ids(part)), "%s: two answers have different account ids", s.ID)
	}
	if !c.check("A3", slices.Equal(rows(false, parts[0]), rows(false, parts[1:]...)), "%s: one month and its two halves have different transactions", s.ID) {
		return
	}
	c.check("A2", slices.Equal(rows(true, parts[0]), rows(true, parts[1:]...)), "%s: the same transaction had two ids", s.ID)
}

func (s *session) checkQuestion(q *question, interactive bool) {
	c := s.c
	c.check("format", validID.MatchString(q.ID), "%s: the id of a question", s.name)
	c.check("format", q.Text != "" && short(q.Text, 2000) && short(q.Title, 100), "%s: the text or title of a question", s.name)
	c.check("format", q.Error == "" || q.Error == "wrong_answer" || q.Error == "code_expired", "%s: the error of a question", s.name)
	c.check("format", len(q.Fields) <= 8, "%s: more than 8 fields", s.name)
	one := (len(q.Fields) == 0 || !q.OK) && (!q.returns() || (len(q.Fields) == 0 && !q.OK))
	c.check("format", one, "%s: a question with more than one of fields, ok and a returning link", s.name)
	c.check("format", q.Image == "" || isPicture(q.Image, 512<<10), "%s: the image of a question", s.name)
	for _, f := range q.Fields {
		c.check("format", validID.MatchString(f.ID) && f.ID != "resend" && f.ID != "callback_url", "%s: the id of a field", s.name)
		c.check("format", f.Label != "" && short(f.Label, 200) && short(f.Hint, 200), "%s: the label or hint of a field", s.name)
	}
	if !interactive {
		c.check("Q3", q.waiting(), "%s: a question although the user is not there", s.name)
	}
	if q.Link != nil {
		c.check("Q6", isHTTPS(q.Link.URL), "%s: a link is not https", s.name)
		if link, err := url.Parse(q.Link.URL); err == nil && q.Link.Returns {
			state := link.Query().Get("state")
			c.check("Q5", len(state) >= 22, "%s: a returning link needs a state of 128 random bits", s.name)
			// The same question may be seen again; another session has its own.
			key := s.request["session"].(string) + s.request["connection_id"].(string)
			owner, seen := c.states[state]
			c.check("Q5", !seen || owner == key, "%s: two sessions have the same state", s.name)
			c.states[state] = key
		}
	}
	s.checkEcho(q.texts())
}

// checkEcho looks for what the user typed. The value is not printed.
func (s *session) checkEcho(text string) {
	for _, value := range s.typed {
		if len(value) >= 4 {
			s.c.check("G5", !strings.Contains(text, value), "%s: a text shows what the user typed", s.name)
		}
	}
}

var base64Text = regexp.MustCompile(`[A-Za-z0-9+/_-]{8,}`)

// checkSealed looks for what the user typed in the connection, readable or in base64.
func (s *session) checkSealed(connection string) {
	looks := []string{connection}
	for _, part := range base64Text.FindAllString(connection, -1) {
		part = strings.NewReplacer("-", "+", "_", "/").Replace(part)
		if raw, err := base64.RawStdEncoding.DecodeString(part[:len(part)-len(part)%4]); err == nil {
			looks = append(looks, string(raw))
		}
	}
	for _, value := range s.typed {
		quoted, _ := json.Marshal(value)
		for _, look := range looks {
			readable := len(value) >= 4 && (strings.Contains(look, value) || strings.Contains(look, strings.Trim(string(quoted), `"`)))
			s.c.check("C1", !readable, "%s: the connection shows what the user typed", s.name)
		}
	}
}

func clean(id string) bool { return id != "" && id == strings.Join(strings.Fields(id), " ") }

func (s *session) checkAccounts(a reply, request map[string]any) {
	c := s.c
	c.check("format", len(a.Accounts) > 0 || len(a.Errors) > 0, "%s: no accounts and no errors", s.name)
	seen := map[string]bool{}
	for _, x := range a.Accounts {
		c.check("A1", clean(x.ID), "%s: an account id is empty or has spaces at its ends or repeated", s.name)
		c.check("A1", !seen[strings.ToLower(x.ID)], "%s: two account ids are the same ignoring case", s.name)
		seen[strings.ToLower(x.ID)] = true
		c.check("format", x.Name != "" && x.Currency != "", "%s: an account without name or currency", s.name)
		c.check("A4", validAmount.MatchString(x.Balance), "%s: a balance", s.name)
		if request["balances_only"] == true {
			c.check("A6", len(x.Transactions) == 0, "%s: transactions with balances_only", s.name)
			continue
		}
		from, to := request["start_date"].(int64), request["end_date"].(int64)
		held, booked := map[string]bool{}, map[string]bool{}
		for _, t := range x.Transactions {
			c.check("A2", t.ID != "" && t.ID == strings.TrimSpace(t.ID), "%s: a transaction id is empty or has spaces at its ends", s.name)
			c.check("A4", validAmount.MatchString(t.Amount), "%s: an amount", s.name)
			mine, other := booked, held
			if t.Pending {
				mine, other = held, booked
			} else {
				c.check("A3", t.Posted >= from && t.Posted < to, "%s: a booked transaction is outside the dates", s.name)
			}
			c.check("A2", !mine[t.ID], "%s: two transactions of an account have the same id", s.name)
			c.check("A5", !other[t.ID], "%s: an id is both held and booked", s.name)
			mine[t.ID] = true
		}
	}
}

// log looks for everything private this run has sent or received.
func (c *checker) log(log []byte) {
	c.private[c.secret] = true
	for value := range c.private {
		quoted, _ := json.Marshal(value)
		found := bytes.Contains(log, []byte(value)) || bytes.Contains(log, bytes.Trim(quoted, `"`))
		c.check("G4", !found, "the log has the secret, a session id, a connection or something the user typed")
	}
}

func isPicture(address string, most int) bool {
	for _, kind := range []string{"data:image/png;base64,", "data:image/jpeg;base64,"} {
		if data, ok := strings.CutPrefix(address, kind); ok {
			raw, err := base64.StdEncoding.DecodeString(data)
			return err == nil && len(raw) > 0 && len(raw) <= most
		}
	}
	return false
}
