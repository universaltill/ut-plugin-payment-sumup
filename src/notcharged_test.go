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
