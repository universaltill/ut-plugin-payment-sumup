package main

import (
	"strings"
	"testing"
)

// Independent review of PR 35 (2026-12-24): the till reads every refund code
// except refund_partial and (refund_)outcome_unknown as "declined, nothing
// sent" and lets the cashier start a NEW refund. So a refund request without a
// definite answer must never end in another code.

func noAnswers() map[string]func(int) (string, int, bool) {
	at := func(st int) func(int) (string, int, bool) {
		return func(int) (string, int, bool) { return `{"title":"x"}`, st, true }
	}
	return map[string]func(int) (string, int, bool){
		"lost": lost, "500": at(500), "503": at(503), "302": at(302), "408": at(408), "status 0": at(0),
	}
}

func perLeg(p eventPayload) eventPayload {
	a := p.Amount
	p.OriginalPayments = append([]origPayment(nil), p.OriginalPayments...)
	p.OriginalPayments[0].RefundAmount = &a
	return p
}

func TestRefundWithoutADefiniteAnswerIsUnknown(t *testing.T) {
	for name, reply := range noAnswers() {
		for _, amount := range []int64{500, 1250} { // part, full
			for _, legs := range []bool{false, true} {
				api := &proofSumUp{postReply: reply, events: "[]"}
				kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
				p := proofPayload(amount)
				if legs {
					p = perLeg(p)
				}
				for try := 1; try <= 3; try++ { // a full refund is resent and lost again
					if id, r := refundSale(api, testMerchant, kv, links, p); id != "" || r != declineRefundUnknown {
						t.Errorf("%s amount=%d legs=%v try %d: (%q,%q), want %s", name, amount, legs, try, id, r, declineRefundUnknown)
					}
				}
				if len(loadRefundRecords(kv)) != 1 {
					t.Errorf("%s amount=%d legs=%v: the record must stay: %v", name, amount, legs, kv)
				}
				want := map[int64]int{500: 1, 1250: 3}[amount]
				if api.posts != want {
					t.Errorf("%s amount=%d legs=%v: %d posts, want %d", name, amount, legs, api.posts, want)
				}
			}
		}
	}
}

// The second leg gets no answer after the first is done: "the rest failed"
// (refund_partial) would be a guess.
func TestLostSecondLegIsUnknownNotPartial(t *testing.T) {
	api := newLegFake(map[string]int64{"txn-A": 3000, "txn-B": 2000})
	api.dropReply["txn-B"] = 1
	kv, links := legEnv()
	p := lp(4000, "e1", leg("txn-A", 3000, 0, ra(3000)), leg("txn-B", 2000, 0, ra(1000)))
	if _, r := refundSale(api, testMerchant, kv, links, p); r != declineRefundUnknown {
		t.Fatalf("got %q", r)
	}
	if api.refunded["txn-B"] != 1000 {
		t.Fatalf("refunded %v", api.refunded)
	}
}

// v1.13.0 told the till "declined" after a lost reply, so the till may come
// with a NEW refund id for the same payment. It must not pay twice.
func TestNewRefundIDAfterALostRefundNeverPaysTwice(t *testing.T) {
	one := func(amount int64, id string, legs bool) eventPayload {
		p := retryPayload(amount, origPayment{TransactionRef: "txn-1", Amount: 1250})
		p.EventID = id
		if legs {
			p = perLeg(p)
		}
		return p
	}
	for _, c := range []struct {
		name          string
		first, second eventPayload
	}{
		{"part, same amount", one(500, "e1", false), one(500, "e2", false)},
		{"part, another amount", one(500, "e1", false), one(600, "e2", false)},
		{"per leg", one(500, "e1", true), one(500, "e2", true)},
		{"whole then per leg", one(500, "e1", false), one(500, "e2", true)},
		{"per leg then whole", one(500, "e1", true), one(500, "e2", false)},
		{"no id on the second", one(500, "e1", false), one(500, "", false)},
	} {
		api := newLedger(1, map[string]int64{"txn-1": 1250})
		kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
		refundSale(api, testMerchant, kv, links, c.first)
		before := kv[refundsKey]
		if id, r := refundSale(api, testMerchant, kv, links, c.second); id != "" || r != declineRefundUnknown {
			t.Errorf("%s: new id got (%q,%q)", c.name, id, r)
		}
		if api.refunded["txn-1"] != 500 || len(api.bodies) != 1 {
			t.Errorf("%s: customer got %d in %d requests", c.name, api.refunded["txn-1"], len(api.bodies))
		}
		if kv[refundsKey] != before {
			t.Errorf("%s: the first refund's record changed", c.name)
		}
	}
}

// The open refund is on the sale's second payment: the first one must not be
// refunded instead, and no leg may be sent.
func TestNewRefundIDLooksAtEveryPaymentOfTheSale(t *testing.T) {
	for _, legs := range []bool{false, true} {
		api := newLedger(0, map[string]int64{"txn-A": 3000, "txn-B": 2000})
		kv, links := legEnv()
		saveRefundRecord(kv, refundRecord{ID: "e1", Ref: "txn-B", State: "sending"})
		p := lp(2000, "e2", leg("txn-A", 3000, 0, nil), leg("txn-B", 2000, 0, nil))
		if legs {
			p = lp(2000, "e2", leg("txn-A", 3000, 0, ra(1000)), leg("txn-B", 2000, 0, ra(1000)))
		}
		if _, r := refundSale(api, testMerchant, kv, links, p); r != declineRefundUnknown || len(api.bodies) != 0 {
			t.Errorf("legs=%v: %q, %d requests", legs, r, len(api.bodies))
		}
	}
}

// A finished refund does not stand in the way of the next one.
func TestNewRefundAfterADoneOneIsSent(t *testing.T) {
	api := newLedger(0, map[string]int64{"txn-1": 1250})
	kv, links := legEnv()
	p := retryPayload(500, origPayment{TransactionRef: "txn-1", Amount: 1250})
	refundSale(api, testMerchant, kv, links, p)
	p.EventID = "evt-2"
	if _, r := refundSale(api, testMerchant, kv, links, p); r != "" || api.refunded["txn-1"] != 1000 {
		t.Fatalf("%q refunded %d", r, api.refunded["txn-1"])
	}
}

// An open refund stays unknown when the key or the merchant code is gone.
func TestOpenRefundWithoutSettingsIsUnknown(t *testing.T) {
	for _, legs := range []bool{false, true} {
		p := proofPayload(500)
		if legs {
			p = perLeg(p)
		}
		api := &proofSumUp{postReply: lost, events: "[]"}
		kv, links := legEnv()
		refundSale(api, testMerchant, kv, links, p)
		if _, r := refundSale(nil, testMerchant, kv, links, p); r != declineRefundUnknown {
			t.Errorf("legs=%v no key: %q", legs, r)
		}
		if _, r := refundSale(api, "", kv, links, p); r != declineRefundUnknown {
			t.Errorf("legs=%v no merchant code: %q", legs, r)
		}
	}
}

// Eight later refunds must not push an open one out of the record.
func TestOpenRefundRecordIsNotPushedOut(t *testing.T) {
	kv := memKV{}
	saveRefundRecord(kv, refundRecord{ID: "open", Ref: "txn-1", State: "sending"})
	saveRefundRecord(kv, refundRecord{ID: "open-leg", Ref: "a", State: "legs", Legs: []legRecord{{Ref: "a", State: "sending"}}})
	for i := 0; i < 20; i++ {
		saveRefundRecord(kv, refundRecord{ID: "d" + string(rune('a'+i)), Ref: "x", State: "done"})
	}
	l := loadRefundRecords(kv)
	if len(l) != maxRefundRecords || l[0].ID != "open" || l[1].ID != "open-leg" || l[len(l)-1].ID != "dt" {
		t.Fatalf("%+v", l)
	}
}

// ---- what counts as proof ----

// provenAt runs one lost partial refund (5.00) and its retry.
func provenAt(t *testing.T, events string, others ...refundRecord) string {
	t.Helper()
	api := &proofSumUp{postReply: lost, events: events}
	kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
	for _, o := range others {
		saveRefundRecord(kv, o)
	}
	saveRefundRecord(kv, refundRecord{ID: "evt-1", Ref: "txn-1", State: "sending", Amount: 500, At: sentUnix})
	_, r := refundSale(api, testMerchant, kv, links, proofPayload(500))
	if api.posts != 0 {
		t.Errorf("%d posts, want none", api.posts)
	}
	return r
}

func TestRefundEventTimeWindowEdges(t *testing.T) {
	for _, c := range []struct {
		off  int64
		want string
	}{{-61, declineRefundUnknown}, {-60, ""}, {120, ""}, {121, declineRefundUnknown}} {
		if r := provenAt(t, "["+refundEvent(1, "5.0", sentUnix+c.off, "REFUNDED")+"]"); r != c.want {
			t.Errorf("event %+d s: %q want %q", c.off, r, c.want)
		}
	}
}

func TestOtherRefundsOnTheSamePayment(t *testing.T) {
	one := "[" + refundEvent(7, "5.0", sentUnix+1, "REFUNDED") + "]"
	two := "[" + refundEvent(7, "5.0", sentUnix+1, "REFUNDED") + "," + refundEvent(8, "5.0", sentUnix+3, "REFUNDED") + "]"
	legs := func(l legRecord) refundRecord {
		return refundRecord{ID: "o", Ref: "txn-9", State: "legs", Legs: []legRecord{{Ref: "txn-9", Amount: 1, State: "done"}, l}}
	}
	for _, c := range []struct {
		name, events, want string
		other              refundRecord
	}{
		{"done, no event matched yet", one, declineRefundUnknown, refundRecord{ID: "o", Ref: "txn-1", State: "done", Amount: 500, At: sentUnix + 5}},
		{"done long before", one, "", refundRecord{ID: "o", Ref: "txn-1", State: "done", Amount: 500, At: sentUnix - 3600}},
		{"another amount", one, "", refundRecord{ID: "o", Ref: "txn-1", State: "done", Amount: 400, At: sentUnix}},
		{"another payment", one, "", refundRecord{ID: "o", Ref: "txn-2", State: "done", Amount: 500, At: sentUnix}},
		{"its event is this one", one, declineRefundUnknown, refundRecord{ID: "o", Ref: "txn-1", State: "done", Amount: 500, At: sentUnix, Ev: 7}},
		{"its event is the other one", two, "", refundRecord{ID: "o", Ref: "txn-1", State: "done", Amount: 500, At: sentUnix, Ev: 7}},
		{"leg, no event matched yet", one, declineRefundUnknown, legs(legRecord{Ref: "txn-1", Amount: 500, State: "done", At: sentUnix})},
		{"leg still open", one, declineRefundUnknown, legs(legRecord{Ref: "txn-1", Amount: 500, State: "sending", At: sentUnix})},
		{"leg never sent", one, "", legs(legRecord{Ref: "txn-1", Amount: 500, At: sentUnix})},
		{"leg's event is this one", one, declineRefundUnknown, legs(legRecord{Ref: "txn-1", Amount: 500, State: "done", At: sentUnix, Ev: 7})},
		{"leg's event is the other one", two, "", legs(legRecord{Ref: "txn-1", Amount: 500, State: "done", At: sentUnix, Ev: 7})},
		// v1.13.0 kept no time, and no amount for a whole refund.
		{"v1.13.0, sending", one, declineRefundUnknown, refundRecord{ID: "o", Ref: "txn-1", State: "sending"}},
		{"v1.13.0, done", one, declineRefundUnknown, refundRecord{ID: "o", Ref: "txn-1", State: "done"}},
		{"v1.13.0 leg", one, declineRefundUnknown, legs(legRecord{Ref: "txn-1", Amount: 500, State: "done"})},
		{"v1.13.0 leg, another amount", one, "", legs(legRecord{Ref: "txn-1", Amount: 400, State: "done"})},
	} {
		if r := provenAt(t, c.events, c.other); r != c.want {
			t.Errorf("%s: %q want %q", c.name, r, c.want)
		}
	}
}

// A refund SumUp still works on is neither done nor to be sent again.
func TestPendingRefundEventIsNotFinal(t *testing.T) {
	for _, amount := range []int64{500, 1250} {
		for _, legs := range []bool{false, true} {
			api := &proofSumUp{postReply: lost, events: "[" + refundEvent(1, minorString(amount), sentUnix+1, "REFUND_PENDING") + "]"}
			kv, links := legEnv()
			p := proofPayload(amount)
			if legs {
				p = perLeg(p)
			}
			refundSale(api, testMerchant, kv, links, p)
			if _, r := refundSale(api, testMerchant, kv, links, p); r != declineRefundUnknown || api.posts != 1 {
				t.Errorf("amount=%d legs=%v: %q posts=%d", amount, legs, r, api.posts)
			}
			api.events = strings.Replace(api.events, "REFUND_PENDING", "REFUNDED", 1)
			if _, r := refundSale(api, testMerchant, kv, links, p); r != "" || api.posts != 1 {
				t.Errorf("amount=%d legs=%v, final now: %q posts=%d", amount, legs, r, api.posts)
			}
		}
	}
}

func minorString(n int64) string { return map[int64]string{500: "5.0", 1250: "12.5"}[n] }

// The refund may show only in transaction_events; the two lists describe the
// same events and are never added up.
func TestRefundEventInTransactionEvents(t *testing.T) {
	detailed := strings.Replace(refundEvent(1, "5.0", sentUnix+1, "REFUNDED"), `"type"`, `"event_type"`, 1)
	for _, c := range []struct{ name, events, want string }{
		{"only there", `[],"transaction_events":[` + detailed + `]`, ""},
		{"in both", "[" + refundEvent(1, "5.0", sentUnix+1, "REFUNDED") + `],"transaction_events":[` + detailed + `]`, ""},
		{"a payout there", `[],"transaction_events":[` + strings.Replace(detailed, "REFUND", "PAYOUT", 1) + `]`, declineRefundUnknown},
	} {
		if r := provenAt(t, c.events); r != c.want {
			t.Errorf("%s: %q want %q", c.name, r, c.want)
		}
	}
}
