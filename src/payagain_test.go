package main

import (
	"strings"
	"testing"
	"time"
)

// Till v0.45.0 frees a locked sale on every code but outcome_unknown. So Pay
// again after an unknown payment stays outcome_unknown, whatever is wrong now,
// until the earlier payment is found and settled.
func TestPayAgainStaysUnknownUntilSettled(t *testing.T) {
	refusals := []string{"invalid_reader", "no_reader", "no_api_key", "no_merchant_code", "currency_mismatch", "currency_unknown",
		"unsupported_currency", "unsupported_decimals", "demo_declined", "reader_error"}
	for _, code := range refusals {
		kv := memKV{}
		putAttempt(kv, attemptEntry{ID: "a", Ref: "cl"})
		if got := earlyCode(kv, linkStore{}, event{ID: "a", Type: "payment.sumup.authorize"}, code); got != "outcome_unknown" {
			t.Errorf("%s -> %s", code, got)
		}
	}
	for _, goReader := range []bool{false, true} {
		for _, caps := range []bool{false, true} {
			for name, w := range map[string]struct {
				key     string
				offline string // calls whose path contains this get no answer
				start   int    // answer to a payment start
				reader  int    // answer to the reader status
			}{
				"no key":             {"", "none", 409, 200},
				"offline":            {"k", "/", 409, 200},
				"reader unreachable": {"k", "/status", 409, 200},
				"reader busy":        {"k", "none", 409, 200},
				"start refused":      {"k", "none", 422, 200},
				"key refused":        {"k", "none", 401, 401},
				"reader gone":        {"k", "none", 404, 404},
			} {
				api := apiFunc(func(m, p string, _ []byte) ([]byte, int, bool) {
					switch {
					case strings.Contains(p, w.offline):
						return nil, 0, false
					case m == "POST" && !strings.HasSuffix(p, "/terminate"):
						return []byte(`{}`), w.start, true
					case strings.HasSuffix(p, "/status"):
						return []byte(`{"data":{"status":"ONLINE","state":"IDLE"}}`), w.reader, true
					}
					return nil, 404, true // the transaction does not show
				})
				kv := memKV{}
				clk := &fakeClock{t: time.Unix(sentUnix, 0)}
				ref := "ut-a-1"
				if goReader {
					ref = goPrefix + "a"
				}
				// 90 s and more ago: old enough for Go to send the start again.
				open := attemptEntry{ID: "a", Ref: ref, Seq: 1, At: sentUnix - 600}
				if !goReader {
					open.At = sentUnix - 5 // a Solo payment may start afresh once it is proven over
				}
				putAttempt(kv, open)
				var out readerOutcome
				if goReader {
					out = (&goCharge{api: api, clk: clk, kv: kv, affiliateKey: w.key, merchantCode: "M", readerID: "r", requestID: "a", currency: "GBP", amount: 100, start: clk.t}).run()
				} else {
					out = (&readerCharger{api: api, clk: clk, kv: kv, affiliateKey: w.key, merchantCode: "M", readerID: "r", requestID: "a", currency: "GBP", amount: 100, start: clk.t, caps: caps}).run()
				}
				if out.approved || out.reason != "outcome_unknown" {
					t.Errorf("go=%v caps=%v %s: %+v", goReader, caps, name, out)
				}
				if rec, _ := findAttempt(kv, "a"); rec.Ref != ref {
					t.Errorf("go=%v caps=%v %s: the open payment is gone from the record: %+v", goReader, caps, name, rec)
				}
			}
		}
	}
}

// Test mode was switched on while a real payment is open: no made-up answer.
func TestTestModeDoesNotAnswerAnOpenPayment(t *testing.T) {
	kv := memKV{}
	putAttempt(kv, attemptEntry{ID: "a", Ref: "cl"})
	if code, dec := demoSale(kv, "a", 1250); code != "" || dec != "outcome_unknown" {
		t.Errorf("open: %q %q", code, dec)
	}
	if code, dec := demoSale(kv, "b", 1250); code == "" || dec != "" {
		t.Errorf("new: %q %q", code, dec)
	}
}

// A new refund on a payment whose open refund SumUp does not show: nothing was
// sent for the new id, so the till may free the sale (cash). The open refund's
// own id never gets that answer.
func TestBlockedNewRefundFreesTheSaleButNotTheOpenOne(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.hideEvents, w.s.lose = true, 1
		w.want("e1", 500, declineRefundUnknown, 1, 500)
		for i := 0; i < 3; i++ { // no loop of locked sales
			w.want("e2", 500, declineRefundNotSent, 1, 500)
			w.want("e1", 500, declineRefundUnknown, 1, 500)
		}
		for name, broken := range map[string]func() string{
			"no key": func() string {
				api := w.s
				defer func() { w.s = api }()
				p := retryPayload(500, origPayment{TransactionRef: "txn-1", Amount: 1250})
				p.EventID = "e1"
				if w.legs {
					p = perLeg(p)
				}
				_, r := refundSale(nil, testMerchant, w.kv, w.links, p)
				return r
			},
			"offline": func() string {
				w.s.unreadable = true
				defer func() { w.s.unreadable = false }()
				return w.refund("e1", 500)
			},
			"currency": func() string { return earlyCode(w.kv, w.links, event{ID: "e1", Type: "x.refund"}, "currency_mismatch") },
		} {
			if r := broken(); r != declineRefundUnknown {
				t.Errorf("legs=%v %s: the open refund got %q", w.legs, name, r)
			}
		}
		w.s.hideEvents = false
		w.want("e1", 500, "", 1, 500) // still on record, settled once SumUp shows it
	})
	// A split refund: its first part went back, then another refund blocks the
	// second one. Its own id stays locked.
	fake := newLegFake(map[string]int64{"txn-A": 3000, "txn-B": 2000})
	kv, links := legEnv()
	st := refundsOf(kv, links)
	st.save(refundRecord{ID: "open", Ref: "txn-B", State: refundSending, Amount: 300, At: sentUnix})
	st.save(refundRecord{ID: "e1", Ref: "txn-A", State: "legs", Legs: []legRecord{{Ref: "txn-A", Amount: 1000, State: refundDone}, {Ref: "txn-B", Amount: 500}}})
	if _, r := refundSale(fake, testMerchant, kv, links, lp(1500, "e1", leg("txn-A", 3000, 0, ra(1000)), leg("txn-B", 2000, 0, ra(500)))); r != declineRefundUnknown {
		t.Errorf("half done: %q", r)
	}
}
