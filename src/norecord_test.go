package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// A payment that is not on record cannot be found again: the outcome lookup
// would answer for the try before it, or not at all. So without the record
// nothing starts, and the cashier reads that the reader could not start.

// refusingKV refuses to store an attempt with a reference; all: every write.
type refusingKV struct {
	memKV
	all bool
}

func (r refusingKV) put(k string, v []byte) error {
	if r.all || k == attemptsKey && strings.Contains(string(v), `"ref":"ut`) {
		return errors.New("storage_set: -3")
	}
	return r.memKV.put(k, v)
}

func TestNoPaymentStartsWithoutItsRecord(t *testing.T) {
	const now = 1_800_000_000
	for _, c := range []struct {
		name          string
		first         *attemptEntry
		all           bool
		reason, later string // what the lookup says afterwards
	}{
		{"first payment", nil, true, "reader_not_ready", "pending"},
		{"after a failed try", &attemptEntry{ID: "a", Ref: "cl-1", At: now - 600}, false, "reader_not_ready", "declined"},
		{"after a failed try, nothing can be written", &attemptEntry{ID: "a", Ref: "cl-1", At: now - 600}, true, "outcome_unknown", "declined"},
		{"after a try without proof", &attemptEntry{ID: "a", Unproven: []string{"cl-0"}}, false, "outcome_unknown", "pending"},
	} {
		for _, kind := range []string{"solo", "solo preview", "go"} {
			kv := refusingKV{memKV: memKV{}, all: c.all}
			if c.first != nil {
				rec := *c.first
				if kind != "solo" && rec.Ref != "" {
					rec = attemptEntry{ID: "a", Seq: 1} // these end a failed try on the Pay before
				}
				putAttempt(kv.memKV, rec)
			}
			posts := 0
			api := apiFunc(func(m, p string, _ []byte) ([]byte, int, bool) {
				switch {
				case m == "POST":
					posts++
					return []byte(`{"data":{"client_transaction_id":"cl-2","checkout_id":"co-2"}}`), 201, true
				case strings.Contains(p, "=cl-1"):
					return []byte(`{"id":"u1","status":"FAILED"}`), 200, true
				}
				return nil, 404, true
			})
			clk := &fakeClock{t: time.Unix(now, 0)}
			var out readerOutcome
			if kind == "go" {
				g := &goCharge{api: api, clk: clk, kv: kv, start: clk.t, affiliateKey: "aff", merchantCode: "M1", currency: "aud", readerID: "rdr_1", requestID: "a", amount: 1250}
				out = g.run()
			} else {
				s := &readerCharger{api: api, clk: clk, kv: kv, start: clk.t, affiliateKey: "aff", merchantCode: "M1", currency: "gbp", readerID: "rdr_1", requestID: "a", amount: 1250, caps: kind == "solo preview"}
				if s.caps {
					s.wait = 285 * time.Second
				}
				out = s.run()
			}
			reason := c.reason
			if kind != "solo" && c.first != nil && c.first.Ref != "" {
				reason = "reader_not_ready" // its failed try is closed already
			}
			if out.approved || out.notCharged || out.reason != reason || posts != 0 {
				t.Errorf("%s, %s: %+v, %d requests to the reader; want %s and none", c.name, kind, out, posts, reason)
			}
			var m map[string]any
			_ = json.Unmarshal(statusHookFromSettings(withFlag("false"), func(string, string) sumupAPI { return api }, kv, clk, eventPayload{AuthorizeRequestID: "a", Amount: 1250}), &m)
			if m["outcome"] != c.later {
				t.Errorf("%s, %s: the lookup says %v, want %s", c.name, kind, m["outcome"], c.later)
			}
		}
	}
}
