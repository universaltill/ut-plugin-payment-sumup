package main

import (
	"fmt"
	"strings"
	"testing"
)

// An older open refund of the same sale (review of PR 38): on another card, on a
// clock that was wrong, and one that was never made. No released till sends a
// decision or what it has booked.

// on runs refund id of amount on payment ref of sale. others are more payments
// that the till names.
func (w *till) on(ref, sale, id string, amount int64, others ...origPayment) string {
	p := retryPayload(amount, append([]origPayment{{TransactionRef: ref, Amount: 1250}}, others...)...)
	p.EventID, p.Now, p.OriginalSaleID = id, w.s.now, sale
	if w.legs {
		p = perLeg(p)
	}
	_, r := refundSale(w.s, testMerchant, w.kv, w.links, p)
	return r
}

// lostTill has refund e1 of 500 on txn-1 of sale without an answer.
func (w *till) lose(made bool, sale string) *till {
	w.s.captured["txn-2"], w.s.captured["txn-3"] = 1250, 1250
	w.s.lose, w.s.loseUnsent = 1, !made
	if r := w.on("txn-1", sale, "e1", 500); r != declineRefundUnknown {
		w.t.Fatalf("setup: %q", r)
	}
	return w
}

// counted counts the calls to SumUp.
type counted struct {
	sumupAPI
	n int
}

func (c *counted) call(method, path string, body []byte) ([]byte, int, bool) {
	c.n++
	return c.sumupAPI.call(method, path, body)
}

func (w *till) calls(ref, sale, id string, amount int64) (reason string, n int) {
	p := retryPayload(amount, origPayment{TransactionRef: ref, Amount: 1250})
	p.EventID, p.Now, p.OriginalSaleID = id, w.s.now, sale
	if w.legs {
		p = perLeg(p)
	}
	c := &counted{sumupAPI: w.s}
	_, reason = refundSale(c, testMerchant, w.kv, w.links, p)
	return reason, c.n
}

// U1: 500 made on one card, no decision, then 500 on the other card.
func TestAnOlderRefundOnAnotherCardOfTheSaleBlocks(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.lose(true, "sale-1")
		for _, wait := range []int64{0, 3600, 60 * day} {
			w.s.now += wait
			if r := w.on("txn-2", "sale-1", "e2", 500); r != declineRefundNotSent || w.s.back("txn-2") != 0 {
				t.Errorf("legs=%v %d s later: %q, %d paid", w.legs, wait, r, w.s.back("txn-2"))
			}
		}
		p := retryPayload(500, origPayment{TransactionRef: "txn-2", Amount: 1250})
		p.EventID, p.Now, p.ClosedRefunds = "e3", w.s.now, []closedRefund{{RefundID: "e1", Decision: "refunded"}}
		if w.legs {
			p = perLeg(p)
		}
		if _, r := refundSale(w.s, testMerchant, w.kv, w.links, p); r != "" || w.s.back("txn-2") != 500 {
			t.Errorf("legs=%v closed as refunded: %q", w.legs, r)
		}
	})
	bothShapes(t, func(w *till) {
		w.lose(false, "sale-1")
		w.s.now += 599
		if r := w.on("txn-2", "sale-1", "e2", 500); r != declineRefundNotSent {
			t.Errorf("legs=%v never made, too early: %q", w.legs, r)
		}
		w.s.now++
		w.s.unreadable = true
		if r := w.on("txn-2", "sale-1", "e2", 500); r != declineRefundNotSent {
			t.Errorf("legs=%v not readable: %q", w.legs, r)
		}
		w.s.unreadable = false
		if r := w.on("txn-2", "sale-1", "e2", 500); r != "" || w.s.back("txn-1") != 0 || w.s.back("txn-2") != 500 {
			t.Errorf("legs=%v never made: %q, %d and %d", w.legs, r, w.s.back("txn-1"), w.s.back("txn-2"))
		}
		if r := w.on("txn-1", "sale-1", "e1", 500); r != declineRefundUnknown || w.s.back("txn-1") != 0 {
			t.Errorf("legs=%v the old one again: %q", w.legs, r)
		}
	})
}

// Other sales are not stopped, and nothing more is asked at SumUp for them.
func TestAnOpenRefundStopsNoOtherSale(t *testing.T) {
	bothShapes(t, func(w *till) {
		_, normal := w.calls("txn-1", "sale-0", "e0", 500)
		if normal != 2 { // does SumUp answer, refund
			t.Errorf("legs=%v: a normal refund makes %d calls", w.legs, normal)
		}
		for _, old := range []string{"sale-1", ""} { // "": a record from before v1.14.3
			for _, this := range []string{"sale-2", ""} {
				w := newTill(t, newShop())
				w.lose(true, old)
				w.links.blobs.put("rf-damaged", []byte("{"))
				if r, n := w.calls("txn-2", this, "e2", 500); r != "" || n != normal {
					t.Errorf("%q beside %q: %q with %d calls, a normal one makes %d", this, old, r, n, normal)
				}
			}
		}
	})
	bothShapes(t, func(w *till) {
		w.lose(false, "sale-1")
		w.s.now += day
		w.links.blobs.put(recordName("e1"), []byte("{"))
		if r := w.on("txn-2", "sale-1", "e2", 500); r != declineRefundNotSent {
			t.Errorf("legs=%v a damaged record of the sale: %q", w.legs, r)
		}
	})
	// The old list of v1.13.0: a damaged file of one of its refunds.
	for _, list := range []string{
		`[{"id":"e1","ref":"txn-1","state":"done"}]`,
		`[{"id":"e1","ref":"","state":"legs","legs":[{"ref":"txn-1","amount":5,"state":"done"}]}]`,
	} {
		bothShapes(t, func(w *till) {
			w.s.captured["txn-2"] = 1250
			w.kv.put(refundsKey, []byte(list))
			w.links.blobs.put(recordName("e1"), []byte("{"))
			for _, sale := range []string{"sale-2", ""} {
				if r := w.on("txn-2", sale, "e2"+sale, 500); r != "" {
					t.Errorf("legs=%v another payment, sale %q: %q", w.legs, sale, r)
				}
			}
			w.s.refunded = "null"
			if r := w.on("txn-1", "sale-1", "e3", 500); r != declineRefundNotSent {
				t.Errorf("legs=%v its own payment: %q", w.legs, r)
			}
		})
	}
}

// A demo payment of the same sale needs no question to SumUp.
func TestADemoRefundIsNotStoppedByAnOlderOneOfTheSale(t *testing.T) {
	w := newTill(t, newShop()).lose(true, "sale-1")
	p := retryPayload(300, origPayment{TransactionRef: demoRefPrefix + "1", Amount: 1250})
	p.EventID, p.Now = "e2", w.s.now
	if _, r := refundSale(nil, "", w.kv, w.links, p); r != "" {
		t.Errorf("%q", r)
	}
}

// A record from before v1.14.3 names no sale. It counts on its own payment, and for
// the sale once it was repeated.
func TestARecordWithoutASale(t *testing.T) {
	w := newTill(t, newShop()).lose(true, "")
	w.s.now += 3600
	a, b := int64(400), int64(100)
	p := retryPayload(500, origPayment{TransactionRef: "txn-2", Amount: 1250, RefundAmount: &a}, origPayment{TransactionRef: "txn-3", Amount: 1250, RefundAmount: &b})
	p.EventID, p.Now = "e2", w.s.now
	if _, r := refundSale(w.s, testMerchant, w.kv, w.links, p); r != "" {
		t.Errorf("a payment that nobody names: %q", r)
	}
	bothShapes(t, func(w *till) {
		w.lose(false, "")
		w.s.now += 30
		if r := w.on("txn-1", "sale-1", "e1", 500); r != declineRefundUnknown {
			t.Fatalf("setup: %q", r)
		}
		if r := w.on("txn-2", "sale-1", "e2", 500); r != declineRefundNotSent {
			t.Errorf("legs=%v after a repeat the sale is known: %q", w.legs, r)
		}
	})
}

// U2: the clock was ahead at the first refund and was put right.
func TestAClockThatWasAheadBlocksOnlyForTheWait(t *testing.T) {
	for _, ahead := range []int64{1, 121, 300, 30 * day} {
		for _, decision := range []string{"", "not_refunded"} {
			for _, made := range []bool{false, true} {
				bothShapes(t, func(w *till) {
					real := w.s.now
					w.s.now += ahead
					w.lose(made, "sale-1")
					if made {
						w.s.refunds["txn-1"][0].at = real
						w.s.hideEvents, w.s.refunded = true, "0" // SumUp does not show it yet
					}
					w.s.now = real
					if r := w.after("e2", 300, decision, nil); r != declineRefundNotSent {
						t.Errorf("legs=%v %d ahead %q made=%v at once: %q", w.legs, ahead, decision, made, r)
					}
					wait := map[string]int64{"": 600, "not_refunded": 120}[decision]
					w.s.now = real + wait - 1
					if r := w.after("e2", 300, decision, nil); r != declineRefundNotSent {
						t.Errorf("legs=%v %d ahead %q made=%v too early: %q", w.legs, ahead, decision, made, r)
					}
					w.s.hideEvents, w.s.refunded = false, ""
					w.s.now = real + wait
					want := map[bool]string{true: declineRefundNotSent}[made]
					if r := w.after("e2", 300, decision, nil); r != want {
						t.Errorf("legs=%v %d ahead %q made=%v after the wait: %q", w.legs, ahead, decision, made, r)
					}
				})
			}
		}
	}
}

// U4: never made, no decision, another amount.
func TestARefundThatWasNeverMadeDoesNotBlockWithoutEnd(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.lose(false, "sale-1")
		w.s.now += 599
		w.want("e2", 300, declineRefundNotSent, 1, 0)
		w.s.now++
		var logged []string
		old := logHook
		logHook = func(m string) { logged = append(logged, m) }
		for _, total := range []string{"null", "-"} {
			w.s.refunded = total
			logged = nil
			w.want("e2", 300, declineRefundNotSent, 1, 0)
			if !strings.Contains(strings.Join(logged, "\n"), "does not say how much") {
				t.Errorf("legs=%v total %s: log %q", w.legs, total, logged)
			}
		}
		logHook = old
		w.s.refunded = "1.00" // money that nobody knows
		w.want("e2", 300, declineRefundNotSent, 1, 0)
		w.s.refunded = ""
		w.want("e2", 300, "", 2, 300)
		w.want("e1", 500, declineRefundUnknown, 2, 300)
		w.want("e3", 100, "", 3, 400)
	})
	for name, world := range map[string]func(s *shopSumUp){
		"no history":             func(s *shopSumUp) { s.noHistory = true },
		"a row without a status": func(s *shopSumUp) { s.refunds["txn-1"] = []shopRefund{{500, sentUnix, "PENDING"}} },
		"an unreadable row an hour later": func(s *shopSumUp) {
			s.refunds["txn-1"] = []shopRefund{{0, sentUnix, "FAILED"}}
			s.row = func(int, shopRefund) string {
				return refundRowJSON("r", "CODE-txn-1", "null", sentUnix+3600, "SUCCESSFUL")
			}
		},
		"a row without an amount": func(s *shopSumUp) {
			s.refunds["txn-1"] = []shopRefund{{0, sentUnix, "FAILED"}}
			s.row = func(int, shopRefund) string { return refundRowJSON("r", "CODE-txn-1", "null", sentUnix, "SUCCESSFUL") }
		},
	} {
		bothShapes(t, func(w *till) {
			w.lose(false, "sale-1")
			world(w.s)
			w.s.now += 10 * day
			if r := w.refund("e2", 300); r != declineRefundNotSent || w.s.posts != 1 {
				t.Errorf("legs=%v %s: %q", w.legs, name, r)
			}
		})
	}
}

// A split refund of which nothing was made, and one of which the first half was.
func TestAnOpenSplitRefundDoesNotBlockWithoutEnd(t *testing.T) {
	for _, half := range []string{"nothing", "first made", "first lost and made"} {
		w := newTill(t, newShop())
		s := w.s
		s.captured["txn-2"] = 1250
		split := func(id string, a, b int64) string {
			p := retryPayload(a+b, origPayment{TransactionRef: "txn-1", Amount: 1250, RefundAmount: &a}, origPayment{TransactionRef: "txn-2", Amount: 1250, RefundAmount: &b})
			p.EventID, p.Now = id, s.now
			_, r := refundSale(s, testMerchant, w.kv, w.links, p)
			return r
		}
		switch half {
		case "nothing":
			s.lose, s.loseUnsent = 1, true
		case "first made":
			s.onPost = func() { s.onPost = func() { s.lose, s.loseUnsent = 1, true } }
		default:
			s.lose = 1
		}
		if r := split("e1", 500, 400); r != declineRefundUnknown {
			t.Fatalf("setup: %q", r)
		}
		s.now += 600
		want := map[string]string{"first lost and made": declineRefundNotSent}[half]
		if r := split("e2", 90, 80); r != want || want != "" && s.back("txn-2") != 0 {
			t.Errorf("%s: %q, %d and %d", half, r, s.back("txn-1"), s.back("txn-2"))
		}
	}
}

func TestOfTwoDecisionsTheCarefulOneCounts(t *testing.T) {
	for _, order := range [][]string{{"refunded", "not_refunded"}, {"not_refunded", "refunded"}} {
		var l []closedRefund
		for _, d := range order {
			l = append(l, closedRefund{RefundID: "e1", Decision: d})
		}
		if got := fmt.Sprint(decisions(l)); got != "map[e1:not_refunded]" {
			t.Errorf("%v: %s", order, got)
		}
	}
}
