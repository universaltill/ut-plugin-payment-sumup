package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A refund whose reply was lost (ut-docs#8554). SumUp's refund call has no
// idempotency key; its page says to retrieve the transaction afterwards and
// look at its refund events (developer.sumup.com/api/transactions/refund). So
// a retry reads those events before anything else.

const sentUnix = int64(1_800_000_000)

// proofSumUp answers the refund POST and the transaction GET with scripts.
type proofSumUp struct {
	posts     int
	reads     int
	postReply func(n int) (body string, status int, ok bool)
	events    string // the transaction's events array
	readCode  int    // 0 = 200
}

func (s *proofSumUp) call(method, path string, body []byte) ([]byte, int, bool) {
	if method == "POST" {
		s.posts++
		b, st, ok := s.postReply(s.posts)
		return []byte(b), st, ok
	}
	if strings.Contains(path, "/history?") {
		return paymentRow("CODE-1"), 200, true
	}
	s.reads++
	if s.readCode != 0 {
		return nil, s.readCode, true
	}
	return []byte(fmt.Sprintf(`{"id":"txn-1","transaction_code":"CODE-1","status":"SUCCESSFUL","amount":12.5,"events":%s}`, s.events)), 200, true
}

func refundEvent(id int, amount string, at int64, status string) string {
	return fmt.Sprintf(`{"id":%d,"type":"REFUND","status":%q,"amount":%s,"timestamp":%q}`, id, status, amount,
		time.Unix(at, 0).UTC().Format(time.RFC3339))
}

func lost(int) (string, int, bool) { return "", 0, false }

func proofPayload(amount int64) eventPayload {
	p := retryPayload(amount, origPayment{TransactionRef: "txn-1", Amount: 1250})
	p.Now = sentUnix
	return p
}

func TestRefundRetryIsProvenByTheTransactionsRefundEvent(t *testing.T) {
	for _, c := range []struct {
		name   string
		amount int64
		events string
		done   bool
	}{
		{"partial refund found", 500, "[" + refundEvent(1, "5.0", sentUnix+2, "REFUNDED") + "]", true},
		{"full refund found", 1250, "[" + refundEvent(1, "12.5", sentUnix+2, "REFUNDED") + "]", true},
		{"another amount", 500, "[" + refundEvent(1, "4.99", sentUnix+2, "REFUNDED") + "]", false},
		{"an older refund of the same amount", 500, "[" + refundEvent(1, "5.0", sentUnix-3600, "REFUNDED") + "]", false},
		{"a later refund of the same amount", 500, "[" + refundEvent(1, "5.0", sentUnix+3600, "REFUNDED") + "]", false},
		{"two that match: not told apart", 500, "[" + refundEvent(1, "5.0", sentUnix+2, "REFUNDED") + "," + refundEvent(2, "5.0", sentUnix+9, "REFUNDED") + "]", false},
		{"a failed refund", 500, "[" + refundEvent(1, "5.0", sentUnix+2, "FAILED") + "]", false},
		{"nothing there", 500, "[]", false},
	} {
		api := &proofSumUp{postReply: lost, events: c.events}
		kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
		if _, r := refundSale(api, testMerchant, kv, links, proofPayload(c.amount)); r != declineRefundUnknown {
			t.Fatalf("%s: first attempt %q", c.name, r)
		}
		p := proofPayload(c.amount)
		p.Now += 40
		id, r := refundSale(api, testMerchant, kv, links, p)
		if c.done && (r != "" || id != "txn-1") {
			t.Errorf("%s: want approved from the event, got (%q,%q)", c.name, id, r)
		}
		if !c.done && r != declineRefundUnknown {
			t.Errorf("%s: want %s, got %q", c.name, declineRefundUnknown, r)
		}
		if api.posts != 1 {
			t.Errorf("%s: %d refund posts, want 1", c.name, api.posts)
		}
	}
}

// "Refused" on a resend is our own refund only when SumUp says that nothing is
// left; any other refusal proves nothing.
func TestRefundResendRefusedForAnotherReasonIsUnknown(t *testing.T) {
	for _, c := range []struct {
		body string
		code int
		done bool
	}{
		{`{"title":"Conflict","detail":"not refundable in its current state"}`, 409, false},
		{`{"title":"Refund failed","errors":[{"code":"PROCESSOR","reason":"declined"}]}`, 422, false},
		{`{"errors":[{"code":"INVALID_AMOUNT","reason":"amount_too_high","max_refundable_amount":750}]}`, 422, false},
		{`{"errors":[{"code":"INVALID_AMOUNT","reason":"amount_too_high","max_refundable_amount":0}]}`, 422, true},
	} {
		for _, perLeg := range []bool{false, true} {
			api := &proofSumUp{events: "[]", postReply: func(n int) (string, int, bool) {
				if n == 1 {
					return "", 0, false
				}
				return c.body, c.code, true
			}}
			p := proofPayload(1250)
			if perLeg {
				full := int64(1250)
				p.OriginalPayments[0].RefundAmount = &full
			}
			kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
			refundSale(api, testMerchant, kv, links, p)
			_, r := refundSale(api, testMerchant, kv, links, p)
			if c.done != (r == "") || (!c.done && r != declineRefundUnknown) {
				t.Errorf("perLeg=%v %d %s: got %q, done=%v", perLeg, c.code, c.body, r, c.done)
			}
			if !c.done && len(refundsOf(kv, links).load()) != 1 {
				t.Errorf("perLeg=%v %d: the record must stay: %v", perLeg, c.code, kv)
			}
		}
	}
}

func TestRefundPerLegPartialRetryIsProvenByEvent(t *testing.T) {
	part := int64(500)
	p := proofPayload(500)
	p.OriginalPayments[0].RefundAmount = &part
	api := &proofSumUp{postReply: lost, events: "[" + refundEvent(1, "5.0", sentUnix+1, "REFUNDED") + "]"}
	kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
	refundSale(api, testMerchant, kv, links, p)
	if id, r := refundSale(api, testMerchant, kv, links, p); r != "" || id != "txn-1" || api.posts != 1 {
		t.Fatalf("(%q,%q) posts=%d", id, r, api.posts)
	}
}

// One event proves one refund: a second refund of the same amount on the same
// payment cannot use the event the first one was matched with.
func TestRefundEventIsNeverUsedTwice(t *testing.T) {
	api := &proofSumUp{postReply: lost, events: "[" + refundEvent(7, "5.0", sentUnix+1, "REFUNDED") + "]"}
	kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
	a, b := proofPayload(500), proofPayload(500)
	b.EventID = "evt-2"
	refundSale(api, testMerchant, kv, links, a)
	if _, r := refundSale(api, testMerchant, kv, links, a); r != "" {
		t.Fatalf("the first refund has its event: got %q", r)
	}
	refundSale(api, testMerchant, kv, links, b)
	if _, r := refundSale(api, testMerchant, kv, links, b); r != declineRefundUnknown || api.posts != 2 {
		t.Fatalf("the event is used already: got %q after %d posts", r, api.posts)
	}
}

// The old endpoint is a manual choice (hidden setting), never a fallback.
func TestLegacyRefundEndpointIsAManualChoice(t *testing.T) {
	type seen struct {
		path string
		body map[string]any
	}
	var got []seen
	rec := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		var v map[string]any
		_ = json.Unmarshal(b, &v)
		got = append(got, seen{p, v})
		return nil, 404, true
	})
	refundOne(refundAPIFor(settingsOf(nil), rec), testMerchant, "txn-1", 1250)
	refundOne(refundAPIFor(settingsOf(map[string]string{refundLegacySetting: "true"}), rec), testMerchant, "txn-1", 1250)
	if len(got) != 2 || got[0].path != "/v1.0/merchants/MCODE/payments/txn-1/refunds" || got[0].body["amount"] != 1250.0 {
		t.Fatalf("default must be one v1.0 call: %+v", got)
	}
	if got[1].path != "/v0.1/me/refund/txn-1" || got[1].body["amount"] != 12.5 {
		t.Fatalf("legacy choice: %+v", got[1])
	}
}

type apiFunc func(m, p string, b []byte) ([]byte, int, bool)

func (f apiFunc) call(m, p string, b []byte) ([]byte, int, bool) { return f(m, p, b) }
