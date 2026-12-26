package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// What the real SumUp sandbox answered on 2026-12-26 (ut-docs#8546): a payment
// of 10.00, refunds of 3.00, 3.00, (5.00 refused), 4.00, (1.00 refused).

type sandboxAnswer struct {
	Amount int64           `json:"amount"`
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

type sandboxStage struct {
	When        string          `json:"when"`
	Transaction json.RawMessage `json:"transaction"`
	History     json.RawMessage `json:"history"`
}

// sandboxSumUp plays the recorded answers back in their order.
type sandboxSumUp struct {
	Stages  []sandboxStage  `json:"stages"`
	Refunds []sandboxAnswer `json:"refunds"`

	t     *testing.T
	stage int // refunds that went through
	posts int
	lose  bool // the next refund answer is lost
	blind bool // the refunds are not shown: the payment looks as before them
}

func newSandbox(t *testing.T) *sandboxSumUp {
	t.Helper()
	b, err := os.ReadFile("testdata/sumup-sandbox-2026-12-26.json")
	if err != nil {
		t.Fatal(err)
	}
	s := &sandboxSumUp{t: t}
	if err := json.Unmarshal(b, s); err != nil || len(s.Stages) != 4 || len(s.Refunds) != 5 {
		t.Fatalf("fixture: %v, %d stages, %d refunds", err, len(s.Stages), len(s.Refunds))
	}
	return s
}

func (s *sandboxSumUp) call(method, path string, body []byte) ([]byte, int, bool) {
	if method != "POST" {
		st := s.Stages[s.stage]
		if s.blind {
			st = s.Stages[0]
		}
		if strings.Contains(path, "/history?") {
			return st.History, 200, true
		}
		return st.Transaction, 200, true
	}
	if s.posts >= len(s.Refunds) {
		s.t.Errorf("one refund request too many: %s", body)
		s.posts++
		return nil, 500, true
	}
	a := s.Refunds[s.posts]
	if want := fmt.Sprintf(`{"amount":%d}`, a.Amount); string(body) != want {
		s.t.Fatalf("refund %d: sent %s, recorded %s", s.posts+1, body, want)
	}
	s.posts++
	if a.Status == 201 {
		s.stage++
	}
	if s.lose {
		s.lose = false
		return nil, 0, false
	}
	return a.Body, a.Status, true
}

// at is the time SumUp gave refund n (1 to 3).
func (s *sandboxSumUp) at(n int) int64 {
	tx := s.view(3)
	return tx.refunds[n-1].at
}

func (s *sandboxSumUp) view(stage int) txView {
	was := s.stage
	s.stage = stage
	defer func() { s.stage = was }()
	return readTransaction(s, testMerchant, "txn-1")
}

func sandboxRefund(s sumupAPI, kv kvStore, links linkStore, id string, amount, now int64) string {
	p := retryPayload(amount, origPayment{TransactionRef: "txn-1", Amount: 1000})
	p.EventID, p.Now = id, now
	_, r := refundSale(s, testMerchant, kv, links, p)
	return r
}

// The payout event and the null refunded_amount of the transaction change
// nothing; the history's refunded_amount is right after every refund.
func TestSandboxPaymentIsReadRight(t *testing.T) {
	s := newSandbox(t)
	for stage, back := range []int64{0, 300, 600, 1000} {
		tx := s.view(stage)
		if !tx.ok || tx.unclear || !tx.backKnown || tx.back != back || tx.amount != 1000 || len(tx.refunds) != stage || tx.rows {
			t.Errorf("%s: %+v, want %d given back", s.Stages[stage].When, tx, back)
		}
	}
	if tx := s.view(3); tx.refunds[0].ev == tx.refunds[1].ev {
		t.Error("two equal refunds have one id")
	}
	// The history alone (positive amounts, status REFUNDED) says the same.
	s.stage = 3
	rows, total, ok := refundRows(s, testMerchant, "CODE-1")
	if !ok || total != 1000 || len(rows) != 3 || rows[0].minor != 300 || rows[2].minor != 400 || !rows[0].clear() {
		t.Errorf("rows %+v total %d ok %v", rows, total, ok)
	}
}

// A refund row is read the same with either sign.
func TestRefundAmountOfEitherSign(t *testing.T) {
	for _, amount := range []string{"3.0", "-3.0", `"3.00"`, `"-3.00"`} {
		if r := seenRefund(1, json.RawMessage(amount), "2026-12-26T00:20:41.092Z", "REFUNDED"); r.minor != 300 || !r.clear() {
			t.Errorf("%s: %+v", amount, r)
		}
	}
}

// The whole recorded run through the plugin, the till's clock a second off
// either way: each refund goes out once, in minor units.
func TestSandboxRunThroughThePlugin(t *testing.T) {
	for _, off := range []int64{-1, 0, 1} {
		s := newSandbox(t)
		kv, links := legEnv()
		for i, want := range []string{"", "", declineRefundDenied, "", declineRefundDenied} {
			if r := sandboxRefund(s, kv, links, fmt.Sprintf("e%d", i), s.Refunds[i].Amount, s.at(1)+off+int64(i)*6); r != want {
				t.Errorf("clock %+d, refund %d: %q, want %q", off, i+1, r, want)
			}
		}
		if s.posts != 5 || s.stage != 3 {
			t.Errorf("%d requests, %d refunds", s.posts, s.stage)
		}
	}
}

// The answer to the second 3.00 is lost: SumUp's event proves it, although an
// equal refund was made seconds before.
func TestSandboxLostSecondEqualRefundIsProven(t *testing.T) {
	for _, off := range []int64{-1, 0, 1} {
		s := newSandbox(t)
		kv, links := legEnv()
		// The first one is on record with its event: its answer was lost too.
		s.lose = true
		sandboxRefund(s, kv, links, "e1", 300, s.at(1)+off)
		if r := sandboxRefund(s, kv, links, "e1", 300, s.at(1)+3); r != "" {
			t.Fatalf("clock %+d, first: %q", off, r)
		}
		s.lose = true
		if r := sandboxRefund(s, kv, links, "e2", 300, s.at(2)+off); r != declineRefundUnknown {
			t.Fatalf("clock %+d, lost: %q", off, r)
		}
		if r := sandboxRefund(s, kv, links, "e2", 300, s.at(2)+30); r != "" || s.posts != 2 {
			t.Errorf("clock %+d: %q after %d requests", off, r, s.posts)
		}
	}
}

// SumUp's real refusals: HTTP 400 max_amount, not the documented 422.
func TestSandboxRefusalsAreUnderstood(t *testing.T) {
	s := newSandbox(t)
	some, none := s.Refunds[2], s.Refunds[4]
	for name, c := range map[string]struct {
		amount            int64
		status            int
		body              string
		tooLarge, nothing bool
	}{
		"sandbox, 4.00 is left":        {500, some.Status, string(some.Body), false, false},
		"sandbox, nothing is left":     {100, none.Status, string(none.Body), false, true},
		"documented, 4.00 is left":     {500, 422, `{"errors":[{"code":"INVALID_AMOUNT","reason":"amount_too_high","max_refundable_amount":400}]}`, true, false},
		"documented, nothing is left":  {500, 422, `{"errors":[{"code":"INVALID_AMOUNT","reason":"amount_too_high","max_refundable_amount":0}]}`, true, true},
		"422, another reason":          {500, 422, `{"errors":[{"code":"PROCESSOR","reason":"declined","max_refundable_amount":0}]}`, true, false},
		"400, no maximum":              {500, 400, `{"errors":[{"code":"max_amount","detail":"Invalid amount."}]}`, false, false},
		"400, maximum null":            {500, 400, `{"errors":[{"code":"max_amount","max_refundable_amount":null}]}`, false, false},
		"400, maximum is no number":    {500, 400, `{"errors":[{"code":"max_amount","max_refundable_amount":"x"}]}`, false, false},
		"400, the maximum is enough":   {500, 400, `{"errors":[{"code":"max_amount","max_refundable_amount":500}]}`, false, false},
		"400, the maximum is negative": {500, 400, `{"errors":[{"code":"max_amount","max_refundable_amount":-1}]}`, false, false},
		"400, another code":            {500, 400, `{"errors":[{"code":"min_amount","max_refundable_amount":0}]}`, false, false},
		"400, another problem":         {500, 400, `{"title":"Bad Request","detail":"merchant blocked"}`, false, false},
		"400, not JSON":                {500, 400, `<html>`, false, false},
		"403 with that body":           {500, 403, string(none.Body), false, false},
		"404 with that body":           {500, 404, string(none.Body), false, false},
	} {
		api := bareAPI{func(string, string, []byte) ([]byte, int, bool) { return []byte(c.body), c.status, true }}
		r := sendRefund(api, testMerchant, "txn-1", c.amount)
		if r.done || r.reason != declineRefundDenied || r.tooLarge != c.tooLarge || r.nothingLeft != c.nothing {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// refusedOn answers refunds of the first payment with SumUp's recorded refusal;
// everything else goes to the ledger.
type refusedOn struct {
	*ledgerSumUp
	ref string
	a   sandboxAnswer
}

func (r refusedOn) call(m, p string, b []byte) ([]byte, int, bool) {
	if txn, ok := refundTxnFromPath(p); m == "POST" && ok && txn == r.ref {
		return r.a.Body, r.a.Status, true
	}
	return r.ledgerSumUp.call(m, p, b)
}

// A sale paid by two payments, without an amount per payment (no released till
// sends that): too little is left on the first one. The refund does not go on to
// the second: the first may have been given back in SumUp's own app.
func TestSandboxRefusalDoesNotMoveOnToAnotherPayment(t *testing.T) {
	for name, i := range map[string]int{"4.00 left": 2, "nothing left": 4} {
		api := refusedOn{newLedger(0, map[string]int64{"txn-1": 1000, "txn-2": 1000}), "txn-1", newSandbox(t).Refunds[i]}
		kv, links := legEnv()
		p := retryPayload(500, origPayment{TransactionRef: "txn-1", Amount: 1000}, origPayment{TransactionRef: "txn-2", Amount: 1000})
		p.Now = sentUnix
		id, r := refundSale(api, testMerchant, kv, links, p)
		if r != declineRefundDenied || api.refunded["txn-2"] != 0 {
			t.Errorf("%s: (%q,%q), %d refunded", name, id, r, api.refunded["txn-2"])
		}
	}
}

// The answer to a refund of the whole payment is lost and SumUp does not show
// the refund. The second request gets "nothing left": it was ours.
func TestSandboxNothingLeftSettlesALostWholeRefund(t *testing.T) {
	for _, perLegs := range []bool{false, true} {
		s := newSandbox(t)
		none := s.Refunds[4]
		none.Amount = 1000
		s.Refunds = []sandboxAnswer{{Amount: 1000, Status: 201, Body: s.Refunds[0].Body}, none}
		s.lose, s.blind = true, true
		kv, links := legEnv()
		p := retryPayload(1000, origPayment{TransactionRef: "txn-1", Amount: 1000})
		p.Now = time.Date(2026, 12, 26, 0, 20, 41, 0, time.UTC).Unix()
		if perLegs {
			p = perLeg(p)
		}
		_, first := refundSale(s, testMerchant, kv, links, p)
		_, second := refundSale(s, testMerchant, kv, links, p)
		_, third := refundSale(s, testMerchant, kv, links, p)
		if first != declineRefundUnknown || second != "" || third != "" || s.posts != 2 || s.stage != 1 {
			t.Errorf("legs=%v: %q, %q, %q after %d requests", perLegs, first, second, third, s.posts)
		}
	}
}
