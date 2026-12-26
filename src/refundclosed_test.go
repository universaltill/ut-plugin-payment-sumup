package main

import (
	"encoding/json"
	"testing"
)

// ut-docs PR 8775: "approved" without sending only for a refund that can be tied
// to this same event id; closed_refunds carries the manager's decision.

func (w *till) payload(id string, amount int64) eventPayload {
	p := retryPayload(amount, origPayment{TransactionRef: "txn-1", Amount: 1250})
	p.EventID, p.Now = id, w.s.now
	if w.legs {
		p = perLeg(p)
	}
	return p
}

func (w *till) state(id string) string {
	rec, _, _ := refundsOf(w.kv, w.links).byID(id)
	if len(rec.Legs) > 0 {
		return rec.Legs[0].State
	}
	return rec.State
}

// closed runs refund id with what a manager decided about other refunds.
func (w *till) closed(id string, amount int64, closedJSON string) string {
	p := w.payload(id, amount)
	var in eventPayload
	if err := json.Unmarshal([]byte(`{"closed_refunds":`+closedJSON+`}`), &in); err != nil {
		w.t.Fatal(err)
	}
	p.ClosedRefunds = in.ClosedRefunds
	_, r := refundSale(w.s, testMerchant, w.kv, w.links, p)
	return r
}

func (w *till) wantClosed(id string, amount int64, closedJSON, code string, posts int, back int64) {
	w.t.Helper()
	if r := w.closed(id, amount, closedJSON); r != code || w.s.posts != posts || w.s.back("txn-1") != back {
		w.t.Errorf("legs=%v %s of %d closed=%s: %q posts=%d back=%d, want %q posts=%d back=%d", w.legs, id, amount, closedJSON, r, w.s.posts, w.s.back("txn-1"), code, posts, back)
	}
}

func TestOlderRefundIsNeverTheSuccessOfANewOne(t *testing.T) {
	for _, rows := range []bool{false, true} { // shown as an event, or as a history row
		bothShapes(t, func(w *till) {
			w.s.rows, w.s.lose = rows, 1
			w.want("e1", 500, declineRefundUnknown, 1, 500)
			w.s.now += 300
			for i := 0; i < 3; i++ {
				w.want("e2", 500, declineRefundNotSent, 1, 500)
			}
			w.want("e1", 500, "", 1, 500) // the older one, by its own retry
			w.want("e1", 500, "", 1, 500)
			w.want("e2", 500, "", 2, 1000) // now both are told: this one is a new refund
			w.want("e2", 500, "", 2, 1000)
		})
	}
	bothShapes(t, func(w *till) { // v1.13.0 record
		w.kv.put(refundsKey, []byte(`[{"id":"e1","ref":"txn-1","state":"sending"}]`))
		w.s.refunds["txn-1"] = []shopRefund{{500, sentUnix - 90*day, "REFUNDED"}}
		w.want("e2", 500, declineRefundNotSent, 0, 500)
	})
}

// "Nothing left" on a new refund of the whole payment: an older open one took
// it. The new id did nothing; the older one is settled by its own retry.
func TestNothingLeftIsNotTheSuccessOfANewRefund(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.hideEvents, w.s.lose = true, 1
		w.want("e1", 1250, declineRefundUnknown, 1, 1250)
		w.want("e2", 1250, declineRefundDenied, 2, 1250)
		w.want("e1", 1250, "", 3, 1250)
	})
	// Two whole refunds without an answer, one payout: neither can be told from
	// the other, so neither is approved.
	bothShapes(t, func(w *till) {
		w.s.hideEvents, w.s.lose, w.s.loseUnsent = true, 1, true
		w.want("e1", 1250, declineRefundUnknown, 1, 0)
		w.s.lose, w.s.loseUnsent = 1, false
		w.want("e2", 1250, declineRefundUnknown, 2, 1250)
		w.want("e1", 1250, declineRefundUnknown, 3, 1250)
		w.want("e2", 1250, declineRefundUnknown, 4, 1250)
	})
}

func TestManagerSaysRefunded(t *testing.T) {
	const yes = `[{"refund_id":"e1","decision":"refunded"}]`
	for name, world := range map[string]func(s *shopSumUp){
		"SumUp shows it":         func(s *shopSumUp) {},
		"SumUp does not show it": func(s *shopSumUp) { s.hideEvents = true },
		"SumUp says pending":     func(s *shopSumUp) { s.pending = true },
	} {
		bothShapes(t, func(w *till) {
			world(w.s)
			w.s.lose = 1
			w.refund("e1", 500)
			w.want("e2", 500, declineRefundNotSent, 1, 500)
			w.s.pending = false
			w.wantClosed("e2", 500, yes, "", 2, 1000)
			w.wantClosed("e3", 250, yes, "", 3, 1250) // the till repeats the list for 90 days
			if s := w.state("e1"); s != refundDone {
				t.Errorf("%s legs=%v: older refund is %q", name, w.legs, s)
			}
			w.want("e1", 500, "", 3, 1250)
		})
	}
}

func TestManagerSaysNotRefunded(t *testing.T) {
	const no = `[{"refund_id":"e1","decision":"not_refunded"}]`
	bothShapes(t, func(w *till) { // it never arrived
		w.s.lose, w.s.loseUnsent = 1, true
		w.refund("e1", 500)
		w.want("e2", 500, declineRefundNotSent, 1, 0)
		w.s.now += 300 // two minutes after the request SumUp shows what it has
		w.wantClosed("e2", 500, no, "", 2, 500)
		w.wantClosed("e1", 500, no, declineRefundUnknown, 2, 500) // a late repeat is not sent again
		w.wantClosed("e3", 500, no, "", 3, 1000)
	})
	bothShapes(t, func(w *till) { // SumUp shows that it did go back: never pay twice
		w.s.lose = 1
		w.refund("e1", 500)
		w.wantClosed("e2", 500, no, declineRefundNotSent, 1, 500)
		w.wantClosed("e2", 500, no, declineRefundNotSent, 1, 500)
		w.want("e1", 500, "", 1, 500)
	})
	bothShapes(t, func(w *till) { // still pending, or SumUp cannot be asked
		w.s.lose, w.s.pending = 1, true
		w.refund("e1", 500)
		w.wantClosed("e2", 500, no, declineRefundNotSent, 1, 500)
		w.s.unreadable = true
		w.wantClosed("e2", 500, no, declineRefundNotSent, 1, 500)
	})
}

// Only the named refund is decided, never the running one, and only by the two
// words of the contract.
func TestManagerDecisionIsForThatRefundOnly(t *testing.T) {
	for _, closed := range []string{
		`[{"refund_id":"other","decision":"not_refunded"}]`, `[{"refund_id":"other","decision":"refunded"}]`,
		`[{"refund_id":"e1","decision":"handled"}]`, `[{"refund_id":"e1"}]`, `[]`, `null`,
	} {
		bothShapes(t, func(w *till) {
			w.s.hideEvents, w.s.lose = true, 1
			w.refund("e1", 500)
			w.wantClosed("e2", 500, closed, declineRefundNotSent, 1, 500)
			if s := w.state("e1"); s != refundSending {
				t.Errorf("%s: older refund is %q", closed, s)
			}
		})
	}
	bothShapes(t, func(w *till) { // about the running id itself
		w.s.hideEvents, w.s.lose = true, 1
		w.refund("e1", 500)
		w.wantClosed("e1", 500, `[{"refund_id":"e1","decision":"not_refunded"}]`, declineRefundUnknown, 1, 500)
	})
}

// A record of v1.13.0 has no amount. A refund of 300 at SumUp is not the older
// request for 500, also after a new refund has looked at it. Nobody has booked
// those 300, so nothing is sent beside them.
func TestUndatedRecordIsNotSettledByAnotherAmount(t *testing.T) {
	w := newTill(t, newShop())
	w.kv.put(refundsKey, []byte(`[{"id":"e1","ref":"txn-1","state":"sending"}]`))
	w.s.refunds["txn-1"] = []shopRefund{{300, sentUnix - day, "REFUNDED"}}
	w.want("e2", 200, declineRefundNotSent, 0, 300)
	w.want("e1", 500, declineRefundUnknown, 0, 300)
}

// A whole refund sent again finds nothing left. Beside it only refunds that
// never went through (void): it was this one, approved. The open part refund
// that the whole one passed is void afterwards, so it blocks nothing more.
func TestWholeRefundAloneIsSettledByNothingLeft(t *testing.T) {
	w := newTill(t, newShop())
	st := refundsOf(w.kv, w.links)
	st.save(refundRecord{ID: "e0", Ref: "txn-1", State: refundVoid, Amount: 300, At: sentUnix})
	st.save(refundRecord{ID: "e1", Ref: "txn-1", State: refundSending, Amount: 1250, At: sentUnix})
	w.s.hideEvents = true
	w.s.refunds["txn-1"] = []shopRefund{{1250, sentUnix, "REFUNDED"}}
	w.want("e1", 1250, "", 1, 1250)

	w = newTill(t, newShop())
	st = refundsOf(w.kv, w.links)
	st.save(refundRecord{ID: "e0", Ref: "txn-1", State: refundSending, Amount: 300, At: sentUnix})
	st.save(refundRecord{ID: "e1", Ref: "txn-1", State: refundSending, Amount: 1250, At: sentUnix})
	w.want("e1", 1250, "", 1, 1250) // SumUp shows neither: the whole one is sent again and taken
	if s := w.state("e0"); s != refundVoid {
		t.Errorf("the passed part refund is %q", s)
	}
	w.want("e3", 300, declineRefundDenied, 2, 1250) // nothing is left, and SumUp says so
}

// Records that cannot be read count as an open refund everywhere.
func TestUnreadableRecordsBlockAndAreNeverAlone(t *testing.T) {
	b := newFakeBlobs()
	b.deny = true
	st := refundsOf(memKV{}, linkStore{blobs: b})
	if !st.foundUntold("e", "txn-1") || st.alone("e", "txn-1") || !st.openBeside("e", "txn-1", nil) {
		t.Error("unreadable records were taken as none")
	}
}
