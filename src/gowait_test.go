package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// SumUp Go after the page "SumUp Go" (developer.sumup.com/terminal-payments/
// cloud-api/go, read 2026-12-24): the 200 of go-checkout means ACCEPTED, the
// payment runs on; poll the transaction about every 2 s until SUCCESSFUL,
// FAILED or CANCELLED; a 404 means "not yet".

// goAfter calls do once the clock passed at.
type goAfter struct {
	sumupAPI
	clk  *fakeClock
	from time.Time
	at   time.Duration
	do   func()
}

func (g *goAfter) call(m, p string, b []byte) ([]byte, int, bool) {
	if g.do != nil && g.clk.t.Sub(g.from) >= g.at {
		g.do()
		g.do = nil
	}
	return g.sumupAPI.call(m, p, b)
}

func TestGoPollsUntilThePaymentIsFinal(t *testing.T) {
	for _, c := range []struct {
		status, reason string
		approved       bool
	}{{"SUCCESSFUL", "", true}, {"FAILED", "payment_failed", false}, {"CANCELLED", "cancelled", false}} {
		f := newLoopSumUp(t)
		f.goBody = `{"data":{"client_transaction_id":"utgo-g","transaction_code":"TG"}}`
		ch, clk := goCharger(f, memKV{}, "g")
		ch.wait = 165 * time.Second
		st := c.status
		ch.api = &goAfter{f.api(), clk, clk.t, 70 * time.Second, func() {
			f.txns["ug"] = &fTxn{ID: "ug", Code: "TG", Status: st, ClientID: "utgo-g", Amount: 1250}
		}}
		out := ch.run()
		if out.approved != c.approved || out.reason != c.reason {
			t.Errorf("%s: %+v", c.status, out)
		}
		if n := f.count("POST", "go-checkout"); n != 1 {
			t.Errorf("%d starts", n)
		}
		if n := f.count("GET", "/transactions"); n > 80 {
			t.Errorf("%d reads in 70 s: poll about every 2 s", n)
		}
	}
}

func TestGoStopsLookingBeforeTheTillsDeadline(t *testing.T) {
	f := newLoopSumUp(t)
	f.goBody = `{"data":{"transaction_code":"TG"}}`
	ch, clk := goCharger(f, memKV{}, "g")
	ch.wait = 165 * time.Second
	if out := ch.run(); out.reason != "outcome_unknown" || clk.t.Sub(ch.start) > 160*time.Second || clk.t.Sub(ch.start) < 100*time.Second {
		t.Fatalf("%+v after %s", out, clk.t.Sub(ch.start))
	}
}

// A payment that was unknown and turns out failed is reported; only the next
// Pay starts another one, with a new id.
func TestGoRetryReportsTheEndFirst(t *testing.T) {
	f := newLoopSumUp(t)
	f.goBody = `{"data":{"transaction_code":"TG"}}`
	kv := memKV{}
	ch, clk := goCharger(f, kv, "g")
	if out := ch.run(); out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
	f.txns["ug"] = &fTxn{ID: "ug", Code: "TG", Status: "FAILED", ClientID: "utgo-g", Amount: 1250}
	ch.start = clk.t
	if out := ch.run(); out.reason != "payment_failed" || f.count("POST", "go-checkout") != 1 {
		t.Fatalf("%+v posts=%d", out, f.count("POST", "go-checkout"))
	}
	// SumUp refuses the next start: the id after it must still be a new one.
	f.goStatus = 422
	ch.start = clk.t
	ch.run()
	f.goStatus = 200
	f.txns["u2"] = &fTxn{ID: "u2", Code: "TG2", Status: "SUCCESSFUL", ClientID: "utgo-g-2", Amount: 1250}
	f.goBody = `{"data":{"transaction_code":"TG2"}}`
	ch.start = clk.t
	if out := ch.run(); !out.approved || !strings.Contains(f.lastPost(), `"utgo-g-2"`) {
		t.Fatalf("%+v %s", out, f.lastPost())
	}
}

func (f *loopSumUp) lastPost() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.reqs) - 1; i >= 0; i-- {
		if f.reqs[i].Method == "POST" {
			return f.reqs[i].Body
		}
	}
	return ""
}

// The till's own tip is part of the amount: SumUp is told, and it is not
// reported back as a tip that comes on top.
func TestGoSendsTheTillsTip(t *testing.T) {
	f := newLoopSumUp(t)
	f.goBody = `{"data":{"transaction_code":"TG"}}`
	f.txns["ug"] = &fTxn{ID: "ug", Code: "TG", Status: "SUCCESSFUL", Amount: 1250, Tip: 150}
	ch, _ := goCharger(f, memKV{}, "g")
	ch.tip = 150
	out := ch.run()
	if !out.approved || out.tip != 0 {
		t.Fatalf("%+v", out)
	}
	var b struct {
		Tip *struct {
			Currency string `json:"currency"`
			Value    int64  `json:"value"`
		} `json:"tip_amount"`
	}
	if _ = json.Unmarshal([]byte(f.lastPost()), &b); b.Tip == nil || b.Tip.Value != 150 || b.Tip.Currency != "GBP" {
		t.Fatalf("body %s", f.lastPost())
	}
}

func TestPlanChargePassesTheTillsWaitAndTip(t *testing.T) {
	base := chargeBase{wait: 165 * time.Second, tip: 150}
	_, goc, _ := planCharge(withFlag("true"), "go", base)
	if goc == nil || goc.wait != base.wait || goc.tip != 150 {
		t.Fatalf("%+v", goc)
	}
	solo, _, _ := planCharge(withFlag("true"), "solo", base)
	if !solo.caps || solo.plan().poll != 120*time.Second {
		t.Fatalf("%+v", solo)
	}
	solo, _, _ = planCharge(withFlag("false"), "solo", base)
	if solo.caps || solo.plan() != (budget{pollBudget, hardDeadline}) {
		t.Fatalf("dark: %+v", solo)
	}
}

func TestPayloadCarriesWaitAndTip(t *testing.T) {
	ev := parseEvent([]byte(`{"id":"e","payload":{"amount":1250,"tip":150,"authorize_wait_seconds":165}}`))
	if ev.Payload.Tip != 150 || ev.Payload.wait() != 165*time.Second {
		t.Fatalf("%+v", ev.Payload)
	}
	for _, bad := range []string{`-5`, `null`} {
		if w := parseEvent([]byte(`{"payload":{"authorize_wait_seconds":` + bad + `}}`)).Payload.wait(); w != 0 {
			t.Errorf("%s: %s", bad, w)
		}
	}
}

// ---- receipt ----

const paidTxnJSON = `{"id":"u1","transaction_code":"TEENSK4W2K","status":"SUCCESSFUL","amount":12.5,"auth_code":"053201",
 "entry_mode":"CONTACTLESS","verification_method":"none","card":{"last_4_digits":"3456","type":"VISA"}}`

func TestReceiptTextFromTheTransaction(t *testing.T) {
	got := receiptText(firstTransaction([]byte(paidTxnJSON)))
	if want := "VISA **** 3456\nCONTACTLESS\nAUTH 053201\nSumUp TEENSK4W2K"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	for _, c := range []struct{ body, want string }{
		{`{"id":"u1","status":"SUCCESSFUL"}`, ""},
		{`{"id":"u1","status":"SUCCESSFUL","transaction_code":"T1"}`, ""}, // no card fact: nothing worth printing
		{`{"id":"u1","status":"SUCCESSFUL","card":{"last_4_digits":"41111111","type":"VISA"}}`, "VISA"},
		{`{"id":"u1","status":"SUCCESSFUL","card":"odd","auth_code":7}`, ""},
		{`{"id":"u1","status":"SUCCESSFUL","card":{"type":"VI\u001bSA","last_4_digits":"3456"},"verification_method":"online pin"}`, "VISA **** 3456\nONLINE PIN"},
	} {
		e := firstTransaction([]byte(c.body))
		if e == nil || e.Status != "SUCCESSFUL" {
			t.Fatalf("%s: an odd card block must never hide a payment", c.body)
		}
		if got := receiptText(e); got != c.want {
			t.Errorf("%s: %q want %q", c.body, got, c.want)
		}
	}
}

func TestReceiptTextOnlyWithThePreviewOn(t *testing.T) {
	out := paidReader(firstTransaction([]byte(paidTxnJSON)))
	on, off := approveFields(1250, "GBP", out, true), approveFields(1250, "GBP", out, false)
	if on["receipt_text"] == nil || off["receipt_text"] != nil {
		t.Fatalf("on %v off %v", on, off)
	}
	if off["auth_code"] != "u1" || off["amount"] != int64(1250) || off["outcome"] != "approved" || len(off) != 5 {
		t.Fatalf("off %v", off)
	}
}
