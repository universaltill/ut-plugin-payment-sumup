package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Till v0.45.0 and universal-till PR 3128 free a locked sale on a verdict code
// such as cancelled. An earlier try of the same request that was closed only by
// the inference "no transaction, time over, reader idle" is not proven, so no
// later try of that request may answer a verdict, and none says not_charged.

// Preview off: the late Pay starts afresh after the inference (settleEarlier).
func TestInferredTryKeepsPayAgainUnknown(t *testing.T) {
	clk, f, kv := newWorld()
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); out.reason != "outcome_unknown" {
		t.Fatalf("first: %+v", out)
	}
	f.terminateFails = true // from now on SumUp shows a stopped checkout as FAILED
	retap(f, clk, 120*time.Second, 0)
	out := runReader(t, newReaderCharger(f, kv, "a"), clk)
	if out.approved || out.reason != "outcome_unknown" || out.notCharged || len(f.checkouts) != 2 {
		t.Fatalf("after the inference: %+v checkouts=%d, want outcome_unknown", out, len(f.checkouts))
	}
	// SumUp still shows nothing for the first try: still unknown.
	retap(f, clk, 120*time.Second, 0)
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); out.reason != "outcome_unknown" || out.notCharged {
		t.Fatalf("again: %+v", out)
	}
	// Now SumUp shows the first try FAILED: proven, and the verdict may go out.
	f.checkouts[0].status = "FAILED"
	retap(f, clk, 120*time.Second, 0)
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); out.reason != "reader_timeout" || !out.notCharged {
		t.Fatalf("all proven: %+v", out)
	}
}

// A try closed by the inference that shows up paid later is this sale's
// payment: approved, and nothing new is started.
func TestInferredTryFoundPaidLater(t *testing.T) {
	clk, f, kv := newWorld()
	runReader(t, newReaderCharger(f, kv, "a"), clk)
	f.terminateFails = true
	retap(f, clk, 120*time.Second, 0)
	runReader(t, newReaderCharger(f, kv, "a"), clk)
	f.checkouts[0].status = "SUCCESSFUL"
	retap(f, clk, 120*time.Second, 0)
	n := len(f.checkouts)
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); !out.approved || out.authCode != "txn-"+f.checkouts[0].clientTxn || len(f.checkouts) != n {
		t.Fatalf("%+v checkouts=%d (was %d)", out, len(f.checkouts), n)
	}
}

// SumUp shows FAILED for every try: the verdict and not_charged.
func TestProvenTriesSayNotCharged(t *testing.T) {
	clk, f, kv := newWorld()
	f.terminateFails = true
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); out.reason != "reader_timeout" || !out.notCharged {
		t.Fatalf("first: %+v", out)
	}
	retap(f, clk, 5*time.Second, 0)
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); out.reason != "reader_timeout" || !out.notCharged {
		t.Fatalf("again: %+v", out)
	}
	// Ended without a SumUp answer about the payment: no not_charged.
	clk, f, kv = newWorld()
	if out := runReader(t, newReaderCharger(f, kv, "b"), clk); out.notCharged {
		t.Fatalf("unknown: %+v", out)
	}
}

// Preview on: goneAndIdle was the inference. It ends the try as unknown; the
// next Pay may start afresh, but its end is no verdict either.
func TestInferredEndWithThePreview(t *testing.T) {
	clk, f, kv := newWorld()
	f.getCheckoutBad = true
	runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk)
	out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk)
	if out.reason != "outcome_unknown" || out.notCharged || len(f.checkouts) != 1 {
		t.Fatalf("the inference: %+v checkouts=%d", out, len(f.checkouts))
	}
	f.terminateFails = true
	out = runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk)
	if out.reason != "outcome_unknown" || out.notCharged || len(f.checkouts) != 2 {
		t.Fatalf("fresh try after it: %+v checkouts=%d", out, len(f.checkouts))
	}
	// The status hook does not call it declined either.
	b, _ := statusHookFromSettings(func(k string) string {
		return map[string]string{"sumup_capabilities_preview": "true", "sumup_api_key": "k", "sumup_merchant_code": "M1"}[k]
	}, func(string, string) sumupAPI { return f }, kv, clk, eventPayload{AuthorizeRequestID: "a"})
	if strings.Contains(string(b), "declined") {
		t.Errorf("status: %s", b)
	}
}

// Go: the start is sent again after the inference; its FAILED end is no
// verdict while the first try is unproven.
func TestInferredGoTryKeepsPayAgainUnknown(t *testing.T) {
	kv := memKV{}
	clk := &fakeClock{t: time.Unix(sentUnix, 0)}
	putAttempt(kv, attemptEntry{ID: "a", Ref: goPrefix + "a-1-1", Seq: 1, At: sentUnix - 600})
	second := ""
	api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		switch {
		case m == "POST":
			var req struct {
				ID string `json:"client_transaction_id"`
			}
			json.Unmarshal(b, &req)
			second = req.ID
			return []byte(`{"data":{"transaction_code":"TG2"}}`), 200, true
		case strings.HasSuffix(p, "/status"):
			return []byte(`{"data":{"status":"ONLINE","state":"IDLE"}}`), 200, true
		case second != "" && (strings.Contains(p, second) || strings.Contains(p, "TG2")):
			return []byte(`{"items":[{"id":"u2","status":"FAILED"}]}`), 200, true
		}
		return nil, 404, true
	})
	g := &goCharge{api: api, clk: clk, kv: kv, affiliateKey: "k", merchantCode: "M", readerID: "r", requestID: "a", currency: "GBP", amount: 100, start: clk.t}
	if out := g.run(); out.reason != "outcome_unknown" || out.notCharged || second == "" {
		t.Fatalf("%+v sent=%q", out, second)
	}
}

func TestNotChargedIsABooleanOnlyWhenProven(t *testing.T) {
	var m map[string]any
	json.Unmarshal(declineAnswerWith(100, "gbp", "cancelled", true), &m)
	if m["not_charged"] != true || m["decline_code"] != "cancelled" {
		t.Errorf("%v", m)
	}
	json.Unmarshal(declineAnswerWith(100, "gbp", "cancelled", false), &m)
	m = map[string]any{}
	json.Unmarshal(declineAnswerWith(100, "gbp", "cancelled", false), &m)
	if _, there := m["not_charged"]; there {
		t.Errorf("%v", m)
	}
}

// Every code that frees a locked sale is held back while a try is unproven.
func TestEveryVerdictIsHeldBack(t *testing.T) {
	for code := range verdictCodes {
		kv := memKV{}
		putAttempt(kv, attemptEntry{ID: "a", Unproven: []string{"cl-0"}})
		if out := finishSale(kv, "a", readerOutcome{reason: code, notCharged: true}); out.reason != "outcome_unknown" || out.notCharged {
			t.Errorf("%s: %+v", code, out)
		}
	}
	for _, code := range []string{"failed", "cancelled", "cancelled_on_terminal", "declined", "card_declined", "insufficient_funds", "expired_card", "pin_required", "reader_timeout", "payment_failed"} {
		if !verdictCodes[code] {
			t.Errorf("%s is missing", code)
		}
	}
	kv := memKV{}
	putAttempt(kv, attemptEntry{ID: "a", Unproven: []string{"cl-0"}})
	if got := earlyCode(kv, linkStore{}, event{ID: "a", Type: "payment.sumup.authorize"}, "network_error"); got != "outcome_unknown" {
		t.Errorf("early code beside an unproven try: %s", got)
	}
}

// not_charged on each way SumUp shows a try over.
func TestEachProvenEndSaysNotCharged(t *testing.T) {
	clk, f, kv := newWorld() // a refused card while we wait
	f.declineAt = 5 * time.Second
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); out.approved || !out.notCharged {
		t.Errorf("refused card: %+v", out)
	}
	clk, f, kv = newWorld() // Cancel on the till, SumUp confirms it
	f.terminateFails = true
	c := newCapsCharger(f, kv, "a", 165*time.Second)
	f.onCall = func(m, p string) {
		if m == "POST" && strings.HasSuffix(p, "/checkout") {
			markCancel(kv, "a", clk.t.Unix())
		}
	}
	if out := runWait(t, c, clk); out.reason != "cancelled" || !out.notCharged {
		t.Errorf("cancel: %+v", out)
	}
	// Go: a FAILED payment.
	api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		switch {
		case m == "POST":
			return []byte(`{"data":{"transaction_code":"TG"}}`), 200, true
		case strings.HasSuffix(p, "/status"):
			return []byte(`{"data":{"status":"ONLINE","state":"IDLE"}}`), 200, true
		case strings.Contains(p, "/transactions"):
			return []byte(`{"items":[{"id":"u","status":"FAILED"}]}`), 200, true
		}
		return nil, 404, true
	})
	gclk := &fakeClock{t: time.Unix(sentUnix, 0)}
	g := &goCharge{api: api, clk: gclk, kv: memKV{}, affiliateKey: "k", merchantCode: "M", readerID: "r", requestID: "g", currency: "GBP", amount: 100, start: gclk.t}
	if out := g.run(); out.reason != "payment_failed" || !out.notCharged {
		t.Errorf("go: %+v", out)
	}
}

// The inference at the first look of a Pay (the end was seen a minute ago).
func TestInferredEndAtTheFirstLook(t *testing.T) {
	clk, f, kv := newWorld()
	f.getCheckoutBad = true
	runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk)
	runWait(t, newCapsCharger(f, kv, "a", 0), clk) // sees it over
	clk.sleep(70 * time.Second)
	if out := runWait(t, newCapsCharger(f, kv, "a", 0), clk); out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
	if rec, _ := findAttempt(kv, "a"); len(rec.Unproven) != 1 || rec.Ref != "" {
		t.Errorf("record: %+v", rec)
	}
}

// The history has more rows than one page: the next link is followed.
func TestHistoryFollowsTheNextPage(t *testing.T) {
	pages := 0
	api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		pages++
		if strings.Contains(p, "oldest_ref=r100") {
			return []byte(`{"items":[{"id":"x","transaction_code":"TX","type":"REFUND","status":"SUCCESSFUL","amount":-5.0,"timestamp":"2026-12-24T10:00:00Z"}],"links":[]}`), 200, true
		}
		items := []string{`{"id":"p","transaction_code":"TX","type":"PAYMENT","status":"SUCCESSFUL","amount":12.5}`}
		for len(items) < historyLimit {
			items = append(items, `{"id":"o","transaction_code":"OTHER","type":"PAYMENT"}`)
		}
		return []byte(`{"items":[` + strings.Join(items, ",") + `],"links":[{"rel":"next","href":"limit=100&oldest_ref=r100&transaction_code=TX"}]}`), 200, true
	})
	rows, _, ok := refundRows(api, "M", "TX")
	if !ok || len(rows) != 1 || rows[0].minor != 500 || pages != 2 {
		t.Errorf("ok=%v rows=%+v pages=%d", ok, rows, pages)
	}
	// A next link that never ends: not known.
	loop := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		return []byte(`{"items":[{"id":"p","transaction_code":"TX","type":"PAYMENT"}],"links":[{"rel":"next","href":"/v2.1/merchants/M/transactions/history?oldest_ref=a"}]}`), 200, true
	})
	if _, _, ok := refundRows(loop, "M", "TX"); ok {
		t.Error("an endless history was taken as complete")
	}
}

// goneAndIdle needs an idle reader: a busy one is no inference.
func TestBusyReaderIsNoInferenceWithThePreview(t *testing.T) {
	clk, f, kv := newWorld()
	f.getCheckoutBad = true
	runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk)
	f.stuckState = "WAITING_FOR_CARD"
	for i := 0; i < 3; i++ {
		clk.sleep(2 * time.Minute)
		if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); out.reason != "outcome_unknown" || len(f.checkouts) != 1 {
			t.Fatalf("%+v checkouts=%d", out, len(f.checkouts))
		}
		if rec, _ := findAttempt(kv, "a"); rec.Ref == "" || len(rec.Unproven) != 0 {
			t.Fatalf("closed by a busy reader: %+v", rec)
		}
	}
}

// Go: within 90 s of the start nothing is sent again and nothing is inferred;
// from 90 s on the start is sent again and the first try is unproven.
func TestGoNinetySecondWindow(t *testing.T) {
	for _, c := range []struct {
		age  int64
		sent bool
	}{{30, false}, {89, false}, {90, true}, {600, true}} {
		kv := memKV{}
		clk := &fakeClock{t: time.Unix(sentUnix, 0)}
		putAttempt(kv, attemptEntry{ID: "a", Ref: goPrefix + "a-1", Seq: 1, At: sentUnix - c.age})
		posts := 0
		api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
			switch {
			case m == "POST":
				posts++
				return nil, 0, false
			case strings.HasSuffix(p, "/status"):
				return []byte(`{"data":{"status":"ONLINE","state":"IDLE"}}`), 200, true
			}
			return nil, 404, true
		})
		g := &goCharge{api: api, clk: clk, kv: kv, affiliateKey: "k", merchantCode: "M", readerID: "r", requestID: "a", currency: "GBP", amount: 100, start: clk.t}
		out := g.run()
		rec, _ := findAttempt(kv, "a")
		if out.reason != "outcome_unknown" || (posts > 0) != c.sent || (len(rec.Unproven) > 0) != c.sent {
			t.Errorf("age %d: %+v posts=%d record=%+v", c.age, out, posts, rec)
		}
	}
}

// At most maxUnproven tries without proof; then nothing new starts.
func TestUnprovenTriesAreCapped(t *testing.T) {
	clk, f, kv := newWorld()
	putAttempt(kv, attemptEntry{ID: "a", Ref: "ctx-z", At: clk.t.Unix() - 600, Unproven: []string{"u1", "u2", "u3"}})
	n := len(f.checkouts)
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); out.reason != "outcome_unknown" || len(f.checkouts) != n {
		t.Errorf("%+v checkouts=%d", out, len(f.checkouts))
	}
}

func TestNextPageForms(t *testing.T) {
	base := "/v2.1/merchants/M/transactions/history"
	for href, want := range map[string]string{
		"https://api.sumup.com/v2.1/merchants/M/transactions/history?oldest_ref=a": base + "?oldest_ref=a",
		"/v2.1/merchants/M/transactions/history?oldest_ref=a":                      base + "?oldest_ref=a",
		"transactions/history?limit=2&oldest_ref=xyz":                              base + "?limit=2&oldest_ref=xyz",
		"limit=100&oldest_ref=r":                                                   base + "?limit=100&oldest_ref=r",
	} {
		if got := nextPage(base, href); got != want {
			t.Errorf("%s -> %s", href, got)
		}
	}
}

// No lookup of an unproven try starts when the gate has no time left.
func TestUnprovenLookupsStayInsideTheGate(t *testing.T) {
	clk, f, kv := newWorld()
	putAttempt(kv, attemptEntry{ID: "a", Unproven: []string{"ctx-old"}})
	looks := 0
	f.onCall = func(m, p string) {
		if strings.Contains(p, "ctx-old") {
			looks++
		}
	}
	c := newReaderCharger(f, kv, "a")
	c.start = clk.t.Add(-hardDeadline)
	c.run()
	if looks != 0 {
		t.Errorf("%d lookups after the gate's end", looks)
	}
}

// Go: when the inference cannot be written down, nothing is sent.
func TestGoSendsNothingWithoutTheRecord(t *testing.T) {
	broken := false
	kv := failingKV{memKV{}, &broken}
	clk := &fakeClock{t: time.Unix(sentUnix, 0)}
	putAttempt(kv, attemptEntry{ID: "a", Ref: goPrefix + "a-1", Seq: 1, At: sentUnix - 600})
	broken = true
	posts := 0
	api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		switch {
		case m == "POST":
			posts++
			return []byte(`{"data":{"transaction_code":"T"}}`), 200, true
		case strings.HasSuffix(p, "/status"):
			return []byte(`{"data":{"status":"ONLINE","state":"IDLE"}}`), 200, true
		}
		return nil, 404, true
	})
	g := &goCharge{api: api, clk: clk, kv: kv, affiliateKey: "k", merchantCode: "M", readerID: "r", requestID: "a", currency: "GBP", amount: 100, start: clk.t}
	if out := g.run(); out.reason != "outcome_unknown" || posts != 0 {
		t.Errorf("%+v posts=%d", out, posts)
	}
}

// Money that nobody booked is not explained, whatever its amount.
func TestMoneyNobodyBookedIsNotExplained(t *testing.T) {
	st := refundsOf(memKV{}, linkStore{blobs: newFakeBlobs()})
	for booked, want := range map[int64]bool{-1: false, 0: false, 299: false, 300: true} {
		if st.explained(txView{ok: true, back: 300}, "txn-1", "e", booked) != want {
			t.Errorf("booked %d", booked)
		}
	}
	if st.explained(txView{back: 0}, "txn-1", "e", 500) {
		t.Error("a payment that could not be read was explained")
	}
}
