package main

import (
	"strings"
	"testing"
	"time"
)

// The capability flow of the Solo reader (preview on): the till's declared
// wait (authorize_wait_seconds, ut-docs#8740), the cashier's Cancel and
// SumUp's "Get a Reader Checkout" (developer.sumup.com/api/readers/
// get-checkout). All against a fake made from the public docs.

func newCapsCharger(f *fakeSumUp, kv memKV, id string, wait time.Duration) *readerCharger {
	c := newReaderCharger(f, kv, id)
	c.caps, c.wait = true, wait
	return c
}

func runWait(t *testing.T, c *readerCharger, clk *fakeClock) readerOutcome {
	t.Helper()
	c.start = clk.t
	out := c.run()
	gate := c.wait
	if gate < 30*time.Second {
		gate = 30 * time.Second
	}
	if took := clk.t.Sub(c.start); took > gate-5*time.Second {
		t.Fatalf("took %s of a %s gate: less than the 5 s margin", took, gate)
	}
	return out
}

func TestBudgetFollowsTheTillsWait(t *testing.T) {
	for _, c := range []struct{ wait, poll, hard time.Duration }{
		{0, pollBudget, hardDeadline}, {30 * time.Second, pollBudget, hardDeadline},
		{59 * time.Second, pollBudget, hardDeadline},
		{165 * time.Second, 120 * time.Second, 145 * time.Second},
		{225 * time.Second, 135 * time.Second, 205 * time.Second},
		{285 * time.Second, 195 * time.Second, 265 * time.Second},
		{time.Hour, 210 * time.Second, 280 * time.Second}, // no value above 300 s is believed
	} {
		if got := budgetFor(c.wait); got.poll != c.poll || got.hard != c.hard {
			t.Errorf("%s: %+v", c.wait, got)
		}
	}
}

func TestLongWaitTakesALateTap(t *testing.T) {
	clk, f, kv := newWorld()
	f.tapAt = 100 * time.Second
	out := runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk)
	if !out.approved || f.terminates != 0 || f.charged() != 1 {
		t.Fatalf("%+v terminates=%d", out, f.terminates)
	}
}

// The end of a stopped checkout is known now: reader_timeout, not unknown.
func TestStoppedCheckoutIsADefiniteTimeout(t *testing.T) {
	clk, f, kv := newWorld()
	if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); out.approved || out.reason != "reader_timeout" {
		t.Fatalf("%+v", out)
	}
	// The till was told: the next Pay is a new payment.
	retap(f, clk, time.Second, 2*time.Second)
	if out := runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk); !out.approved || len(f.checkouts) != 2 || f.charged() != 1 {
		t.Fatalf("%+v checkouts=%d", out, len(f.checkouts))
	}
}

func TestStoppedCheckoutWithoutProofStaysUnknown(t *testing.T) {
	clk, f, kv := newWorld()
	f.getCheckoutBad = true
	if out := runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk); out.approved || out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
	// The next Pay settles and reports; it never starts a payment by itself.
	f.getCheckoutBad = false
	retap(f, clk, time.Second, 0)
	if out := runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk); out.reason != "cancelled" || len(f.checkouts) != 1 {
		t.Fatalf("%+v checkouts=%d", out, len(f.checkouts))
	}
	retap(f, clk, time.Second, 2*time.Second)
	if out := runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk); !out.approved || len(f.checkouts) != 2 {
		t.Fatalf("%+v checkouts=%d", out, len(f.checkouts))
	}
}

func TestCardRefusedIsDefinite(t *testing.T) {
	clk, f, kv := newWorld()
	f.declineAt = 20 * time.Second
	out := runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk)
	if out.approved || out.reason != "payment_failed" || f.terminates != 0 {
		t.Fatalf("%+v terminates=%d", out, f.terminates)
	}
}

// SumUp ends a checkout the reader never started; no transaction appears.
func TestCheckoutEndedBySumUpDoesNotWaitForTheWholeBudget(t *testing.T) {
	clk, f, kv := newWorld()
	f.expireAt = 20 * time.Second
	c := newCapsCharger(f, kv, "a", 225*time.Second)
	out := runWait(t, c, clk)
	if out.approved || out.reason != "payment_failed" || clk.t.Sub(c.start) > 95*time.Second {
		t.Fatalf("%+v after %s", out, clk.t.Sub(c.start))
	}
}

func TestCashierCancel(t *testing.T) {
	clk, f, kv := newWorld()
	n := 0
	f.onCall = func(m, p string) {
		if n++; n == 10 {
			if !cancelHook(true, "solo", kv, eventPayload{AuthorizeRequestID: "a"}) {
				t.Error("cancel not taken")
			}
		}
	}
	c := newCapsCharger(f, kv, "a", 225*time.Second)
	if out := runWait(t, c, clk); out.approved || out.reason != "cancelled" || f.terminates != 1 {
		t.Fatalf("%+v terminates=%d", out, f.terminates)
	}
	if d := clk.t.Sub(c.start); d > 80*time.Second {
		t.Fatalf("cancel took effect after %s", d)
	}
	// The till sends the same id again for the same basket: the old Cancel is over.
	f.onCall = nil
	retap(f, clk, time.Second, 2*time.Second)
	if out := runWait(t, newCapsCharger(f, kv, "a", 225*time.Second), clk); !out.approved {
		t.Fatalf("%+v", out)
	}
}

// The customer paid before the cancel arrived: paid is paid.
func TestCashierCancelAfterTheTapIsPaid(t *testing.T) {
	clk, f, kv := newWorld()
	f.tapAt, f.procDur = 5*time.Second, 6*time.Second
	f.onCall = func(m, p string) {
		if clk.t.Sub(f.start) > 6*time.Second {
			markCancel(kv, "a", 1_700_000_000)
		}
	}
	if out := runWait(t, newCapsCharger(f, kv, "a", 225*time.Second), clk); !out.approved || f.charged() != 1 {
		t.Fatalf("%+v", out)
	}
}

// Cancel with no proof of the end: the cashier is told soon, and told unknown.
func TestCashierCancelWithoutProofIsUnknownSoon(t *testing.T) {
	clk, f, kv := newWorld()
	f.getCheckoutBad = true
	f.onCall = func(m, p string) {
		if clk.t.Sub(f.start) > 6*time.Second {
			markCancel(kv, "a", 1_700_000_000)
		}
	}
	c := newCapsCharger(f, kv, "a", 285*time.Second)
	if out := runWait(t, c, clk); out.reason != "outcome_unknown" || clk.t.Sub(c.start) > 85*time.Second {
		t.Fatalf("%+v after %s", out, clk.t.Sub(c.start))
	}
}

func TestCancelHookIsNotTakenWhenItCannotAct(t *testing.T) {
	kv := memKV{}
	p := eventPayload{AuthorizeRequestID: "a"}
	if cancelHook(false, "solo", kv, p) || cancelHook(true, "go", kv, p) || cancelHook(true, "solo", kv, eventPayload{}) || len(kv) != 0 {
		t.Fatalf("taken, storage %v", kv)
	}
}

// Dark: a marker changes nothing and Get checkout is never called.
func TestDarkFlowIgnoresCancelAndGetCheckout(t *testing.T) {
	clk, f, kv := newWorld()
	markCancel(kv, "a", 1_700_000_000)
	c := newReaderCharger(f, kv, "a")
	c.wait = 225 * time.Second
	if out := runReader(t, c, clk); out.reason != "outcome_unknown" || f.getCheckouts != 0 {
		t.Fatalf("%+v reads=%d", out, f.getCheckouts)
	}
	// The record names the checkout and the reader for the outcome lookup only
	// (status.go, v1.14.5): Pay again reads neither.
	clk.t = clk.t.Add(10 * time.Minute)
	if runReader(t, newReaderCharger(f, kv, "a"), clk); f.getCheckouts != 0 {
		t.Fatalf("Pay again read the checkout %d times", f.getCheckouts)
	}
}

// The tip screen lasts 30 to 120 s: asked only when the till waits long enough.
func TestTipScreenNeedsALongEnoughWait(t *testing.T) {
	for _, c := range []struct {
		wait time.Duration
		tip  int
		want bool
	}{{0, 30, false}, {165 * time.Second, 60, true}, {165 * time.Second, 120, false}, {225 * time.Second, 120, false}, {285 * time.Second, 120, true}} {
		clk, f, kv := newWorld()
		f.tapAt = time.Second
		ch := newCapsCharger(f, kv, "a", c.wait)
		ch.tipRates, ch.tipTimeout = []float64{0.1, 0.15, 0.2}, c.tip
		runWait(t, ch, clk)
		if got := strings.Contains(string(f.checkoutBodies[0]), "tip_rates"); got != c.want {
			t.Errorf("wait %s tip %ds: tip screen %v, want %v", c.wait, c.tip, got, c.want)
		}
	}
}

// The reader was changed between two taps of Pay: the first payment is
// settled on the reader that has it.
func TestSettleGoesToTheReaderThatHasThePayment(t *testing.T) {
	clk, f, kv := newWorld()
	f.getCheckoutBad = true
	runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk)
	f.getCheckoutBad = false
	c := newCapsCharger(f, kv, "a", 165*time.Second)
	c.readerID = "rdr_2"
	if out := runWait(t, c, clk); out.reason != "cancelled" {
		t.Fatalf("%+v", out)
	}
}

// SumUp answered the start with an error that proves nothing.
func TestLostStartIsUnknownWhenSumUpIsReachable(t *testing.T) {
	clk, f, kv := newWorld()
	f.startStatus = 500
	if out := runWait(t, newCapsCharger(f, kv, "a", 165*time.Second), clk); out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
}

// Preview off: a payment found late after a lost start is still approved, up
// to the same 24 s as before.
func TestDarkLostStartStillLooksUntilTheHardDeadline(t *testing.T) {
	clk, f, kv := newWorld()
	f.startNetFail = true
	f.tapAt, f.procDur = 100*time.Millisecond, 18*time.Second
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); !out.approved {
		t.Fatalf("%+v", out)
	}
}
