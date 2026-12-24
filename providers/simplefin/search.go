package simplefin

import (
	"context"
	"encoding/base64"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/econumo/econumo-bridges/core"
)

const (
	logoHost  = "content.moneydesktop.com"
	userAgent = "econumo-bridges (+https://github.com/econumo/econumo-bridges)"

	keepPages = 24 * time.Hour
	between   = time.Second // from one search to the next
	forAnswer = time.Second // left for the answer when the logos take too long
	maxPages  = 1000
	maxLogos  = 1000
	maxShown  = 50
	maxPage   = 4 << 20
	maxLogo   = 24<<10 - 24 // 32 KiB as a data URL
)

// search reads the page where SimpleFIN lists its institutions. It is made for
// people and may change without notice, so whatever is not exactly as expected
// is an error, which core logs.
type search struct {
	client *http.Client

	turn chan struct{} // held while asking, so that requests keep their distance
	last time.Time     // needs turn

	mu    sync.Mutex
	pages map[string]cachedPage
	logos map[string]string // data URLs by address; "" for one that cannot be used
}

type cachedPage struct {
	at   time.Time
	rows []found
}

type found struct{ name, logo string }

func (s *search) banks(ctx context.Context, query string) ([]core.Bank, error) {
	query = strings.ToLower(strings.Join(strings.Fields(query), " "))
	rows, err := s.rows(ctx, query)
	if err != nil {
		return nil, err
	}
	s.loadLogos(ctx, rows)
	out := make([]core.Bank, 0, len(rows))
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rows {
		out = append(out, core.Bank{Name: r.name, Logo: s.logos[r.logo]})
	}
	return out, nil
}

func (s *search) cached(query string) ([]found, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	page, ok := s.pages[query]
	return page.rows, ok && time.Since(page.at) < keepPages
}

func (s *search) rows(ctx context.Context, query string) ([]found, error) {
	if rows, ok := s.cached(query); ok {
		return rows, nil
	}
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if rows, ok := s.cached(query); ok { // somebody else has just asked
		return rows, nil
	}
	select {
	case <-time.After(between - time.Since(s.last)):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s.last = time.Now()
	status, body, err := s.get(ctx, banksPage+"?"+url.Values{"query": {query}}.Encode(), maxPage)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errUnexpected
	}
	rows, err := readPage(string(body))
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pages) >= maxPages {
		clear(s.pages)
	}
	s.pages[query] = cachedPage{time.Now(), rows}
	return rows, nil
}

func (s *search) get(ctx context.Context, address string, limit int64) (int, []byte, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return 0, nil, err
	}
	r.Header.Set("User-Agent", userAgent)
	w, err := s.client.Do(r)
	if err != nil {
		return 0, nil, err
	}
	defer w.Body.Close()
	body, err := io.ReadAll(io.LimitReader(w.Body, limit+1))
	if err == nil && int64(len(body)) > limit {
		return http.StatusRequestEntityTooLarge, nil, nil
	}
	return w.StatusCode, body, err
}

var (
	count = regexp.MustCompile(`<div>\s*([0-9]+) found:\s*</div>`)
	entry = regexp.MustCompile(`<div class="result">\s*(?:<img class="result-logo" src="([^"]*)"\s*/?>\s*)?<span class="name">([^<]+)</span>`)

	errPageChanged = errors.New("the page has changed")
)

const nothingFound = "No institutions found matching that name."

func readPage(page string) ([]found, error) {
	total := count.FindStringSubmatch(page)
	if total == nil {
		if strings.Contains(page, nothingFound) {
			return nil, nil
		}
		return nil, errPageChanged
	}
	entries := entry.FindAllStringSubmatch(page, -1)
	if n, err := strconv.Atoi(total[1]); err != nil || n != len(entries) || n == 0 {
		return nil, errPageChanged
	}
	var rows []found // cloned: a part of the page would keep all of it in memory
	for _, e := range entries[:min(len(entries), maxShown)] {
		name := strings.Clone(strings.TrimSpace(html.UnescapeString(e[2])))
		if ours, ok := known[name]; ok {
			name = ours
		}
		rows = append(rows, found{name: name, logo: logoAddress(html.UnescapeString(e[1]))})
	}
	return rows, nil
}

func logoAddress(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Host != logoHost || strings.Contains(u.Path, "/default_") {
		return "" // or the placeholder
	}
	return strings.Clone(u.String())
}

// loadLogos fetches what is missing, eight at a time. Late ones are shown the
// next time.
func (s *search) loadLogos(ctx context.Context, rows []found) {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(4 * time.Second)
	}
	ctx, cancel := context.WithDeadline(ctx, deadline.Add(-forAnswer))
	defer cancel()
	s.mu.Lock()
	if len(s.logos) >= maxLogos {
		clear(s.logos)
	}
	missing := map[string]bool{}
	for _, r := range rows {
		if _, known := s.logos[r.logo]; r.logo != "" && !known {
			missing[r.logo] = true
		}
	}
	s.mu.Unlock()
	var all sync.WaitGroup
	slots := make(chan struct{}, 8)
	for address := range missing {
		all.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			status, body, err := s.get(ctx, address, maxLogo)
			if err != nil || status == http.StatusTooManyRequests || status >= 500 {
				return // tried again the next time
			}
			logo := ""
			if kind := http.DetectContentType(body); status == http.StatusOK && (kind == "image/png" || kind == "image/jpeg") {
				logo = "data:" + kind + ";base64," + base64.StdEncoding.EncodeToString(body)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			s.logos[address] = logo
		})
	}
	all.Wait()
}
