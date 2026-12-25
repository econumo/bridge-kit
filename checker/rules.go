package main

import (
	"cmp"
	"fmt"
	"io"
	"slices"
)

// rule is one rule of the guide. Unseen says why this program cannot see it.
type rule struct{ id, text, unseen string }

const ownCode = "only visible in the bridge's code"

var rules = []rule{
	{"G1", "a wrong or missing secret gets 401 and nothing else", ""},
	{"G2", "unknown fields are ignored", ""},
	{"G3", "answers are under 16 MiB, the services under 4 MiB", ""},
	{"G4", "nothing secret is in the log", ""},
	{"G5", "no answer of the user comes back in a text", ""},
	{"G6", "nothing about a user stays on a disk or in memory", ownCode},
	{"G7", "requests to the bank have a time limit and a fixed host", ownCode},
	{"S1", "service ids are valid and unique", ""},
	{"S2", "background is true only if a sync runs without the user", "only the bank shows it, over days"},
	{"S3", "banks are searched within 5 seconds, 50 at most", ""},
	{"A1", "account ids are stable, clean and unique ignoring case", ""},
	{"A2", "transaction ids are stable, clean and unique", ""},
	{"A3", "booked transactions are inside the dates, and none is missing", ""},
	{"A4", "amounts are texts with a dot", ""},
	{"A5", "no id is both held and booked", ""},
	{"A6", "balances_only brings accounts and no transactions", ""},
	{"A7", "errors are one of the four codes, with status 200", ""},
	{"Q1", "every question has a new id", ""},
	{"Q2", "answers are used exactly as typed", ""},
	{"Q3", "nothing is asked when the user is not there", ""},
	{"Q4", "a request that sends a code is never repeated", ownCode},
	{"Q5", "a returning link has a new state, which is checked", ""},
	{"Q6", "links are https", ""},
	{"N1", "a session belongs to its connection_id", ""},
	{"N2", "the same first request joins the session", ""},
	{"N3", "a question is answered once", ""},
	{"N4", "an ask for an unknown session gets try_later", ""},
	{"N5", "every answer comes within 30 seconds", ""},
	{"N6", "the final answer is kept for a repeat", ""},
	{"N7", "cancel ends the session and gets {}", ""},
	{"N8", "a fourth session ends the oldest", ""},
	{"N9", "five wrong answers end the session", ""},
	{"C1", "the connection does not show what the user typed", ""},
	{"C2", "the connection opens only for its service and connection_id", ""},
	{"C3", "a connection that does not open gets sign_in_again", ""},
	{"C4", "the connection is at most 1 MiB", ""},
	{"D1", "a ticket ends its connection, and again gets {} too", ""},
	{"D2", "a ticket opens only as a ticket, for its service and connection_id", ""},
	{"D3", "a ticket is at most 16 KiB", ""},
	{"E1", "readable answers are refused", ""},
	{"E2", "answers open only in the request they were made for", ""},
	{"E3", "answers that do not open get the same question with a new id", ""},
	// Not rules of their own, but nothing works without them.
	{"format", "answers have the form the guide describes", ""},
	{"sign-in", "the sign-in with the given answers works", ""},
}

// report collects what was seen. A rule with neither is skipped.
type report struct {
	passed  map[string]bool
	failed  map[string][]string
	skipped map[string]string
}

func newReport() *report {
	return &report{map[string]bool{}, map[string][]string{}, map[string]string{}}
}

// check notes one look at a rule. Details never hold what the bridge or the
// user sent.
func (r *report) check(id string, ok bool, detail string, args ...any) bool {
	if ok {
		r.passed[id] = true
	} else if text := fmt.Sprintf(detail, args...); !slices.Contains(r.failed[id], text) {
		r.failed[id] = append(r.failed[id], text)
	}
	return ok
}

func (r *report) skip(reason string, ids ...string) {
	for _, id := range ids {
		r.skipped[id] = cmp.Or(r.skipped[id], reason)
	}
}

// print returns whether nothing failed.
func (r *report) print(w io.Writer) bool {
	for _, rule := range rules {
		switch {
		case len(r.failed[rule.id]) > 0:
			fmt.Fprintf(w, "FAIL %s %s\n", rule.id, rule.text)
			for _, detail := range r.failed[rule.id] {
				fmt.Fprintf(w, "       %s\n", detail)
			}
		case r.passed[rule.id]:
			fmt.Fprintf(w, "PASS %s %s\n", rule.id, rule.text)
		default:
			fmt.Fprintf(w, "SKIP %s %s (%s)\n", rule.id, rule.text, cmp.Or(rule.unseen, r.skipped[rule.id], "nothing to check it on"))
		}
	}
	return len(r.failed) == 0
}
