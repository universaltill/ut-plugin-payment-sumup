package main

import (
	"strings"
	"testing"
	"time"
)

// SumUp Go reader (ut-docs#8557). Source: developer.sumup.com/api/readers/
// create-go-checkout, fetched 2026-12-17: POST /v0/merchants/{m}/readers/{id}/
// go-checkout {client_transaction_id (idempotency key), total_amount{currency,
// value}, tip_amount?, affiliate?{app_id,key}} -> 200 {data:{client_
// transaction_id, transaction_code}}; 400/401/404/422 problem+json. A retry
// with the same client_transaction_id returns the ORIGINAL payment result.
// [unverified] everything not on that page: how long the call blocks, whether a 200
// can carry a declined payment (we never trust it alone: the transaction is
// read back), how a Go reader is paired, whether terminate works on it.

func goCharger(f *loopSumUp, kv memKV, reqID string) (*goCharge, *fakeClock) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	r := f.addReader("Go", "paired")
	return &goCharge{api: f.api(), clk: clk, kv: kv, affiliateKey: "test-key-not-real", appID: "com.example.test",
		merchantCode: fMerchant, currency: "GBP", readerID: r.ID, requestID: reqID, amount: 1250, start: clk.t}, clk
}

func TestGoCheckoutApprovesOnlyAfterTheTransactionReadsBackSuccessful(t *testing.T) {
	f := newLoopSumUp(t)
	f.goBody = `{"data":{"client_transaction_id":"x","transaction_code":"TGO1"}}`
	f.txns["uuid-go-1"] = &fTxn{ID: "uuid-go-1", Code: "TGO1", Status: "SUCCESSFUL", Amount: 1250}
	c, _ := goCharger(f, memKV{}, "req-1")
	out := c.run()
	if !out.approved || out.authCode != "uuid-go-1" {
		t.Fatalf("%+v", out)
	}
	req := f.reqs[1] // after the look whether SumUp answers
	if req.Method != "POST" || req.Path != "/v0/merchants/"+fMerchant+"/readers/"+c.readerID+"/go-checkout" {
		t.Fatalf("%+v", req)
	}
	for _, want := range []string{`"client_transaction_id":"utgo-req-1"`, `"currency":"GBP"`, `"value":1250`, `"app_id":"com.example.test"`} {
		if !strings.Contains(req.Body, want) {
			t.Errorf("body %s lacks %s", req.Body, want)
		}
	}
	if strings.Contains(req.Body, "tip_amount") {
		t.Errorf("no tip is invented: %s", req.Body)
	}
}

func TestGoCheckoutOKButTransactionNotSuccessfulIsNotApproved(t *testing.T) {
	f := newLoopSumUp(t)
	f.goBody = `{"data":{"transaction_code":"TGO2"}}`
	f.txns["u2"] = &fTxn{ID: "u2", Code: "TGO2", Status: "FAILED", Amount: 1250}
	c, _ := goCharger(f, memKV{}, "req-2")
	if out := c.run(); out.approved || out.reason != "payment_failed" {
		t.Fatalf("%+v", out)
	}
	// A 200 whose transaction cannot be read back is unknown, never approved, never declined.
	f2 := newLoopSumUp(t)
	f2.goBody = `{"data":{"transaction_code":"TNOPE"}}`
	c2, _ := goCharger(f2, memKV{}, "req-3")
	if out := c2.run(); out.approved || out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
}

func TestGoCheckoutDefiniteRefusalsAndUnknowns(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		want   string
	}{
		// main's readerStartDecline slugs (the till already maps them).
		{400, `{"title":"x"}`, "reader_start_failed"},
		{401, `{"title":"x"}`, "auth_failed"},
		{404, `{"title":"x"}`, "no_reader"},
		{422, `{"errors":{"type":"READER_BUSY"}}`, "reader_busy"},
		{422, `{"errors":{"type":"READER_OFFLINE","detail":"rdr_SECRET"}}`, "reader_offline"},
		{422, `{"title":"x"}`, "reader_start_failed"},
	} {
		f := newLoopSumUp(t)
		f.goStatus, f.goBody = c.status, c.body
		kv := memKV{}
		ch, _ := goCharger(f, kv, "req-4")
		if out := ch.run(); out.approved || out.reason != c.want {
			t.Errorf("%d: %+v want %s", c.status, out, c.want)
		}
		if rec, found := findAttempt(kv, "req-4"); found && rec.Ref != "" {
			t.Errorf("%d: a definite refusal must clear the attempt", c.status)
		}
	}
	// 5xx: the payment may have happened. Read it back by our client id.
	f := newLoopSumUp(t)
	f.goStatus, f.goBody = 502, ``
	f.txns["u5"] = &fTxn{ID: "u5", Code: "T5", Status: "SUCCESSFUL", ClientID: "utgo-req-5", Amount: 1250}
	ch, _ := goCharger(f, memKV{}, "req-5")
	if out := ch.run(); !out.approved || out.authCode != "u5" {
		t.Fatalf("a payment found after a 502 is this sale's: %+v", out)
	}
	f6 := newLoopSumUp(t)
	f6.goStatus = 502
	ch6, _ := goCharger(f6, memKV{}, "req-6")
	if out := ch6.run(); out.approved || out.reason != "outcome_unknown" {
		t.Fatalf("nothing found after a 502 is unknown, not a decline: %+v", out)
	}
}

func TestGoCheckoutRetapSettlesBeforeStartingAnother(t *testing.T) {
	f := newLoopSumUp(t)
	kv := memKV{}
	f.goStatus = 502
	c, clk := goCharger(f, kv, "req-7")
	if out := c.run(); out.reason != "outcome_unknown" {
		t.Fatal(out)
	}
	posts := f.count("POST", "go-checkout")
	// The customer did pay after all; the re-tap must find that, not charge twice.
	f.txns["u7"] = &fTxn{ID: "u7", Code: "T7", Status: "SUCCESSFUL", ClientID: "utgo-req-7", Amount: 1250}
	c2 := *c
	c2.start = clk.t
	if out := c2.run(); !out.approved || out.authCode != "u7" || f.count("POST", "go-checkout") != posts {
		t.Fatalf("%+v posts %d->%d", out, posts, f.count("POST", "go-checkout"))
	}
}

func TestGoCheckoutAfterAFailedTryUsesANewClientID(t *testing.T) {
	f := newLoopSumUp(t)
	kv := memKV{}
	f.goBody = `{"data":{"transaction_code":"T8"}}`
	f.txns["u8"] = &fTxn{ID: "u8", Code: "T8", Status: "FAILED", ClientID: "utgo-req-8", Amount: 1250}
	c, _ := goCharger(f, kv, "req-8")
	if out := c.run(); out.approved {
		t.Fatal("declined card approved")
	}
	// Same basket tapped again: SumUp would hand back the ORIGINAL failed result for the same id.
	f.goBody = `{"data":{"transaction_code":"T9"}}`
	f.txns["u9"] = &fTxn{ID: "u9", Code: "T9", Status: "SUCCESSFUL", Amount: 1250}
	if out := c.run(); !out.approved || out.authCode != "u9" {
		t.Fatalf("%+v", out)
	}
	var lastPost string
	for _, r := range f.reqs {
		if r.Method == "POST" {
			lastPost = r.Body
		}
	}
	if !strings.Contains(lastPost, `"client_transaction_id":"utgo-req-8-2"`) {
		t.Fatalf("second try must use a new id: %s", lastPost)
	}
}

func TestGoClientIDIsSanitised(t *testing.T) {
	if got := goClientID("a b/../c?d", 0, 1800000000); got != "utgo-a-b-..-c-d" && !strings.HasPrefix(got, "utgo-") {
		t.Fatal(got)
	}
	got := goClientID("a b/c?d\n", 0, 1)
	for _, r := range got {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			t.Fatalf("unsafe rune %q in %q", r, got)
		}
	}
	if len(goClientID(strings.Repeat("x", 500), 0, 1)) > 64 {
		t.Fatal("too long")
	}
	if goClientID("", 0, 1700000000) == "utgo-" {
		t.Fatal("an older till sends no id: fall back to the time")
	}
}

func TestChooseReaderKind(t *testing.T) {
	for _, c := range []struct{ p, s, want string }{
		{"", "", "solo"}, {"go", "solo", "go"}, {"solo", "go", "solo"}, {"", "go", "go"},
		{"GO", "", "go"}, {"air", "go", "go"}, {"air", "", "solo"}, {" go ", "", "go"},
	} {
		if got := chooseReaderKind(c.p, c.s); got != c.want {
			t.Errorf("%q/%q: %q want %q", c.p, c.s, got, c.want)
		}
	}
}

// Only a 4xx is a definite refusal (as main's Solo flow, ut-docs#6987): a 3xx
// may have started the payment, so it is read back and the attempt is kept.
func TestGoCheckoutNon4xxIsNotARefusal(t *testing.T) {
	f := newLoopSumUp(t)
	f.goStatus, f.goBody = 302, ``
	kv := memKV{}
	ch, _ := goCharger(f, kv, "req-3xx")
	if out := ch.run(); out.approved || out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
	if rec, found := findAttempt(kv, "req-3xx"); !found || rec.Ref == "" {
		t.Fatal("a 3xx must keep the attempt for the re-tap")
	}
}

// slowAPI advances the clock on the blocking go-checkout POST.
type slowAPI struct {
	merchAPI2
	clk  *fakeClock
	took time.Duration
}

func (s slowAPI) call(m, p string, b []byte) ([]byte, int, bool) {
	body, st, ok := s.merchAPI2.call(m, p, b)
	if m == "POST" && strings.HasSuffix(p, "/go-checkout") {
		s.clk.t = s.clk.t.Add(s.took)
	}
	return body, st, ok
}

func TestGoCheckoutStartsNoCallAfterTheHardDeadline(t *testing.T) {
	// The POST blocks past hardDeadline: no read-back is started, unknown.
	f := newLoopSumUp(t)
	f.goBody = `{"data":{"transaction_code":"TSLOW"}}`
	f.txns["uslow"] = &fTxn{ID: "uslow", Code: "TSLOW", Status: "SUCCESSFUL", Amount: 1250}
	kv := memKV{}
	c, clk := goCharger(f, kv, "req-slow")
	c.api = slowAPI{f.api(), clk, hardDeadline + time.Second}
	if out := c.run(); out.approved || out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
	if n := f.count("GET", "/transactions"); n != 0 {
		t.Fatalf("%d lookups started after the %s deadline", n, hardDeadline)
	}
	if rec, _ := findAttempt(kv, "req-slow"); rec.Ref == "" {
		t.Fatal("the attempt must stay for the re-tap to settle")
	}
	// Already past the deadline before anything: no call at all.
	f2 := newLoopSumUp(t)
	c2, clk2 := goCharger(f2, memKV{}, "req-late")
	clk2.t = clk2.t.Add(hardDeadline)
	if out := c2.run(); out.approved || out.reason != "outcome_unknown" || len(f2.reqs) != 0 {
		t.Fatalf("%+v, %d calls", out, len(f2.reqs))
	}
}

// A Solo checkout on record for the same request id (the reader kind changed
// between taps) is never overwritten by a Go charge: it may have been paid.
func TestGoCheckoutNeverOverwritesASoloAttempt(t *testing.T) {
	f := newLoopSumUp(t)
	kv := memKV{}
	c, clk := goCharger(f, kv, "req-mix")
	putAttempt(kv, attemptEntry{ID: "req-mix", Ref: "ut-req-mix-1799999990", At: clk.t.Unix() - 10})
	if out := c.run(); out.approved || out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
	if n := f.count("POST", "go-checkout"); n != 0 {
		t.Fatalf("started a Go charge over a Solo attempt (%d posts)", n)
	}
	if rec, _ := findAttempt(kv, "req-mix"); rec.Ref != "ut-req-mix-1799999990" {
		t.Fatalf("Solo attempt overwritten: %+v", rec)
	}
}
