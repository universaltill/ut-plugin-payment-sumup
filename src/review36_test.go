package main

// Independent review of PR 36 (reviewer's own tests, not part of the PR).
// Each test states the SAFE behaviour the PR claims; a failure is a finding.

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// ---------- Pay again ----------

// inferredSolo leaves request "a" with one try closed by the idle inference
// (preview off): record {Ref:"", Unproven:[ctx-a]} is reached inside the next run.
func firstUnknown(t *testing.T) (*fakeClock, *fakeSumUp, memKV) {
	t.Helper()
	clk, f, kv := newWorld()
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); out.reason != "outcome_unknown" {
		t.Fatalf("first: %+v", out)
	}
	return clk, f, kv
}

// Claim 5, preview off (the default): after the inference the fresh try's card
// is refused. SumUp shows FAILED for the fresh try only.
func TestRev_PreviewOff_RefusedCardAfterInference(t *testing.T) {
	clk, f, kv := firstUnknown(t)
	retap(f, clk, 120*time.Second, 0)
	f.declineAt = 5 * time.Second
	out := runReader(t, newReaderCharger(f, kv, "a"), clk)
	rec, _ := findAttempt(kv, "a")
	if len(rec.Unproven) != 1 {
		t.Fatalf("setup: the first try is not unproven: %+v", rec)
	}
	if out.approved || out.reason != "outcome_unknown" || out.notCharged {
		t.Errorf("answer %q notCharged=%v with an unproven try on record, want outcome_unknown", out.reason, out.notCharged)
	}
}

// Claim 5: every other refusal of the fresh try, with an unproven try on record.
func TestRev_AnyRefusalAfterInference(t *testing.T) {
	for _, caps := range []bool{false, true} {
		for name, world := range map[string]func(f *fakeSumUp, c *readerCharger){
			"start refused (reader busy)": func(f *fakeSumUp, c *readerCharger) { f.startRejected = true },
			"no connection":               func(f *fakeSumUp, c *readerCharger) { f.down = true },
			"no affiliate key":            func(f *fakeSumUp, c *readerCharger) { c.affiliateKey = "" },
		} {
			clk, f, kv := newWorld()
			putAttempt(kv, attemptEntry{ID: "a", Unproven: []string{"ctx-old"}})
			c := newReaderCharger(f, kv, "a")
			c.caps = caps
			world(f, c)
			out := runReader(t, c, clk)
			if out.approved || out.reason != "outcome_unknown" || out.notCharged {
				t.Errorf("caps=%v %s: answer %q, want outcome_unknown", caps, name, out.reason)
			}
		}
	}
}

// The try that makes the inference itself answers previous_attempt_settled when
// settling took long.
func TestRev_PreviewOff_SlowSettleAnswer(t *testing.T) {
	clk, f, kv := firstUnknown(t)
	retap(f, clk, 120*time.Second, 0)
	f.latency = 4 * time.Second
	out := runReader(t, newReaderCharger(f, kv, "a"), clk)
	rec, _ := findAttempt(kv, "a")
	if len(rec.Unproven) != 1 {
		t.Fatalf("setup: %+v %+v", rec, out)
	}
	if out.reason != "outcome_unknown" {
		t.Errorf("answer %q with an unproven try on record, want outcome_unknown", out.reason)
	}
}

// The status hook: an unproven try on record and a later try that SumUp shows
// FAILED. "declined" frees the sale on the till (contract, section A).
func TestRev_StatusWithAnUnprovenTry(t *testing.T) {
	for _, st := range []string{"FAILED", "CANCELLED"} {
		kv := memKV{}
		putAttempt(kv, attemptEntry{ID: "a", Ref: "cl-2", Unproven: []string{"cl-1"}})
		api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
			if strings.Contains(p, "client_transaction_id=cl-2") {
				return []byte(`{"id":"u2","status":"` + st + `"}`), 200, true
			}
			return nil, 404, true
		})
		m := statusOf(t, api, kv, eventPayload{AuthorizeRequestID: "a", Amount: 1250, Kind: "authorize"})
		if m["outcome"] != "pending" {
			t.Errorf("later try %s, earlier try unproven: status says %v, want pending", st, m["outcome"])
		}
	}
}

// An unproven try turns up paid while a later try of the same request is still
// waiting on the reader. Approved from the old one: the reader must not keep
// asking for a card.
func TestRev_PaidUnprovenTryLeavesNoOpenCheckout(t *testing.T) {
	clk, f, kv := firstUnknown(t)
	retap(f, clk, 120*time.Second, 0)
	// The fresh try starts and the plugin is stopped before it could end it.
	stop := errors.New("killed")
	func() {
		defer func() { recover() }()
		f.onCall = func(m, p string) {
			if m == "GET" && strings.Contains(p, "client_transaction_id=ctx-b") {
				panic(stop)
			}
		}
		newReaderCharger(f, kv, "a").run()
	}()
	f.onCall = nil
	rec, _ := findAttempt(kv, "a")
	if rec.Ref != "ctx-b" || len(rec.Unproven) != 1 || !f.checkouts[1].waiting {
		t.Fatalf("setup: %+v waiting=%v", rec, f.checkouts[1].waiting)
	}
	f.checkouts[0].status, f.checkouts[0].tapped = "SUCCESSFUL", clk.t
	clk.sleep(10 * time.Second)
	f.start, f.tapAt = clk.t, 20*time.Second // the customer taps the still lit reader later
	out := runReader(t, newReaderCharger(f, kv, "a"), clk)
	if !out.approved {
		t.Fatalf("%+v", out)
	}
	clk.sleep(60 * time.Second)
	if n := f.charged(); n != 1 {
		t.Errorf("approved from the earlier try, but the later checkout stayed on the reader: %d payments", n)
	}
}

// failingKV refuses every write once broken.
type failingKV struct {
	memKV
	broken *bool
}

func (k failingKV) put(key string, v []byte) error {
	if *k.broken {
		return errors.New("storage full")
	}
	return k.memKV.put(key, v)
}

// Storage breaks before the inference can be written down. No verdict and no
// not_charged may follow, and nothing new may start without a record.
func TestRev_StorageFaultAtTheInference(t *testing.T) {
	clk, f, mem := firstUnknown(t)
	broken := true
	kv := failingKV{mem, &broken}
	f.terminateFails = true
	retap(f, clk, 120*time.Second, 0)
	c := newReaderCharger(f, mem, "a")
	c.kv = kv
	out := runReader(t, c, clk)
	if out.notCharged || verdictCodes[out.reason] {
		t.Errorf("storage fault: answer %q not_charged=%v while the first try is unproven (checkouts=%d)", out.reason, out.notCharged, len(f.checkouts))
	}
}

// Go: an unproven try that shows paid at the next Pay is approved, nothing is sent.
func TestRev_GoUnprovenFoundPaid(t *testing.T) {
	kv := memKV{}
	clk := &fakeClock{t: time.Unix(sentUnix, 0)}
	ref := goPrefix + "a"
	putAttempt(kv, attemptEntry{ID: "a", Ref: ref, Seq: 1, At: sentUnix - 600, Unproven: []string{ref}})
	posts := 0
	api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		switch {
		case m == "POST":
			posts++
			return []byte(`{}`), 200, true
		case strings.Contains(p, "client_transaction_id="+ref):
			return []byte(`{"id":"u1","status":"SUCCESSFUL","amount":1.0}`), 200, true
		}
		return nil, 404, true
	})
	g := &goCharge{api: api, clk: clk, kv: kv, affiliateKey: "k", merchantCode: "M", readerID: "r", requestID: "a", currency: "GBP", amount: 100, start: clk.t}
	if out := g.run(); !out.approved || out.authCode != "u1" || posts != 0 {
		t.Fatalf("%+v posts=%d", out, posts)
	}
}

// Go: after the inference the start is refused, SumUp is down, or the key is
// gone: never a code that frees.
func TestRev_GoRefusalsAfterInference(t *testing.T) {
	for name, w := range map[string]struct {
		key   string
		start int
		down  string
	}{"refused": {"k", 422, "none"}, "offline": {"k", 200, "/status"}, "no key": {"", 200, "none"}, "5xx": {"k", 503, "none"}} {
		kv := memKV{}
		clk := &fakeClock{t: time.Unix(sentUnix, 0)}
		putAttempt(kv, attemptEntry{ID: "a", Ref: goPrefix + "a", Seq: 1, At: sentUnix - 600})
		api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
			switch {
			case strings.Contains(p, w.down):
				return nil, 0, false
			case m == "POST":
				return []byte(`{}`), w.start, true
			case strings.HasSuffix(p, "/status"):
				return []byte(`{"data":{"status":"ONLINE","state":"IDLE"}}`), 200, true
			}
			return nil, 404, true
		})
		g := &goCharge{api: api, clk: clk, kv: kv, affiliateKey: w.key, merchantCode: "M", readerID: "r", requestID: "a", currency: "GBP", amount: 100, start: clk.t}
		if out := g.run(); out.approved || out.reason != "outcome_unknown" || out.notCharged {
			t.Errorf("%s: %+v", name, out)
		}
		// and again, now that the inference is on record
		g.start = clk.t
		if out := g.run(); out.approved || out.reason != "outcome_unknown" || out.notCharged {
			t.Errorf("%s again: %+v", name, out)
		}
	}
}

// Claim 6: the wire answer. not_charged is a JSON true or absent, never beside
// outcome_unknown, on every end of a Solo run with an unproven try.
func TestRev_NotChargedOnTheWire(t *testing.T) {
	for _, caps := range []bool{false, true} {
		clk, f, kv := newWorld()
		putAttempt(kv, attemptEntry{ID: "a", Unproven: []string{"ctx-old"}})
		f.terminateFails = true
		c := newReaderCharger(f, kv, "a")
		c.caps = caps
		out := runReader(t, c, clk)
		var m map[string]any
		json.Unmarshal(declineAnswerWith(1250, "gbp", out.reason, out.notCharged), &m)
		if _, there := m["not_charged"]; there || m["decline_code"] != "outcome_unknown" {
			t.Errorf("caps=%v: %v", caps, m)
		}
	}
	// A clock that went back: the record is "in the future", no inference.
	clk, f, kv := firstUnknown(t)
	clk.t = clk.t.Add(-time.Hour)
	f.start = clk.t
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); out.reason != "outcome_unknown" || len(f.checkouts) != 1 {
		t.Errorf("clock back: %+v checkouts=%d", out, len(f.checkouts))
	}
}

// ---------- Refunds ----------

// historyDown lets everything through but the transaction history.
type historyDown struct {
	*shopSumUp
	down *bool
	code int
}

func (h historyDown) call(m, p string, b []byte) ([]byte, int, bool) {
	if *h.down && strings.Contains(p, "/transactions/history") {
		if h.code == 0 {
			return nil, 0, false
		}
		return nil, h.code, true
	}
	return h.shopSumUp.call(m, p, b)
}

// Claim 2: "not refunded" must not free the payment when SumUp cannot be asked.
// SumUp shows this refund only as a history row (sandbox 2026-11-17) and the
// history read fails.
func TestRev_NotRefundedWhileTheHistoryCannotBeRead(t *testing.T) {
	for _, code := range []int{0, 500, 429} {
		for _, legs := range []bool{false, true} {
			s := newShop()
			s.rows, s.lose = true, 1
			w := newTill(t, s)
			w.legs = legs
			if r := w.refund("e1", 500); r != declineRefundUnknown || s.back("txn-1") != 500 {
				t.Fatalf("setup: %q back=%d", r, s.back("txn-1"))
			}
			s.now += 600
			down := true
			p := w.payload("e2", 500)
			p.ClosedRefunds = []closedRefund{{RefundID: "e1", Decision: "not_refunded"}}
			_, r := refundSale(historyDown{s, &down, code}, testMerchant, w.kv, w.links, p)
			if r != declineRefundNotSent || s.back("txn-1") != 500 {
				t.Errorf("history http %d legs=%v: %q, SumUp gave back %d of a 500 refund asked once more", code, legs, r, s.back("txn-1"))
			}
		}
	}
}

// Claim 2: SumUp shows two refunds of 500, the till has booked one. The manager
// says the second was not refunded. SumUp shows it was.
func TestRev_NotRefundedWhileSumUpShowsBoth(t *testing.T) {
	for _, legs := range []bool{false, true} {
		s := newShop()
		w := newTill(t, s)
		w.legs = legs
		if r := w.refund("e0", 500); r != "" {
			t.Fatal(r)
		}
		s.now += 30
		s.lose = 1
		if r := w.refund("e1", 500); r != declineRefundUnknown || s.back("txn-1") != 1000 {
			t.Fatalf("setup: %q back=%d", r, s.back("txn-1"))
		}
		s.now += 600
		if r := w.closed("e2", 200, `[{"refund_id":"e1","decision":"not_refunded"}]`); r != declineRefundNotSent || s.back("txn-1") != 1000 {
			t.Errorf("legs=%v: %q back=%d; SumUp shows two refunds of 500, one of them unbooked, and the open one was closed as not made (state %q)", legs, r, s.back("txn-1"), w.state("e1"))
		}
	}
}

// Claim 1 end to end, with a "restart" (fresh store objects each call are what
// the plugin has anyway) and SumUp errors in between.
func TestRev_Claim1WithErrorsBetween(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.lose = 1
		w.want("e1", 500, declineRefundUnknown, 1, 500)
		w.s.now += 400
		w.s.unreadable = true // SumUp answers 500 on the transaction
		w.want("e2", 500, declineRefundNotSent, 1, 500)
		w.want("e1", 500, declineRefundUnknown, 1, 500)
		w.s.unreadable = false
		w.s.pending = false
		w.want("e2", 500, declineRefundNotSent, 1, 500)
		w.want("e2", 500, declineRefundNotSent, 1, 500)
		w.want("e3", 500, declineRefundNotSent, 1, 500) // any new id
		w.want("e3", 300, "", 2, 800)                   // another amount is a new refund
		w.want("e2", 500, declineRefundNotSent, 2, 800)
		w.want("e1", 500, "", 2, 800) // its own repeat
		w.want("e2", 450, "", 3, 1250)
		w.want("e2", 450, "", 3, 1250)
		w.want("e1", 500, "", 3, 1250)
	})
}

// Claim 4: the same refund id runs twice at the same moment (the second call
// starts while the first one asks SumUp whether it answers).
func TestRev_SameRefundIDTwiceAtOnce(t *testing.T) {
	for _, legs := range []bool{false, true} {
		s := newShop()
		w := newTill(t, s)
		w.legs = legs
		inner := ""
		s.onGet = func() { inner = w.refund("e1", 500) }
		outer := w.refund("e1", 500)
		if s.back("txn-1") != 500 {
			t.Errorf("legs=%v: the same refund id ran twice at once: SumUp gave back %d (answers %q and %q)", legs, s.back("txn-1"), inner, outer)
		}
	}
}

// Claim 3: without closed_refunds an open part refund is never sent again, and
// nothing else of that amount goes out, whatever is asked and however late.
func TestRev_OlderTillNeverRepeats(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.hideEvents, w.s.lose = true, 1
		w.want("e1", 500, declineRefundUnknown, 1, 500)
		for i := 0; i < 3; i++ {
			w.s.now += 40 * day
			w.want("e1", 500, declineRefundUnknown, 1, 500)
			w.want("e2", 500, declineRefundNotSent, 1, 500)
			w.want("e3", 100, declineRefundNotSent, 1, 500)
		}
	})
}

// A manager's "refunded" about a refund that has no record here, and unknown
// words, change nothing; a wrong JSON type does not lose the payload.
func TestRev_ClosedRefundsOddInput(t *testing.T) {
	ev := parseEvent([]byte(`{"id":"e9","type":"payment.sumup.refund","payload":{"amount":500,"closed_refunds":"yes","original_payments":[{"transaction_ref":"txn-1","amount":1250}]}}`))
	if ev.Payload.Amount != 500 || len(ev.Payload.OriginalPayments) != 1 || len(ev.Payload.ClosedRefunds) != 0 {
		t.Errorf("payload lost: %+v", ev.Payload)
	}
	bothShapes(t, func(w *till) {
		w.s.hideEvents, w.s.lose = true, 1
		w.refund("e1", 500)
		for _, c := range []string{`[{"refund_id":"e1","decision":"Refunded"}]`, `[{"refund_id":"e1","decision":"NOT_REFUNDED"}]`, `[{"refund_id":" e1","decision":"not_refunded"}]`} {
			w.wantClosed("e2", 500, c, declineRefundNotSent, 1, 500)
		}
	})
}

// Claim 2 with a clock that moved: the till's clock was ten minutes off when
// the first refund went out. SumUp shows a refund of 500 that nobody booked.
func TestRev_NotRefundedWithAMovedClock(t *testing.T) {
	for _, legs := range []bool{false, true} {
		s := newShop()
		s.lose = 1
		w := newTill(t, s)
		w.legs = legs
		p := w.payload("e1", 500)
		p.Now = s.now + 600 // the till's clock is ahead
		if _, r := refundSale(s, testMerchant, w.kv, w.links, p); r != declineRefundUnknown || s.back("txn-1") != 500 {
			t.Fatalf("setup: %q", r)
		}
		s.now += 3600
		if r := w.closed("e2", 500, `[{"refund_id":"e1","decision":"not_refunded"}]`); r != declineRefundNotSent || s.back("txn-1") != 500 {
			t.Errorf("legs=%v: %q back=%d: SumUp shows an unbooked refund of 500, and a second 500 went out", legs, r, s.back("txn-1"))
		}
		// Without the decision the same state blocks, as it should.
		s2 := newShop()
		s2.lose = 1
		w2 := newTill(t, s2)
		w2.legs = legs
		p = w2.payload("e1", 500)
		p.Now = s2.now + 600
		refundSale(s2, testMerchant, w2.kv, w2.links, p)
		s2.now += 3600
		if r := w2.refund("e2", 500); r != declineRefundNotSent || s2.back("txn-1") != 500 {
			t.Errorf("legs=%v no decision: %q back=%d", legs, r, s2.back("txn-1"))
		}
	}
}
