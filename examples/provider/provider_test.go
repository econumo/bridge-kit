package provider

import (
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/econumo/econumo-bridges/bridgetest"
)

func TestTheGuideShowsThisProvider(t *testing.T) {
	guide, err := os.ReadFile("../../docs/writing-a-provider.md")
	if err != nil {
		t.Fatal(err)
	}
	code, err := os.ReadFile("provider.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(guide), "```go\n"+string(code)+"```\n") {
		t.Error("docs/writing-a-provider.md has other code than provider.go")
	}
}

func TestItAsksForThePassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := bridgetest.New(t, Service()).Session("hilltop", nil).Send()
		if a.Ask == nil || len(a.Ask.Fields) != 2 {
			t.Errorf("%+v", a)
		}
		time.Sleep(time.Hour)
	})
}
