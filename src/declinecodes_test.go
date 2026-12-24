package main

import (
	"strings"
	"testing"
	"time"
)

// The codes the till acts on (ut-docs PR 8775, "Refund: which answers are a
// refusal"; universal-till PR 3128). Till v0.45.0 frees a refund on EVERY code
// but refund_partial and (refund_)outcome_unknown, and a locked sale on every
// code but outcome_unknown. The newer till frees a refund only on this list.

// tillRefusals is the part of the till's list this plugin uses.
var tillRefusals = map[string]bool{
	"refund_denied": true, "refund_not_sent": true, "unknown_original_payment": true,
	"too_many_original_payments": true, "invalid_refund_amount": true, "currency_mismatch": true, "no_api_key": true, "no_merchant_code": true,
}

func TestDefiniteRefusalIsRefundDenied(t *testing.T) {
	for _, st := range []int{400, 401, 403, 404, 409, 422, 429} {
		for _, legs := range []bool{false, true} {
			api := &proofSumUp{events: "[]", postReply: func(int) (string, int, bool) {
				return `{"error_code":"SOME_CODE","message":"free text of txn-1"}`, st, true
			}}
			kv, links := legEnv()
			p := proofPayload(500)
			if legs {
				p = perLeg(p)
			}
			lines := captureLog(t)
			if _, r := refundSale(api, testMerchant, kv, links, p); r != "refund_denied" || len(refundsOf(kv, links).load()) != 0 {
				t.Errorf("%d legs=%v: %q %v", st, legs, r, kv)
			}
			if l := strings.Join(*lines, "\n"); !strings.Contains(l, "SOME_CODE") || strings.Contains(l, "free text") {
				t.Errorf("%d: log %q", st, l)
			}
		}
	}
}

// No connection before the refund is sent: proven, so the till may free the
// sale, and nothing is left on record.
func TestRefundOfflineIsNotSent(t *testing.T) {
	for _, legs := range []bool{false, true} {
		for _, id := range []string{"evt-1", ""} {
			posts := 0
			api := apiFunc(func(m, _ string, _ []byte) ([]byte, int, bool) {
				if m == "POST" {
					posts++
				}
				return nil, 0, false
			})
			kv, links := legEnv()
			p := proofPayload(500)
			p.EventID = id
			if legs {
				p = perLeg(p)
			}
			if _, r := refundSale(api, testMerchant, kv, links, p); r != "refund_not_sent" || posts != 0 || len(refundsOf(kv, links).load()) != 0 {
				t.Errorf("legs=%v id=%q: %q posts=%d %v", legs, id, r, posts, kv)
			}
		}
	}
}

// Offline on the repeat of an open refund: still unknown.
func TestOfflineRepeatOfAnOpenRefundIsUnknown(t *testing.T) {
	down := apiFunc(func(string, string, []byte) ([]byte, int, bool) { return nil, 0, false })
	for _, amount := range []int64{500, 1250} {
		for _, legs := range []bool{false, true} {
			kv, links := legEnv()
			p := proofPayload(amount)
			if legs {
				p = perLeg(p)
			}
			refundSale(&proofSumUp{postReply: lost, events: "[]"}, testMerchant, kv, links, p)
			if _, r := refundSale(down, testMerchant, kv, links, p); r != declineRefundUnknown || len(refundsOf(kv, links).load()) != 1 {
				t.Errorf("%d legs=%v: %q", amount, legs, r)
			}
		}
	}
}

// The connection goes between two legs: money moved, the rest is provably not
// sent, and the repeat sends only that.
func TestOfflineBeforeTheSecondLeg(t *testing.T) {
	fake := newLegFake(map[string]int64{"txn-A": 3000, "txn-B": 2000})
	down := false
	api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		if down {
			return nil, 0, false
		}
		down = m == "POST" && len(fake.calls) == 0
		return fake.call(m, p, b)
	})
	kv, links := legEnv()
	p := lp(3500, "e1", leg("txn-A", 3000, 0, ra(3000)), leg("txn-B", 2000, 0, ra(500)))
	if _, r := refundSale(api, testMerchant, kv, links, p); r != declineRefundPartial {
		t.Fatalf("%q", r)
	}
	if _, r := refundSale(nil, testMerchant, kv, links, p); r != declineRefundUnknown { // the key is gone meanwhile
		t.Fatalf("money moved, no key: %q", r)
	}
	down = false
	if _, r := refundSale(api, testMerchant, kv, links, p); r != "" || fake.refunded["txn-A"] != 3000 || fake.refunded["txn-B"] != 500 {
		t.Fatalf("%q %v", r, fake.refunded)
	}
}

// Whatever a path produces, the till gets a listed code or "unknown".
func TestSafeRefundCode(t *testing.T) {
	kv, links := legEnv()
	refundsOf(kv, links).save(refundRecord{ID: "open", Ref: "t", State: "sending"})
	refundsOf(kv, links).save(refundRecord{ID: "part", Ref: "a", State: "legs", Legs: []legRecord{{Ref: "a", State: "done"}, {Ref: "b"}}})
	for _, c := range []struct{ id, in, want string }{
		{"new", "", ""},
		{"new", "currency_unknown", "refund_not_sent"}, {"new", "unsupported_currency", "refund_not_sent"}, {"new", "unsupported_decimals", "refund_not_sent"},
		{"new", "refund_failed", declineRefundUnknown}, {"new", "network_error", declineRefundUnknown}, {"new", "Anything SumUp says", declineRefundUnknown},
		{"new", declineRefundPartial, declineRefundPartial}, {"new", declineRefundUnknown, declineRefundUnknown},
		{"open", "currency_mismatch", declineRefundUnknown}, {"open", "invalid_refund_amount", declineRefundUnknown}, {"open", "", ""},
		{"part", "no_merchant_code", declineRefundUnknown}, {"part", declineRefundUnknown, declineRefundUnknown},
	} {
		if got := safeRefundCode(refundsOf(kv, links), c.id, c.in); got != c.want {
			t.Errorf("%s %q: %q want %q", c.id, c.in, got, c.want)
		}
	}
	for code := range tillRefusals {
		if got := safeRefundCode(refundsOf(kv, links), "new", code); got != code {
			t.Errorf("%s -> %q", code, got)
		}
	}
}

// ---- a sale ----

// No connection before the start: nothing is sent, nothing is on record, and
// network_error lets the cashier take cash. Preview off and on, Solo and Go.
func TestOfflineShopSaleIsNotLocked(t *testing.T) {
	for _, caps := range []bool{false, true} {
		clk, f, kv := newWorld()
		f.down = true
		c := newReaderCharger(f, kv, "a")
		c.caps = caps
		if caps {
			c.wait = 285 * time.Second
		}
		out := c.run()
		if out.reason != "network_error" || f.posts != 0 || clk.t.Sub(c.start) > 5*time.Second {
			t.Errorf("caps=%v: %+v posts=%d after %s", caps, out, f.posts, clk.t.Sub(c.start))
		}
		if rec, _ := findAttempt(kv, "a"); rec.Ref != "" {
			t.Errorf("caps=%v: left open: %+v", caps, rec)
		}
		// Back online: the next Pay simply runs.
		f.down = false
		retap(f, clk, time.Second, 2*time.Second)
		if out := runReader(t, newReaderCharger(f, kv, "a"), clk); !out.approved || f.charged() != 1 {
			t.Errorf("caps=%v, online again: %+v", caps, out)
		}
	}
	posts := 0
	kv := memKV{}
	g := &goCharge{clk: &fakeClock{t: time.Unix(1_700_000_000, 0)}, start: time.Unix(1_700_000_000, 0), kv: kv, affiliateKey: "aff",
		merchantCode: "M1", currency: "aud", readerID: "rdr_1", requestID: "g", amount: 1250,
		api: apiFunc(func(m, _ string, _ []byte) ([]byte, int, bool) {
			if m == "POST" {
				posts++
			}
			return nil, 0, false
		})}
	if out := g.run(); out.reason != "network_error" || posts != 0 || kv[attemptsKey] != "" {
		t.Errorf("Go: %+v posts=%d %v", out, posts, kv)
	}
}

// The connection drops with the start request: the reader may have the
// payment, so it is unknown, preview off too, and the next Pay finds it.
func TestLostStartIsUnknown(t *testing.T) {
	for _, caps := range []bool{false, true} {
		clk, f, kv := newWorld()
		f.tapAt = 26 * time.Second
		f.onCheckout = func() { f.down = true }
		f.startNetFail = true
		c := newReaderCharger(f, kv, "a")
		c.caps = caps
		if out := runReader(t, c, clk); out.reason != "outcome_unknown" {
			t.Errorf("caps=%v: %+v", caps, out)
		}
		// Still offline: still unknown, nothing new is sent.
		clk.sleep(10 * time.Second)
		c = newReaderCharger(f, kv, "a")
		c.caps = caps
		if out := runReader(t, c, clk); out.reason != "outcome_unknown" || len(f.checkouts) != 1 {
			t.Errorf("caps=%v, still offline: %+v", caps, out)
		}
		f.down = false
		c = newReaderCharger(f, kv, "a")
		c.caps = caps
		if out := runReader(t, c, clk); !out.approved || len(f.checkouts) != 1 {
			t.Errorf("caps=%v, online again: %+v checkouts=%d", caps, out, len(f.checkouts))
		}
	}
}

// A repeat of an open payment that stops before SumUp is asked (key removed,
// currency changed) says nothing about the first call; v0.45.0 would free it.
func TestEarlyDeclineOfAnOpenPaymentIsUnknown(t *testing.T) {
	kv := memKV{}
	putAttempt(kv, attemptEntry{ID: "open", Ref: "cl", At: 1})
	putAttempt(kv, attemptEntry{ID: "over"})
	for _, c := range []struct{ id, want string }{{"open", "outcome_unknown"}, {"over", "no_api_key"}, {"new", "no_api_key"}, {"", "no_api_key"}} {
		if got := earlySaleCode(kv, c.id, "no_api_key"); got != c.want {
			t.Errorf("%q: %q want %q", c.id, got, c.want)
		}
	}
}
