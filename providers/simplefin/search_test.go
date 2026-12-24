package simplefin

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"
)

const png = "\x89PNG\r\n\x1a\nlogo"

func page(found int, rows ...string) string {
	return fmt.Sprintf("<h1>Supported Institutions</h1>\n<div>%d found:</div>\n", found) + strings.Join(rows, "\n")
}

func row(logo, name string) string {
	return `<div class="result">
        <img class="result-logo" src="https://content.moneydesktop.com/logos/` + logo + `"/>
        <span class="name">` + name + `</span>
      </div>`
}

func newSearch(f roundTrip) *search {
	return &search{client: &http.Client{Transport: f}, pages: map[string]cachedPage{}, logos: map[string]string{}, turn: make(chan struct{}, 1)}
}

func TestSearchReadsNamesAndLogos(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var queries []string
		var logos atomic.Int32 // they are fetched in parallel
		s := newSearch(func(r *http.Request) (int, string) {
			if r.URL.Host == logoHost {
				logos.Add(1)
				if strings.HasSuffix(r.URL.Path, "broken.png") {
					return 404, ""
				}
				return 200, png
			}
			if r.Header.Get("User-Agent") != userAgent {
				t.Error("the bridge does not say who it is")
			}
			queries = append(queries, r.URL.Query().Get("query"))
			return 200, page(3, row("a.png", "Lakeside &amp; Sons"), row("default_50x50.png", "Lake Trust"), row("broken.png", "Lake Union"))
		})
		for _, query := range []string{"Lake & co", " lake  & CO "} {
			banks, err := s.banks(t.Context(), query)
			if err != nil || len(banks) != 3 || banks[0].Name != "Lakeside & Sons" || banks[1].Logo != "" || banks[2].Logo != "" {
				t.Fatalf("%+v %v", banks, err)
			}
			if want := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(png)); banks[0].Logo != want {
				t.Errorf("logo %q", banks[0].Logo)
			}
		}
		if len(queries) != 1 || queries[0] != "lake & co" {
			t.Errorf("the second one should come from the cache: %q", queries)
		}
		if logos.Load() > 3 {
			t.Errorf("%d logos fetched", logos.Load())
		}
		time.Sleep(25 * time.Hour)
		if _, err := s.banks(t.Context(), "lake & co"); err != nil || len(queries) != 2 {
			t.Errorf("a day later it asks again: %q %v", queries, err)
		}
	})
}

// Econumo drops a found bank that is listed already, by its name.
func TestSearchFindsAPopularBankUnderItsListedName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSearch(func(*http.Request) (int, string) {
			return 200, page(2, row("default_50x50.png", "Royal Bank of Canada "), row("default_50x50.png", "RBC Express"))
		})
		banks, err := s.banks(t.Context(), "rbc")
		if err != nil || len(banks) != 2 || banks[0].Name != "RBC Royal Bank of Canada" || banks[1].Name != "RBC Express" {
			t.Errorf("%+v %v", banks, err)
		}
	})
	for theirs, ours := range known {
		if theirs == ours || !slices.Contains(popular, ours) {
			t.Errorf("%q is not in the list as %q", theirs, ours)
		}
	}
}

func TestSearchAsksOnceASecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var at []time.Time
		s := newSearch(func(*http.Request) (int, string) {
			at = append(at, time.Now())
			return 200, "No institutions found matching that name."
		})
		done := make(chan error)
		for i := range 3 {
			go func() {
				_, err := s.banks(t.Context(), fmt.Sprintf("bank %d", i))
				done <- err
			}()
		}
		for range 3 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
		if len(at) != 3 || at[1].Sub(at[0]) < time.Second || at[2].Sub(at[1]) < time.Second {
			t.Errorf("%v", at)
		}
	})
}

func TestSlowLogosDoNotHoldUpTheNames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSearch(nil)
		s.client.Transport = slowLogos{}
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 4500*time.Millisecond)
		defer cancel()
		banks, err := s.banks(ctx, "lake")
		if err != nil || len(banks) != 1 || banks[0].Logo != "" || time.Since(start) > 4*time.Second {
			t.Errorf("%+v %v after %s", banks, err, time.Since(start))
		}
	})
}

type slowLogos struct{}

func (slowLogos) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == logoHost {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	return always(200, page(1, row("a.png", "Lakeside Bank"))).RoundTrip(r)
}

func TestAPageThatChangedIsAnErrorAndNotKept(t *testing.T) {
	for name, body := range map[string]string{
		"another page":   "<html>Sign in</html>",
		"rows missing":   page(2, row("a.png", "Lakeside Bank")),
		"rows renamed":   page(1, `<li>Lakeside Bank</li>`),
		"nothing at all": "",
	} {
		synctest.Test(t, func(t *testing.T) {
			asked := 0
			s := newSearch(func(*http.Request) (int, string) { asked++; return 200, body })
			for range 2 {
				if banks, err := s.banks(t.Context(), "lake"); err == nil {
					t.Errorf("%s: %+v", name, banks)
				}
			}
			if asked != 2 {
				t.Errorf("%s: a failure was kept", name)
			}
		})
	}
}

func TestLogosComeOnlyFromTheirHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSearch(func(r *http.Request) (int, string) {
			if r.URL.Path != "/search-institutions" {
				t.Errorf("fetched %s", r.URL)
			}
			return 200, page(1, strings.ReplaceAll(row("a.png", "Lakeside Bank"), logoHost, "elsewhere.example"))
		})
		if banks, err := s.banks(t.Context(), "lake"); err != nil || len(banks) != 1 || banks[0].Logo != "" {
			t.Errorf("%+v %v", banks, err)
		}
	})
}

func TestABusyLogoHostIsAskedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		status := 503
		s := newSearch(func(r *http.Request) (int, string) {
			if r.URL.Host == logoHost {
				return status, png
			}
			return 200, page(1, row("a.png", "Lakeside Bank"))
		})
		if banks, err := s.banks(t.Context(), "lake"); err != nil || banks[0].Logo != "" {
			t.Fatalf("%+v %v", banks, err)
		}
		status = 200
		if banks, err := s.banks(t.Context(), "lake"); err != nil || banks[0].Logo == "" {
			t.Errorf("%+v %v", banks, err)
		}
	})
}

func TestTheCacheDoesNotKeepTheWholePage(t *testing.T) {
	html := page(1, row("a.png", "Lakeside Bank"))
	rows, err := readPage(html)
	if err != nil {
		t.Fatal(err)
	}
	first := uintptr(unsafe.Pointer(unsafe.StringData(html)))
	for _, text := range []string{rows[0].name, rows[0].logo} {
		if at := uintptr(unsafe.Pointer(unsafe.StringData(text))); at >= first && at < first+uintptr(len(html)) {
			t.Errorf("%q is a part of the page", text)
		}
	}
}
