package main

import (
	"errors"
	"strings"
	"testing"
)

// ut-docs payment-provider-contract.md, closed_refunds and refunded_amount: a new
// refund is never answered from an older one, and it is sent only when SumUp shows
// that the older one was not made and is not pending, whatever the amounts.

// after runs refund id with the decision about e1 ("" = none) and what the till
// has booked on the payment (nil = it does not say).
func (w *till) after(id string, amount int64, decision string, booked *int64) string {
	p := w.payload(id, amount)
	for _, d := range strings.Fields(decision) {
		p.ClosedRefunds = append(p.ClosedRefunds, closedRefund{RefundID: "e1", Decision: d})
	}
	p.OriginalPayments[0].RefundedAmount = booked
	_, r := refundSale(w.s, testMerchant, w.kv, w.links, p)
	return r
}

func minorPtr(n int64) *int64 { return &n }

func TestANewRefundAfterAnOlderOne(t *testing.T) {
	const no, yes = "not_refunded", "refunded"
	for _, c := range []struct {
		name     string
		made     bool
		decision string
		amount   int64
		booked   *int64
		want     string
		back     int64
	}{
		{"made, not refunded, same amount", true, no, 500, nil, declineRefundNotSent, 500},
		{"made, not refunded, smaller", true, no, 300, nil, declineRefundNotSent, 500},
		{"made, not refunded, larger", true, no, 700, nil, declineRefundNotSent, 500},
		{"made, not refunded, smaller, booked 0", true, no, 300, minorPtr(0), declineRefundNotSent, 500},
		{"made, not refunded, booked less", true, no, 300, minorPtr(499), declineRefundNotSent, 500},
		{"made, not refunded, the whole payment", true, no, 1250, minorPtr(0), declineRefundNotSent, 500},
		{"made, both decisions", true, yes + " " + no, 300, nil, declineRefundNotSent, 500},
		{"made, both decisions, other order", true, no + " " + yes, 300, nil, declineRefundNotSent, 500},
		{"made, no decision, same amount", true, "", 500, nil, declineRefundNotSent, 500},
		{"made, no decision, another amount", true, "", 300, nil, declineRefundNotSent, 500},
		{"made, no decision, another amount, booked 0", true, "", 300, minorPtr(0), declineRefundNotSent, 500},
		{"made, no decision, the whole payment", true, "", 1250, nil, declineRefundNotSent, 500},
		{"made, no decision, booked", true, "", 500, minorPtr(500), "", 1000},
		{"made, no decision, booked, another amount", true, "", 300, minorPtr(500), "", 800},
		{"made, refunded, same amount", true, yes, 500, nil, "", 1000},
		{"made, refunded, another amount", true, yes, 300, minorPtr(500), "", 800},
		{"not made, not refunded, same amount", false, no, 500, nil, "", 500},
		{"not made, not refunded, another amount", false, no, 300, minorPtr(0), "", 300},
		{"not made, no decision, another amount", false, "", 300, minorPtr(0), declineRefundNotSent, 0},
	} {
		for _, rows := range []bool{false, true} {
			bothShapes(t, func(w *till) {
				w.s.rows, w.s.lose, w.s.loseUnsent = rows, 1, !c.made
				w.refund("e1", 500)
				w.s.now += 300
				posts := w.s.posts
				for _, id := range []string{"e2", "e3"} { // again, with the state the first try left
					if r := w.after(id, c.amount, c.decision, c.booked); r != c.want || w.s.back("txn-1") != c.back || c.want != "" && w.s.posts != posts {
						t.Errorf("%s, rows=%v legs=%v %s: told %q with %d paid, want %q with %d", c.name, rows, w.legs, id, r, w.s.back("txn-1"), c.want, c.back)
					}
					if c.want == "" {
						break
					}
				}
			})
		}
	}
}

// What SumUp does not say is no proof that nothing went back.
func TestNotRefundedNeedsAClearAnswer(t *testing.T) {
	made := func(f func(s *shopSumUp)) func(s *shopSumUp) { return f }
	for name, c := range map[string]struct {
		world func(s *shopSumUp)
		want  string
	}{
		"only the total changed":         {made(func(s *shopSumUp) { s.hideEvents = true }), declineRefundNotSent},
		"no refund shown, total null":    {made(func(s *shopSumUp) { s.hideEvents, s.refunded = true, "null" }), declineRefundNotSent},
		"no refund shown, total missing": {made(func(s *shopSumUp) { s.hideEvents, s.refunded = true, "-" }), declineRefundNotSent},
		"not made, total null":           {func(s *shopSumUp) { s.loseUnsent, s.refunded = true, "null" }, declineRefundNotSent},
		"no history":                     {made(func(s *shopSumUp) { s.hideEvents, s.noHistory = true, true }), declineRefundNotSent},
		"not readable":                   {made(func(s *shopSumUp) { s.unreadable = true }), declineRefundNotSent},
		"pending":                        {made(func(s *shopSumUp) { s.pending = true }), declineRefundNotSent},
		"a row without an amount": {made(func(s *shopSumUp) {
			s.row = func(int, shopRefund) string { return refundRowJSON("r", "CODE-txn-1", "null", sentUnix, "SUCCESSFUL") }
		}), declineRefundNotSent},
		"a row ten minutes later": {made(func(s *shopSumUp) {
			s.row = func(int, shopRefund) string {
				return refundRowJSON("r", "CODE-txn-1", "-5.00", sentUnix+600, "SUCCESSFUL")
			}
		}), declineRefundNotSent},
		"shown with another amount": {made(func(s *shopSumUp) {
			s.row = func(int, shopRefund) string { return refundRowJSON("r", "CODE-txn-1", "-4.90", sentUnix, "SUCCESSFUL") }
		}), declineRefundNotSent},
		"failed at SumUp, and the total is 0": {func(s *shopSumUp) { s.loseUnsent = true }, ""},
	} {
		bothShapes(t, func(w *till) {
			w.s.lose = 1
			c.world(w.s)
			w.refund("e1", 500)
			w.s.now += 300
			back := w.s.back("txn-1")
			if r := w.after("e2", 300, "not_refunded", nil); r != c.want || r != "" && w.s.back("txn-1") != back {
				t.Errorf("%s, legs=%v: told %q, %d paid", name, w.legs, r, w.s.back("txn-1"))
			}
		})
	}
}

// Right after the request SumUp may not show it yet.
func TestNotRefundedTooEarlyIsNotSent(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.lose, w.s.loseUnsent = 1, true
		w.refund("e1", 500)
		w.s.now += 119
		if r := w.after("e2", 300, "not_refunded", nil); r != declineRefundNotSent {
			t.Errorf("legs=%v at once: %q", w.legs, r)
		}
		w.s.now += 2
		if r := w.after("e2", 300, "not_refunded", nil); r != "" || w.s.back("txn-1") != 300 {
			t.Errorf("legs=%v two minutes later: %q", w.legs, r)
		}
	})
}

// The till repeats the decision for 90 days, and every time it is asked again.
func TestTheDecisionIsCheckedOnEveryCall(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.lose, w.s.loseUnsent = 1, true
		w.refund("e1", 500)
		for _, id := range []string{"e2", "e3"} {
			w.s.now += 300
			if r := w.after(id, 300, "not_refunded", nil); r != "" {
				t.Errorf("legs=%v %s: a right decision blocks: %q", w.legs, id, r)
			}
		}
		// It turns up after all.
		w.s.refunds["txn-1"] = append(w.s.refunds["txn-1"], shopRefund{500, w.s.now, "REFUNDED"})
		w.s.now += 300
		for _, booked := range []*int64{nil, minorPtr(600)} {
			if r := w.after("e4", 100, "not_refunded", booked); r != declineRefundNotSent || w.s.back("txn-1") != 1100 {
				t.Errorf("legs=%v: it shows now: %q", w.legs, r)
			}
		}
		if r := w.after("e5", 100, "not_refunded", minorPtr(1100)); r != "" {
			t.Errorf("legs=%v: all booked: %q", w.legs, r)
		}
	})
}

// The plugin was installed again, or the refund went to another payment.
func TestNotRefundedWithoutARecordOrOnAnotherPayment(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.refunds["txn-1"] = []shopRefund{{500, sentUnix, "REFUNDED"}}
		w.s.now += 300
		if r := w.after("e2", 300, "not_refunded", nil); r != declineRefundNotSent {
			t.Errorf("legs=%v, no record: %q", w.legs, r)
		}
		if r := w.after("e3", 300, "not_refunded", minorPtr(500)); r != "" {
			t.Errorf("legs=%v, no record, all booked: %q", w.legs, r)
		}
	})
	for _, legs := range []bool{false, true} {
		s := newShop()
		s.captured["txn-2"] = 1250
		w := newTill(t, s)
		w.s.lose = 1
		w.refund("e1", 500)
		w.s.now += 300
		p := retryPayload(300, origPayment{TransactionRef: "txn-2", Amount: 1250})
		p.EventID, p.Now = "e2", w.s.now
		p.ClosedRefunds = []closedRefund{{RefundID: "e1", Decision: "not_refunded"}}
		if legs {
			p = perLeg(p)
		}
		if _, r := refundSale(s, testMerchant, w.kv, w.links, p); r != declineRefundNotSent || s.back("txn-2") != 0 {
			t.Errorf("legs=%v, another payment: %q, %d", legs, r, s.back("txn-2"))
		}
	}
}

// The first half of a split refund was made, the second was not. "Not refunded"
// is wrong for the half that was.
func TestNotRefundedAboutAHalfMadeSplit(t *testing.T) {
	s := newShop()
	s.captured["txn-2"] = 1250
	w := newTill(t, s)
	a, b := int64(500), int64(400)
	p := retryPayload(900, origPayment{TransactionRef: "txn-1", Amount: 1250, RefundAmount: &a}, origPayment{TransactionRef: "txn-2", Amount: 1250, RefundAmount: &b})
	p.EventID, p.Now = "e1", s.now
	s.onPost = func() { s.onPost = func() { s.lose, s.loseUnsent = 1, true } }
	if _, r := refundSale(s, testMerchant, w.kv, w.links, p); r == "" || s.back("txn-1") != 500 || s.back("txn-2") != 0 {
		t.Fatalf("setup: %q", r)
	}
	s.now += 300
	if r := w.after("e2", 100, "not_refunded", nil); r != declineRefundNotSent || s.back("txn-1") != 500 {
		t.Errorf("%q, %d", r, s.back("txn-1"))
	}
	if r := w.after("e3", 100, "not_refunded", minorPtr(500)); r != "" {
		t.Errorf("the till has booked that half: %q", r)
	}
}

// A finished refund is answered from its own record, whatever the list says.
func TestARepeatIsNotStoppedByAClosedRefund(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.want("e2", 300, "", 1, 300)
		w.s.refunds["txn-1"] = append(w.s.refunds["txn-1"], shopRefund{500, w.s.now, "REFUNDED"})
		if r := w.after("e2", 300, "not_refunded", nil); r != "" || w.s.posts != 1 {
			t.Errorf("legs=%v: %q", w.legs, r)
		}
	})
}

// SumUp showed the lost refund before and leaves it out now: that is no proof
// that it was not made, and an event that another refund has claimed is told.
func TestARefundSumUpOnceShowed(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.lose = 1
		w.refund("e1", 500)
		w.s.now += 300
		if r := w.after("e2", 300, "", nil); r != declineRefundNotSent || w.state("e1") != refundFound {
			t.Fatalf("setup: %q, %s", r, w.state("e1"))
		}
		w.s.hideEvents, w.s.refunded = true, "0"
		for _, d := range []string{"not_refunded", ""} {
			for _, booked := range []*int64{nil, minorPtr(0)} {
				if r := w.after("e2", 300, d, booked); r != declineRefundNotSent {
					t.Errorf("legs=%v %q: %q", w.legs, d, r)
				}
			}
		}
	})
}

// A decision that cannot be written down sends nothing.
func TestNotRefundedNeedsItsRecordWritten(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.lose, w.s.loseUnsent = 1, true
		w.refund("e1", 500)
		w.s.now += 300
		b := w.links.blobs.(*fakeBlobs)
		b.deny = true
		if r := w.after("e2", 300, "not_refunded", nil); r == "" || w.s.posts != 1 {
			t.Errorf("legs=%v: %q", w.legs, r)
		}
	})
}

// A demo payment needs no key, no merchant code and no question to SumUp.
func TestADemoRefundIsNotStoppedByAClosedOne(t *testing.T) {
	w := newTill(t, newShop())
	p := retryPayload(300, origPayment{TransactionRef: demoRefPrefix + "1", Amount: 1250})
	p.EventID, p.ClosedRefunds = "e2", []closedRefund{{RefundID: "e1", Decision: "not_refunded"}}
	if _, r := refundSale(nil, "", w.kv, w.links, p); r != "" {
		t.Errorf("demo: %q", r)
	}
	p.OriginalPayments[0].TransactionRef = "txn-1"
	if _, r := refundSale(nil, "", w.kv, w.links, p); r == "" {
		t.Error("a real one without a key was approved")
	}
}

func TestNotRefundedOddCases(t *testing.T) {
	bothShapes(t, func(w *till) { // pending, though the till has booked as much
		w.s.lose, w.s.pending = 1, true
		w.refund("e1", 500)
		w.s.now += 300
		for _, d := range []string{"not_refunded", ""} {
			if r := w.after("e2", 300, d, minorPtr(500)); r != declineRefundNotSent {
				t.Errorf("legs=%v pending %q: %q", w.legs, d, r)
			}
		}
	})
	bothShapes(t, func(w *till) { // found before, and a pending one beside it now
		w.s.lose = 1
		w.refund("e1", 500)
		w.s.now += 300
		w.after("e2", 300, "", nil)
		w.s.refunds["txn-1"] = append(w.s.refunds["txn-1"], shopRefund{100, w.s.now, "REFUND_PENDING"})
		if r := w.after("e2", 300, "", minorPtr(600)); r != declineRefundNotSent {
			t.Errorf("legs=%v found and pending: %q", w.legs, r)
		}
	})
	bothShapes(t, func(w *till) { // the same, seen for the first time
		w.s.lose = 1
		w.refund("e1", 500)
		w.s.now += 300
		w.s.refunds["txn-1"] = append(w.s.refunds["txn-1"], shopRefund{100, w.s.now, "REFUND_PENDING"})
		if r := w.after("e2", 300, "", minorPtr(600)); r != declineRefundNotSent {
			t.Errorf("legs=%v made and pending: %q", w.legs, r)
		}
	})
	bothShapes(t, func(w *till) { // the till's clock was five minutes ahead, and is right now
		w.s.lose, w.s.loseUnsent = 1, true
		w.s.now += 300
		w.refund("e1", 500)
		w.s.now -= 300
		if r := w.after("e2", 300, "not_refunded", nil); r != declineRefundNotSent {
			t.Errorf("legs=%v clock: %q", w.legs, r)
		}
		w.s.now += 120
		if r := w.after("e2", 300, "not_refunded", nil); r != "" {
			t.Errorf("legs=%v clock, two minutes later: %q", w.legs, r)
		}
	})
	bothShapes(t, func(w *till) { // the history says less than the refunds it lists
		w.s.lose, w.s.refunded = 1, "0"
		w.refund("e1", 500)
		w.s.now += 300
		if r := w.after("e2", 300, "not_refunded", nil); r != declineRefundNotSent {
			t.Errorf("legs=%v total 0 beside a refund: %q", w.legs, r)
		}
	})
	bothShapes(t, func(w *till) { // v1.14.0 recorded the money of e0 under another id
		st := refundsOf(w.kv, w.links)
		st.save(refundRecord{ID: "e0", Ref: "txn-1", State: refundTaken, Amount: 500, At: sentUnix - day, Ev: 100})
		w.s.refunds["txn-1"] = []shopRefund{{500, sentUnix - day, "REFUNDED"}}
		if r := w.after("e2", 300, "not_refunded", nil); r != "" {
			t.Errorf("legs=%v taken: %q", w.legs, r)
		}
	})
	w := newTill(t, newShop()) // only about itself
	w.s.refunds["txn-1"] = []shopRefund{{100, sentUnix - day, "REFUNDED"}}
	if r := w.after("e1", 300, "not_refunded", nil); r != "" {
		t.Errorf("about itself: %q", r)
	}
	p := w.payload("reversal:a", 300) // a reversal compares nothing
	p.Reversal, p.OriginalPayments[0].RefundedAmount = true, minorPtr(400)
	if bookedOn(p, "txn-1") != -1 {
		t.Error("refunded_amount was read for a reversal")
	}
}

// The record of the closed refund cannot be ended: nothing is sent.
type noVoid struct{ *fakeBlobs }

func (b noVoid) put(name string, v []byte) error {
	if strings.Contains(string(v), `"void"`) {
		return errors.New("storage full")
	}
	return b.fakeBlobs.put(name, v)
}

func TestNotRefundedIsNotSentWhenItsEndCannotBeSaved(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.lose, w.s.loseUnsent = 1, true
		w.refund("e1", 500)
		w.s.now += 300
		w.links.blobs = noVoid{w.links.blobs.(*fakeBlobs)}
		if r := w.after("e2", 500, "not_refunded", nil); r != declineRefundNotSent || w.s.posts != 1 {
			t.Errorf("legs=%v: %q", w.legs, r)
		}
	})
}
