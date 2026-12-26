package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// ledgerSumUp models the v1.0 refund call: 201 on success, the sandbox's 400
// max_amount when the amount is above what is left (SumUp has no idempotency key
// on this call).
// loseReplies: the next N refunds are applied at SumUp but the plugin sees a
// transport failure.
type ledgerSumUp struct {
	captured    map[string]int64
	refunded    map[string]int64
	bodies      []string
	loseReplies int
	conflict    bool // too much is answered with a 409
}

func (l *ledgerSumUp) call(method, path string, body []byte) ([]byte, int, bool) {
	if method != "POST" {
		return l.show(path)
	}
	txn, ok := refundTxnFromPath(path)
	if method != "POST" || !ok {
		return []byte(`{"message":"unexpected"}`), 400, true
	}
	var req struct {
		Amount int64 `json:"amount"` // integer minor units; a float body fails to decode
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return []byte(`{"message":"amount must be an integer"}`), 400, true
	}
	l.bodies = append(l.bodies, string(body))
	amt := req.Amount
	if left := l.captured[txn] - l.refunded[txn]; amt > left && l.conflict {
		return []byte(`{"error_code":"CONFLICT"}`), 409, true
	} else if amt > left {
		return maxAmount(left), 400, true
	}
	l.refunded[txn] += amt
	if l.loseReplies > 0 {
		l.loseReplies--
		return nil, 0, false
	}
	return nil, 201, true
}

// refundTxnFromPath parses /v1.0/merchants/MCODE/payments/{id}/refunds.
func refundTxnFromPath(path string) (string, bool) {
	const pre = "/v1.0/merchants/" + testMerchant + "/payments/"
	if !strings.HasPrefix(path, pre) || !strings.HasSuffix(path, "/refunds") {
		return "", false
	}
	return strings.TrimSuffix(strings.TrimPrefix(path, pre), "/refunds"), true
}

const testMerchant = "MCODE"

// show is the payment as SumUp shows it: no refund events (seen on 2026-11-17).
func (l *ledgerSumUp) show(path string) ([]byte, int, bool) {
	u, _ := url.Parse(path)
	if code := u.Query().Get("transaction_code"); code != "" {
		back := `"refunded_amount":` + major(l.refunded[strings.TrimPrefix(code, "CODE-")]) + `,"type"`
		return bytes.Replace(paymentRow(code), []byte(`"type"`), []byte(back), 1), 200, true
	}
	ref := u.Query().Get("id")
	if l.captured[ref] == 0 {
		return nil, 404, true
	}
	return []byte(fmt.Sprintf(`{"id":%q,"transaction_code":"CODE-%s","status":"SUCCESSFUL","amount":%s}`, ref, ref, major(l.captured[ref]))), 200, true
}

// paymentRow is a history that shows the payment and no refund.
func paymentRow(code string) []byte {
	return []byte(fmt.Sprintf(`{"items":[{"id":"p","transaction_code":%q,"type":"PAYMENT","status":"SUCCESSFUL","amount":1.00,"timestamp":"2026-01-01T00:00:00Z"}]}`, code))
}

func newLedger(loseReplies int, captured map[string]int64) *ledgerSumUp {
	return &ledgerSumUp{captured: captured, refunded: map[string]int64{}, loseReplies: loseReplies}
}

func retryPayload(amount int64, legs ...origPayment) eventPayload {
	return eventPayload{Amount: amount, OriginalSaleID: "sale-1", EventID: "evt-1", OriginalPayments: legs}
}

// #6598: a partial refund whose reply is lost must not be applied twice.
func TestRefundLostReplyPartialRetryNeverRefundsTwice(t *testing.T) {
	api := newLedger(1, map[string]int64{"txn-1": 1250})
	p := retryPayload(500, origPayment{TransactionRef: "txn-1", Amount: 1250})
	kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
	_, r1 := refundSale(api, testMerchant, kv, links, p)
	_, r2 := refundSale(api, testMerchant, kv, links, p)
	if r1 != declineRefundUnknown {
		t.Fatalf("first attempt = %q, want %s", r1, declineRefundUnknown)
	}
	if r2 == "" {
		t.Errorf("retry of an unconfirmed partial refund must not be approved blindly")
	}
	if api.refunded["txn-1"] != 500 {
		t.Fatalf("customer got back %d, want exactly 500 (bodies %v)", api.refunded["txn-1"], api.bodies)
	}
}

// #6598: a retry of the same event id never moves on to the other leg.
func TestRefundLostReplyRetryNeverMovesToOtherLeg(t *testing.T) {
	api := newLedger(1, map[string]int64{"txn-A": 2500, "txn-B": 2500})
	p := retryPayload(2500, origPayment{TransactionRef: "txn-A", Amount: 2500}, origPayment{TransactionRef: "txn-B", Amount: 2500})
	kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
	refundSale(api, testMerchant, kv, links, p)
	refundSale(api, testMerchant, kv, links, p)
	if got := api.refunded["txn-A"] + api.refunded["txn-B"]; got != 2500 {
		t.Fatalf("refunded %d in total for a 2500 refund (A=%d B=%d)", got, api.refunded["txn-A"], api.refunded["txn-B"])
	}
	if api.refunded["txn-B"] != 0 {
		t.Errorf("the other leg was refunded on a retry")
	}
}

// #6598: a full refund whose reply was lost is recordable on retry (SumUp now
// says "nothing left"; that is our own refund, so approve and record it).
func TestRefundLostReplyFullRetryIsRecorded(t *testing.T) {
	api := newLedger(1, map[string]int64{"txn-1": 1250})
	p := retryPayload(1250, origPayment{TransactionRef: "txn-1", Amount: 1250})
	kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
	_, r1 := refundSale(api, testMerchant, kv, links, p)
	id, r2 := refundSale(api, testMerchant, kv, links, p)
	if r1 != declineRefundUnknown || r2 != "" || id != "txn-1" {
		t.Fatalf("attempt1=%q attempt2=(%q,%q), want unknown then approve on txn-1", r1, id, r2)
	}
	if api.refunded["txn-1"] != 1250 {
		t.Errorf("refunded %d, want 1250", api.refunded["txn-1"])
	}
}

// #6598: a repeat of a refund that was already confirmed is answered from the
// record, without another API call.
func TestRefundRepeatOfConfirmedAnsweredFromRecord(t *testing.T) {
	api := newLedger(0, map[string]int64{"txn-1": 1250})
	p := retryPayload(500, origPayment{TransactionRef: "txn-1", Amount: 1250})
	kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
	refundSale(api, testMerchant, kv, links, p)
	id, r := refundSale(api, testMerchant, kv, links, p)
	if r != "" || id != "txn-1" || len(api.bodies) != 1 || api.refunded["txn-1"] != 500 {
		t.Fatalf("repeat = (%q,%q), calls=%d refunded=%d", id, r, len(api.bodies), api.refunded["txn-1"])
	}
}

// A definite refusal leaves no record: a later retry starts fresh.
func TestRefundDefiniteFailureAllowsFreshRetry(t *testing.T) {
	api := newLedger(0, map[string]int64{"txn-1": 100})
	p := retryPayload(500, origPayment{TransactionRef: "txn-1", Amount: 1250})
	kv, links := memKV{}, linkStore{blobs: newFakeBlobs()}
	if _, r := refundSale(api, testMerchant, kv, links, p); r == "" {
		t.Fatal("expected a decline")
	}
	api.captured["txn-1"] = 1250
	if _, r := refundSale(api, testMerchant, kv, links, p); r != "" {
		t.Fatalf("fresh retry declined: %q", r)
	}
}
