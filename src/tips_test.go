package main

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// On-reader tipping (ut-docs#8556 as corrected by the docs, fetched 2026-12-17):
// the reader settings API has NO tipping setting. A tip screen is asked for
// per checkout: create-checkout takes tip_rates (exactly three distinct
// numbers 0.01..1 in 0.01 steps, sorted by SumUp) and tip_timeout (30..120 s,
// only valid with tip_rates; Solo firmware 3.3.38.0+). The tip comes back as
// the transaction's tip_amount (major units, included in the total).

func TestParseTipRates(t *testing.T) {
	good := []struct {
		in   string
		want []float64
	}{
		{"10,15,20", []float64{0.10, 0.15, 0.20}},
		{" 20 , 10 ,15 ", []float64{0.10, 0.15, 0.20}},
		{"5;10;12", []float64{0.05, 0.10, 0.12}},
		{"1,50,100", []float64{0.01, 0.50, 1.00}},
	}
	for _, c := range good {
		got, state := parseTipRates(c.in)
		if state != tipRatesOK || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %v %v, want %v", c.in, got, state, c.want)
		}
	}
	if _, state := parseTipRates(""); state != tipRatesOff {
		t.Errorf("blank = off, got %v", state)
	}
	for _, bad := range []string{"10,15", "10,15,20,25", "10,10,15", "0,10,20", "10,15,101", "10,15,x", "10.5,15,20", "-5,10,15"} {
		if _, state := parseTipRates(bad); state != tipRatesInvalid {
			t.Errorf("%q must be invalid, got %v", bad, state)
		}
	}
}

func TestTipTimeout(t *testing.T) {
	for in, want := range map[string]int{"": 30, "30": 30, "90": 90, "120": 120, "29": 30, "121": 120, "x": 30, " 45 ": 45} {
		if got := parseTipTimeout(in); got != want {
			t.Errorf("%q: %d want %d", in, got, want)
		}
	}
}

func chargerFor(f *loopSumUp, rates []float64, timeout int) (*readerCharger, *fakeClock) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	r := f.addReader("Front", "paired")
	return &readerCharger{api: f.api(), clk: clk, kv: memKV{}, affiliateKey: "test-key-not-real",
		merchantCode: fMerchant, currency: "GBP", readerID: r.ID, requestID: "req-1", amount: 1250,
		start: clk.t, tipRates: rates, tipTimeout: timeout}, clk
}

func TestCheckoutCarriesTipRatesWhenConfigured(t *testing.T) {
	f := newLoopSumUp(t)
	f.txns["u1"] = &fTxn{ID: "u1", Code: "TC1", Status: "SUCCESSFUL", ClientID: "cl-1", Amount: 1375, Tip: 125}
	c, _ := chargerFor(f, []float64{0.10, 0.15, 0.20}, 60)
	out := c.run()
	if !out.approved || out.tip != 125 || out.authCode != "u1" {
		t.Fatalf("%+v", out)
	}
	rates, _ := f.lastCheckout["tip_rates"].([]any)
	if len(rates) != 3 || rates[0] != 0.10 || rates[2] != 0.20 || f.lastCheckout["tip_timeout"] != float64(60) {
		t.Fatalf("checkout body: %v", f.lastCheckout)
	}
	if tv := f.lastCheckout["total_amount"].(map[string]any)["value"]; tv != float64(1250) {
		t.Fatalf("the till's amount is sent as is, tips are chosen on the reader: %v", tv)
	}
}

func TestCheckoutWithoutTipConfigHasNoTipFields(t *testing.T) {
	f := newLoopSumUp(t)
	f.txns["u1"] = &fTxn{ID: "u1", Code: "TC1", Status: "SUCCESSFUL", ClientID: "cl-1", Amount: 1250}
	c, _ := chargerFor(f, nil, 0)
	if out := c.run(); !out.approved || out.tip != 0 {
		t.Fatalf("%+v", out)
	}
	for _, k := range []string{"tip_rates", "tip_timeout"} {
		if _, has := f.lastCheckout[k]; has {
			t.Fatalf("%s sent without configuration: %v", k, f.lastCheckout)
		}
	}
	b, _ := json.Marshal(f.lastCheckout)
	if len(b) == 0 {
		t.Fatal("empty")
	}
}
