// The checker tests a running bridge against the rules of docs/econumo-bridges.md
// in the Econumo repository. It sees only what goes over the wire.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
	_ "time/tzdata" // the container image has no time zones
)

func main() {
	url := flag.String("url", "http://localhost:8192", "address of the bridge")
	answersFile := flag.String("answers", "", "JSON file with what a user would type, by service and field id")
	logFile := flag.String("log-file", "", "the bridge's log, read at the end")
	noSessions := flag.Bool("no-sessions", false, "the bridge needs no sessions: no request makes the bank do something")
	wrongAnswers := flag.Bool("wrong-answers", false, "also type five wrong answers; a real bank may lock the account")
	flag.Parse()

	var answers map[string]map[string]string
	if *answersFile != "" {
		data, err := os.ReadFile(*answersFile)
		if err != nil {
			stop(err.Error())
		}
		if json.Unmarshal(data, &answers) != nil { // the error could quote the file
			stop("the answers are not JSON of the form {\"service\": {\"field\": \"text\"}}")
		}
	}
	secret := os.Getenv("BRIDGE_SECRET")
	if secret == "" {
		stop("BRIDGE_SECRET is missing")
	}
	c := newChecker(*url, secret, &http.Transport{}, answers)
	c.noSessions, c.wrongAnswers = *noSessions, *wrongAnswers
	if err := c.run(*logFile); err != nil {
		stop(err.Error())
	}
	if !c.print(os.Stdout) {
		os.Exit(1)
	}
}

func stop(text string) {
	fmt.Fprintln(os.Stderr, "checker:", text)
	os.Exit(2)
}

func newChecker(url, secret string, transport http.RoundTripper, answers map[string]map[string]string) *checker {
	return &checker{
		report: newReport(), url: strings.TrimRight(url, "/"), secret: secret, answers: answers, started: time.Now(),
		private: map[string]bool{}, states: map[string]string{}, tickets: map[string]string{},
		http: &http.Client{
			Transport: transport, Timeout: slowest + 5*time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}
