package main

import (
	"testing"
	"time"
)

// Independent review of PR 35 (2026-12-24). In the sandbox (2026-11-17) SumUp
// answered 404 for about 40 s before a refused payment showed (the note does not
// say when Pay was pressed), and for about 15 s while a checkout was still
// pending. So "the checkout is over and there is
// no transaction" proves nothing at first.

const sandboxLag = 40 * time.Second

// The customer paid just before the reader was stopped. SumUp calls the
// checkout cancelled at once and shows the payment 40 s later.
func TestPaymentShownLateIsNeverReportedAsAnEnd(t *testing.T) {
	for _, says := range []string{"cancelled", "failed"} {
		clk, f, kv := newWorld()
		f.checkoutSays, f.visibleAfter = says, sandboxLag
		f.tapAt, f.procDur = 194*time.Second, time.Second
		if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); !out.approved || f.charged() != 1 {
			t.Errorf("%s: %+v charged=%d", says, out, f.charged())
		}

		// An older till gives 24 s: not known now, found by the next Pay.
		clk, f, kv = newWorld()
		f.checkoutSays, f.visibleAfter = says, sandboxLag
		f.tapAt, f.procDur = 17*time.Second, time.Second
		if out := runWait(t, newCapsCharger(f, kv, "a", 0), clk); out.reason != "outcome_unknown" {
			t.Errorf("%s, 24 s: %+v", says, out)
		}
		clk.sleep(40 * time.Second)
		if out := runWait(t, newCapsCharger(f, kv, "a", 0), clk); !out.approved || len(f.checkouts) != 1 {
			t.Errorf("%s, next Pay: %+v checkouts=%d", says, out, len(f.checkouts))
		}
	}
}

func TestRefusedCardShownLate(t *testing.T) {
	clk, f, kv := newWorld()
	f.declineAt, f.visibleAfter = 10*time.Second, sandboxLag
	c := newCapsCharger(f, kv, "a", 285*time.Second)
	if out := runWait(t, c, clk); out.reason != "payment_failed" || clk.t.Sub(c.start) < 50*time.Second {
		t.Fatalf("%+v after %s", out, clk.t.Sub(c.start))
	}
	clk, f, kv = newWorld()
	f.declineAt, f.visibleAfter = 10*time.Second, sandboxLag
	if out := runWait(t, newCapsCharger(f, kv, "a", 0), clk); out.reason != "outcome_unknown" {
		t.Fatalf("24 s: %+v", out)
	}
	clk.sleep(30 * time.Second)
	if out := runWait(t, newCapsCharger(f, kv, "a", 0), clk); out.reason != "payment_failed" || len(f.checkouts) != 1 {
		t.Fatalf("next Pay: %+v", out)
	}
}

// No transaction ever comes: the end is told only after a minute of looking,
// counted across two taps of Pay.
func TestEndWithoutATransactionTakesAMinute(t *testing.T) {
	clk, f, kv := newWorld()
	if out := runWait(t, newCapsCharger(f, kv, "a", 0), clk); out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
	clk.sleep(10 * time.Second)
	if out := runWait(t, newCapsCharger(f, kv, "a", 0), clk); out.reason != "outcome_unknown" || len(f.checkouts) != 1 {
		t.Fatalf("too early: %+v", out)
	}
	clk.sleep(60 * time.Second)
	c := newCapsCharger(f, kv, "a", 0)
	if out := runWait(t, c, clk); out.reason != "cancelled" || len(f.checkouts) != 1 || clk.t.Sub(c.start) > 5*time.Second {
		t.Fatalf("%+v checkouts=%d after %s", out, len(f.checkouts), clk.t.Sub(c.start))
	}
}

// payment_status contradicts the checkout's end: never an end, however long.
func TestPaymentStatusCanForbidTheEnd(t *testing.T) {
	for _, st := range []string{"successful", "SUCCESSFUL", "pending", "something new"} {
		clk, f, kv := newWorld()
		f.payStatus = st
		for try := 0; try < 3; try++ {
			if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); out.reason != "outcome_unknown" || len(f.checkouts) != 1 {
				t.Errorf("%s try %d: %+v checkouts=%d", st, try, out, len(f.checkouts))
			}
			clk.sleep(10 * time.Minute)
		}
	}
	for _, st := range []string{"failed", "CANCELLED"} {
		clk, f, kv := newWorld()
		f.payStatus = st
		if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); out.reason != "reader_timeout" {
			t.Errorf("%s: %+v", st, out)
		}
	}
}

// SumUp no longer knows the checkout: a tap near the end of a long wait may
// still be on its way, so an idle reader is no proof at once.
func TestIdleReaderIsNoProofAtOnce(t *testing.T) {
	clk, f, kv := newWorld()
	f.getCheckoutBad, f.visibleAfter = true, sandboxLag
	f.tapAt, f.procDur = 119*time.Second, time.Second
	c := newCapsCharger(f, kv, "a", 165*time.Second)
	if out := runWait(t, c, clk); out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
	if out := runWait(t, newCapsCharger(f, kv, "a", 0), clk); !out.approved || len(f.checkouts) != 1 {
		t.Fatalf("%+v checkouts=%d", out, len(f.checkouts))
	}
	// Nothing was ever paid, but only the inference says so (sale.go): still
	// unknown, and the next Pay may start afresh (notcharged_test.go).
	clk, f, kv = newWorld()
	f.getCheckoutBad = true
	runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk)
	if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); out.reason != "outcome_unknown" || len(f.checkouts) != 1 {
		t.Fatalf("%+v checkouts=%d", out, len(f.checkouts))
	}
}

func TestSettleDoesNotStopAnotherSaleOnTheReader(t *testing.T) {
	clk, f, kv := newWorld()
	runWait(t, newCapsCharger(f, kv, "a", 0), clk)
	n := f.terminates
	for _, c := range []struct {
		wait time.Duration
		want string
	}{{5 * time.Second, "outcome_unknown"}, {2 * time.Minute, "cancelled"}} {
		clk.sleep(c.wait)
		if out := runWait(t, newCapsCharger(f, kv, "a", 0), clk); out.reason != c.want || f.terminates != n {
			t.Fatalf("after %s: %+v terminates %d -> %d", c.wait, out, n, f.terminates)
		}
	}
}

// SumUp takes the end back (payment_status now says something else): the
// minute starts again.
func TestEndTakenBackStartsTheMinuteAgain(t *testing.T) {
	clk, f, kv := newWorld()
	runWait(t, newCapsCharger(f, kv, "a", 0), clk)
	clk.sleep(2 * time.Minute)
	f.payStatus = "pending"
	if out := runWait(t, newCapsCharger(f, kv, "a", 0), clk); out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
	f.payStatus = ""
	if out := runWait(t, newCapsCharger(f, kv, "a", 0), clk); out.reason != "outcome_unknown" {
		t.Fatalf("no new minute: %+v", out)
	}
}

// ---- a Cancel that comes before the plugin runs ----

func earlyCancel(t *testing.T, kv kvStore, id string, clk *fakeClock) {
	t.Helper()
	if !cancelHook(true, "solo", kv, eventPayload{AuthorizeRequestID: id, Now: clk.t.Unix()}) {
		t.Fatal("cancel not taken")
	}
}

func TestCancelBeforeThePluginStarts(t *testing.T) {
	clk, f, kv := newWorld()
	f.tapAt = 2 * time.Second
	earlyCancel(t, kv, "a", clk)
	clk.sleep(3 * time.Second)
	if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); out.reason != "cancelled" || len(f.checkouts) != 0 {
		t.Fatalf("%+v checkouts=%d", out, len(f.checkouts))
	}
	// That Cancel is used up: the next Pay of the same basket runs.
	retap(f, clk, time.Second, 2*time.Second)
	if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); !out.approved {
		t.Fatalf("%+v", out)
	}
}

// It stops only its own payment, and not one that comes much later.
func TestOldOrForeignCancelStopsNothing(t *testing.T) {
	for _, c := range []struct {
		id   string
		wait time.Duration
		want bool // approved
	}{{"b", 0, true}, {"a", 6 * time.Minute, true}, {"a", 4 * time.Minute, false}} {
		clk, f, kv := newWorld()
		earlyCancel(t, kv, c.id, clk)
		retap(f, clk, c.wait, 2*time.Second)
		if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); out.approved != c.want {
			t.Errorf("cancel of %s %s before: %+v", c.id, c.wait, out)
		}
	}
}

// An earlier try of the basket was paid: paid stays paid.
func TestEarlyCancelDoesNotHideAnEarlierPayment(t *testing.T) {
	clk, f, kv := newWorld()
	f.tapAt, f.procDur, f.visibleAfter = 17*time.Second, time.Second, sandboxLag
	runWait(t, newCapsCharger(f, kv, "a", 0), clk)
	clk.sleep(time.Minute)
	earlyCancel(t, kv, "a", clk)
	if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); !out.approved || len(f.checkouts) != 1 {
		t.Fatalf("%+v", out)
	}
}

// ---- the outcome lookup uses the same rule and writes nothing ----

func TestStatusEndNeedsAMinuteToo(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).Unix() // statusOf's clock
	for _, c := range []struct {
		name  string
		ended int64
		pay   string
		want  string
	}{
		{"never seen over", 0, "", "pending"}, {"just now", now - 59, "", "pending"},
		{"a minute ago", now - 60, "", "cancelled"}, {"but paid", now - 600, "successful", "pending"},
	} {
		clk := &fakeClock{t: time.Unix(now, 0)}
		f := newFakeSumUp(clk)
		f.latency, f.payStatus = 0, c.pay
		f.checkouts = []*fakeCheckout{{clientTxn: "cl", ended: "cancelled", reader: "rdr_1"}}
		kv := memKV{}
		putAttempt(kv, attemptEntry{ID: "a", Ref: "cl", Checkout: "co-cl", Reader: "rdr_1", Ended: c.ended})
		before := kv[attemptsKey]
		if m := statusOf(t, f, kv, eventPayload{AuthorizeRequestID: "a", Amount: 1250}); m["outcome"] != c.want {
			t.Errorf("%s: %v want %s", c.name, m, c.want)
		}
		if kv[attemptsKey] != before {
			t.Errorf("%s: the record changed", c.name)
		}
	}
}
