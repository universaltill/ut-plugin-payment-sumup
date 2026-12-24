package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Rules that no test held (found 2026-12-24, when the mutation checks were
// repeated in a complete copy of the repo).

// viewAPI shows one payment (12.50) with these events and history rows.
func viewAPI(events, history string, historyCode int) sumupAPI {
	return apiFunc(func(_, p string, _ []byte) ([]byte, int, bool) {
		if strings.Contains(p, "/history?") {
			return []byte(`{"items":[` + history + `]}`), historyCode, true
		}
		return []byte(`{"id":"txn-1","transaction_code":"C","status":"SUCCESSFUL","amount":12.5,"events":[` + events + `]}`), 200, true
	})
}

func TestWhatMakesThePaymentUnclear(t *testing.T) {
	const pay = `{"id":"p","transaction_code":"C","type":"PAYMENT","status":"SUCCESSFUL","amount":12.5,"timestamp":"2026-01-01T00:00:00Z"}`
	ok := refundEvent(1, "3.0", sentUnix, "REFUNDED")
	row := func(status string) string { return pay + "," + refundRowJSON("r", "C", "-3.00", sentUnix, status) }
	for name, c := range map[string]struct {
		events, history string
		code            int
		refunds         int
		unclear         bool
	}{
		"plain":                          {"", pay, 200, 0, false},
		"one refund, event":              {ok, pay, 200, 1, false},
		"one refund, row":                {"", row("SUCCESSFUL"), 200, 1, false},
		"both places are one refund":     {ok, row("SUCCESSFUL"), 200, 1, false},
		"cancelled row":                  {"", row("CANCELLED"), 200, 0, false},
		"failed row":                     {"", row("FAILED"), 200, 0, false},
		"history not readable":           {ok, pay, 500, 1, true},
		"history without the payment":    {"", "", 200, 0, true},
		"clear event, pending row":       {ok, row("PENDING"), 200, 1, true},
		"event without a type":           {`{"id":5,"status":"REFUNDED","amount":3.0}`, pay, 200, 0, true},
		"more history rows than we read": {"", strings.TrimSuffix(strings.Repeat(pay+",", historyLimit), ","), 200, 0, true},
	} {
		tx := readTransaction(viewAPI(c.events, c.history, c.code), testMerchant, "txn-1")
		if !tx.ok || len(tx.refunds) != c.refunds || tx.unclear != c.unclear {
			t.Errorf("%s: ok=%v refunds=%d unclear=%v", name, tx.ok, len(tx.refunds), tx.unclear)
		}
	}
	for _, tx := range []txView{{ok: true}, {amount: 100}, {ok: true, amount: 200}} {
		if tx.takes(100) {
			t.Errorf("%+v is not known to be paid back in full by 100", tx)
		}
	}
}

func TestMissingAmountIsNotKnown(t *testing.T) {
	for _, raw := range []string{"", "null", " null "} {
		if n, ok := knownMinor(json.RawMessage(raw)); ok {
			t.Errorf("%q -> %d", raw, n)
		}
	}
	if n, ok := knownMinor(json.RawMessage("0")); !ok || n != 0 {
		t.Errorf("0 -> %d %v", n, ok)
	}
	pay, reason := parsePayouts([]byte(`[{"id":1,"type":"PAYOUT","fee":0.1,"currency":"GBP","date":"2026-11-20","status":"SUCCESSFUL","reference":"P","transaction_code":"T"}]`), 200)
	if reason != "" {
		t.Fatal(reason)
	}
	if r := buildReconcile(pay, nil); len(r.CannotMatch) != 1 || r.CannotMatch[0].Reason != "bad_amount" {
		t.Errorf("a payout without an amount: %+v", r)
	}
}

// A record of v1.13.0 has no time. It is settled only by the one refund that
// nothing else can explain.
func TestUndatedRecordNeedsTheOnlyUnexplainedRefund(t *testing.T) {
	ev := func(id int, amount, status string) string { return refundEvent(id, amount, sentUnix, status) }
	for name, c := range map[string]struct {
		events string
		other  *refundRecord
		done   bool
	}{
		"one":                              {ev(1, "5.0", "REFUNDED"), nil, true},
		"none":                             {"", nil, false},
		"two":                              {ev(1, "5.0", "REFUNDED") + "," + ev(2, "3.0", "REFUNDED"), nil, false},
		"one is still pending":             {ev(1, "5.0", "REFUND_PENDING"), nil, false},
		"the other one is taken":           {ev(1, "5.0", "REFUNDED") + "," + ev(2, "3.0", "REFUNDED"), &refundRecord{State: refundDone, Ev: 2, Amount: 300, At: 1}, true},
		"another open refund":              {ev(1, "5.0", "REFUNDED"), &refundRecord{State: refundSending, Amount: 500, At: 1}, false},
		"another one was matched to a row": {ev(1, "5.0", "REFUNDED"), &refundRecord{State: refundDone, Ev: -7, Amount: 500, At: 1}, false},
		"another one never went through":   {ev(1, "5.0", "REFUNDED"), &refundRecord{State: refundVoid, Amount: 500, At: 1}, true},
	} {
		kv, links := legEnv()
		st := refundsOf(kv, links)
		st.save(refundRecord{ID: "old", Ref: "txn-1", State: refundSending})
		if c.other != nil {
			c.other.ID, c.other.Ref = "other", "txn-1"
			st.save(*c.other)
		}
		parts, _ := st.on("txn-1", "other")
		tx := readTransaction(viewAPI(c.events, "", 200), testMerchant, "txn-1")
		if ev, amount, done, _ := st.provenOther(tx, parts[0], "txn-1"); done != c.done || done && (ev != 1 || amount != 500) {
			t.Errorf("%s: ev=%d amount=%d done=%v", name, ev, amount, done)
		}
	}
}

// refusing answers every refund with this answer; reads go to the shop.
type refusing struct {
	*shopSumUp
	status int
	body   string
}

func (r refusing) call(m, p string, b []byte) ([]byte, int, bool) {
	if m == "POST" {
		r.posts++
		return []byte(r.body), r.status, true
	}
	return r.shopSumUp.call(m, p, b)
}

// A refused refund of the whole payment is never "refunded" because of an older
// open one, and the open one stays open for its own retry.
func TestRefusedWholeRefundBesideAnOpenOne(t *testing.T) {
	nothing := fmt.Sprintf(`{"errors":[{"reason":"amount_too_high","max_refundable_amount":%d}]}`, 0)
	for name, c := range map[string]struct {
		open   refundRecord
		status int
		body   string
		want   string
		state  string // of the open refund afterwards
	}{
		"nothing left, open whole":            {refundRecord{Amount: 1250, At: sentUnix}, 422, nothing, declineRefundDenied, refundSending},
		"nothing left, open one of v1.13.0":   {refundRecord{}, 422, nothing, declineRefundDenied, refundSending},
		"nothing left, open part":             {refundRecord{Amount: 500, At: sentUnix}, 422, nothing, declineRefundDenied, refundSending},
		"refused for another reason, whole":   {refundRecord{Amount: 1250, At: sentUnix}, 409, `{}`, declineRefundDenied, refundSending},
		"some is left, open whole":            {refundRecord{Amount: 1250, At: sentUnix}, 422, `{"errors":[{"reason":"amount_too_high","max_refundable_amount":100}]}`, declineRefundDenied, refundSending},
		"SumUp takes the whole, open part":    {refundRecord{Amount: 500, At: sentUnix}, 201, `{}`, "", refundVoid},
		"SumUp takes the whole, open v1.13.0": {refundRecord{}, 201, `{}`, "", refundVoid},
	} {
		kv, links := legEnv()
		c.open.ID, c.open.Ref, c.open.State = "open", "txn-1", refundSending
		refundsOf(kv, links).save(c.open)
		p := retryPayload(1250, origPayment{TransactionRef: "txn-1", Amount: 1250})
		p.EventID, p.Now = "new", sentUnix+300
		_, r := refundSale(refusing{newShop(), c.status, c.body}, testMerchant, kv, links, p)
		rec, _, _ := refundsOf(kv, links).byID("open")
		if r != c.want || rec.State != c.state {
			t.Errorf("%s: %q, open refund %q", name, r, rec.State)
		}
	}
}

// A refund that is not final blocks the whole refund also when it is clearly
// not the open one.
func TestPendingRefundOfAnotherAmountBlocksTheWhole(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.refunds["txn-1"] = []shopRefund{{300, sentUnix - day, "REFUND_PENDING"}}
		w.s.lose, w.s.loseUnsent = 1, true
		w.want("e1", 500, declineRefundUnknown, 1, 300)
		w.want("e2", 1250, declineRefundNotSent, 1, 300)
	})
}

// The file store says yes and keeps the OLD content of the record.
func TestRecordThatReadsBackOldIsNotStored(t *testing.T) {
	b := newFakeBlobs()
	refundsOf(memKV{}, linkStore{blobs: b}).save(refundRecord{ID: "e", Ref: "t", State: refundDone})
	if err := refundsOf(memKV{}, linkStore{blobs: lyingBlobs{b}}).save(refundRecord{ID: "e", Ref: "t", State: refundSending}); err == nil {
		t.Error("the old content was taken for the new one")
	}
}

// The newest fallback file counts among the versions of the old list too.
func TestOldListInTheNewFallbackFileIsRead(t *testing.T) {
	b := newFakeBlobs()
	b.put("kv2-"+refundsKey, []byte(`[{"id":"x","ref":"t","state":"sending"}]`))
	if l := refundsOf(overflowKV{raw: memKV{}, blobs: b}, linkStore{blobs: b}).load(); len(l) != 1 {
		t.Errorf("%+v", l)
	}
}

// The same refund id with another amount is not the refund on record.
func TestSameIDWithAnotherAmountIsNotSent(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.lose, w.s.loseUnsent = 1, true
		w.want("e1", 500, declineRefundUnknown, 1, 0)
		w.want("e1", 1250, declineRefundUnknown, 1, 0)
	})
}

// Records that cannot be read may hold an open refund of this id.
func TestUnreadableRecordsNeverGiveARefusal(t *testing.T) {
	b := newFakeBlobs()
	b.deny = true
	if got := safeRefundCode(refundsOf(memKV{}, linkStore{blobs: b}), "e", declineRefundNotSent); got != declineRefundUnknown {
		t.Errorf("%q", got)
	}
}
