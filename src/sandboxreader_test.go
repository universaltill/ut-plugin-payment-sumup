package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Payments on the Virtual Solo as the real sandbox showed them on 2026-12-26
// (ut-docs#8546). The times are rounded to seconds.

type soloView struct {
	from     time.Duration // since the start
	status   string        // of the transaction; "" = HTTP 404
	checkout string        // the data of Get a Reader Checkout
}

const (
	soloPending  = `{"status":"pending","payment_status":null,"payment_failure_reason":null}`
	soloRefused  = `{"status":"failed","payment_status":"failed","payment_failure_reason":"Authorization declined"}`
	soloStopped  = `{"status":"cancelled","payment_status":"failed","payment_failure_reason":"CANCELLED: Transaction cancelled by cancel button on reader (before PIN entry)"}`
	soloStopping = `{"status":"cancelled","payment_status":null,"payment_failure_reason":null}`
	soloPaid     = `{"status":"successful","payment_status":"successful","payment_failure_reason":null}`
)

// soloSandbox plays those answers. stopped: the views once terminate was called,
// counted from there.
type soloSandbox struct {
	clk            *fakeClock
	views, stopped []soloView
	starts, stops  int
	startedAt      time.Time
	stoppedAt      time.Time
}

func (s *soloSandbox) view() soloView {
	views, from := s.views, s.startedAt
	if s.stops > 0 && len(s.stopped) > 0 {
		views, from = s.stopped, s.stoppedAt
	}
	v := views[0]
	for _, n := range views {
		if s.clk.t.Sub(from) >= n.from {
			v = n
		}
	}
	return v
}

func (s *soloSandbox) call(method, path string, _ []byte) ([]byte, int, bool) {
	s.clk.sleep(200 * time.Millisecond)
	switch {
	case method == "POST" && strings.HasSuffix(path, "/checkout"):
		s.starts++
		s.startedAt = s.clk.t
		return []byte(`{"data":{"checkout_id":"co-1","client_transaction_id":"cl-1"}}`), 201, true
	case method == "POST" && strings.HasSuffix(path, "/terminate"):
		if s.stops++; s.stops == 1 {
			s.stoppedAt = s.clk.t
		}
		return nil, 202, true
	case strings.HasSuffix(path, "/status"):
		return []byte(`{"data":{"status":"ONLINE","state":"IDLE"}}`), 200, true
	case strings.Contains(path, "/checkout/"):
		return []byte(`{"data":` + s.view().checkout + `}`), 200, true
	}
	st := s.view().status
	if st == "" {
		return []byte(`{"error_code":"NOT_FOUND"}`), 404, true
	}
	return []byte(`{"id":"txn-1","status":"` + st + `","amount":7.0,"tip_amount":0.0}`), 200, true
}

func TestSandboxReaderPayments(t *testing.T) {
	waiting := []soloView{{0, "", soloPending}}
	for _, c := range []struct {
		name           string
		views, stopped []soloView
		cancel         bool   // the cashier presses Cancel after five seconds
		dark, on       string // the answer with the preview off and on; "" = approved
		stops          int    // terminates with the preview on
		within         time.Duration
	}{
		{"declined card", []soloView{{0, "", soloPending}, {3 * time.Second, "FAILED", soloRefused}}, nil,
			false, "failed", "payment_failed", 0, 6 * time.Second},
		{"cancelled", waiting, []soloView{{0, "FAILED", soloStopped}},
			true, "reader_timeout", "cancelled", 1, 10 * time.Second},
		{"cancelled while the card is read", waiting, []soloView{{0, "PENDING", soloStopping}, {time.Second, "FAILED", soloStopped}},
			true, "reader_timeout", "cancelled", 1, 12 * time.Second},
		{"cancelled, 202, and paid", waiting, []soloView{{0, "PENDING", soloStopping}, {time.Second, "SUCCESSFUL", soloPaid}},
			true, "", "", 1, 12 * time.Second},
		{"paid at once with Cancel", waiting, []soloView{{0, "SUCCESSFUL", soloPaid}},
			true, "", "", 1, 10 * time.Second},
	} {
		for _, on := range []bool{false, true} {
			clk, _, kv := newWorld()
			s := &soloSandbox{clk: clk, views: c.views, stopped: c.stopped}
			ch := &readerCharger{api: s, clk: clk, kv: kv, affiliateKey: "aff", merchantCode: "M1", currency: "gbp",
				readerID: "rdr_1", requestID: "a", amount: 700, start: clk.t}
			want, begin := c.dark, clk.t
			if on {
				want, ch.caps, ch.wait = c.on, true, 225*time.Second
				if c.cancel {
					ch.api = apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
						if s.stops == 0 && clk.t.Sub(begin) > 5*time.Second {
							markCancel(kv, "a", clk.t.Unix())
						}
						return s.call(m, p, b)
					})
				}
			}
			out := ch.run()
			took := clk.t.Sub(begin)
			if out.approved != (want == "") || out.reason != want || out.notCharged != (want != "") || s.starts != 1 {
				t.Errorf("%s, preview %v: %+v after %s, want %q", c.name, on, out, took, want)
			}
			if on && (s.stops != c.stops || took > c.within) {
				t.Errorf("%s: %d terminates, %s", c.name, s.stops, took)
			}
		}
	}
}

// "cancelled" with payment_status null is no end, however long it lasts and
// although no transaction shows.
func TestSandboxCancelledWithoutAPaymentStatusIsNoEnd(t *testing.T) {
	clk, _, kv := newWorld()
	s := &soloSandbox{clk: clk, views: []soloView{{0, "", soloStopping}}}
	c := &readerCharger{api: s, clk: clk, kv: kv, affiliateKey: "aff", merchantCode: "M1", currency: "gbp",
		readerID: "rdr_1", requestID: "a", amount: 700, start: clk.t, caps: true, wait: 285 * time.Second}
	if out := c.run(); out.approved || out.reason != "outcome_unknown" || out.notCharged {
		t.Fatalf("%+v", out)
	}
	rec, _ := findAttempt(kv, "a")
	for body, want := range map[string]string{soloPending: checkoutOpen, soloStopping: checkoutOpen, soloPaid: checkoutOpen, soloRefused: "FAILED", soloStopped: "CANCELLED"} {
		s.views[0].checkout = body
		c.start = clk.t
		if got := c.checkoutStatus(&rec); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}

// errors is an object here, a list in the refund's refusal.
func TestSandboxStartOnAnOfflineReader(t *testing.T) {
	const body = `{"errors":{"detail":"The device is offline.","type":"READER_OFFLINE"}}`
	clk, f, kv := newWorld()
	f.startRejected, f.rejectBody = true, body
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); out.approved || out.reason != "reader_offline" || f.terminates != 0 {
		t.Errorf("%+v terminates=%d", out, f.terminates)
	}
	if rec, _ := findAttempt(kv, "a"); rec.Ref != "" {
		t.Errorf("a refused start stays open: %+v", rec)
	}
	if left, ok := maxRefundable(422, []byte(body)); ok {
		t.Errorf("read as %d left to refund", left)
	}
}

// 8.00 with a tip of 10 % chosen on the reader, then all of it refunded. The
// REFUND row carried the payment's transaction_code.
func TestSandboxTipAndItsFullRefund(t *testing.T) {
	const paid = `"id":"txn-1","transaction_code":"CODE-1","status":"SUCCESSFUL","amount":8.8,"tip_amount":0.8`
	const refund = `{"id":%ID%,"type":"REFUND","status":"REFUNDED","amount":8.8,"timestamp":"2026-12-26T00:40:01Z"`
	id, status, tip, found := parseTransactionPoll([]byte(`{` + paid + `}`))
	if !found || id != "txn-1" || status != "SUCCESSFUL" || tip != 80 {
		t.Fatalf("%q %q tip %d", id, status, tip)
	}
	history := `{"items":[{"id":"txn-1","transaction_code":"CODE-1","type":"PAYMENT","status":"SUCCESSFUL","amount":8.8,"refunded_amount":8.8,"timestamp":"2026-12-26T00:39:50Z"},` +
		strings.Replace(refund, "%ID%", `"row-1","transaction_code":"CODE-1"`, 1) + `}]}`
	for _, events := range []string{"", strings.Replace(refund, "%ID%", "1", 1) + "}"} {
		api := apiFunc(func(_, p string, _ []byte) ([]byte, int, bool) {
			if strings.Contains(p, "/history?") {
				return []byte(history), 200, true
			}
			return []byte(`{` + paid + `,"events":[` + events + `]}`), 200, true
		})
		tx := readTransaction(api, testMerchant, "txn-1")
		if !tx.ok || tx.unclear || tx.back != 880 || !tx.backKnown || len(tx.refunds) != 1 || !tx.takes(880) || tx.takes(800) {
			t.Errorf("events %q: %+v", events, tx)
		}
	}
	// The outcome lookup: 8.00 asked, the tip on top.
	c := &readerCharger{api: apiFunc(func(string, string, []byte) ([]byte, int, bool) { return []byte(`{` + paid + `}`), 200, true }),
		clk: &fakeClock{t: time.Unix(sentUnix, 0)}, kv: memKV{}, merchantCode: "M1", start: time.Unix(sentUnix, 0), caps: true, readOnly: true}
	b, _ := json.Marshal(c.statusOf(attemptEntry{ID: "a", Ref: "cl-1"}, eventPayload{Amount: 800}))
	if !strings.Contains(string(b), `"outcome":"approved"`) || !strings.Contains(string(b), `"tip_amount":80`) || !strings.Contains(string(b), `"amount":800`) {
		t.Errorf("%s", b)
	}
}
