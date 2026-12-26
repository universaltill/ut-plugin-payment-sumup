package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A payment nobody waits for any more (ut-docs#8848): New sale on an unclear
// payment. The cancel stops the machine itself, but only while SumUp says that
// this very checkout is still waiting: the stop call names no payment.

type leftoverSumUp struct {
	checkout string // status of "co-1"; "" = 404
	stopTo   string // what the checkout says after a stop
	stopCode int
	down     bool
	stops    int
	stopPath string
	onRead   func()
	reads    int
	calls    int // every request, also to an address SumUp does not know
}

func (f *leftoverSumUp) call(m, p string, b []byte) ([]byte, int, bool) {
	f.calls++
	switch {
	case f.down:
		return nil, 0, false
	case m == "GET" && strings.HasSuffix(p, "/readers/rdr_1/checkout/co-1"):
		f.reads++
		if f.onRead != nil {
			f.onRead()
		}
		if f.checkout == "" {
			return nil, 404, true
		}
		return []byte(`{"data":{"status":"` + f.checkout + `","payment_status":null}}`), 200, true
	case m == "POST" && strings.HasSuffix(p, "/terminate"):
		f.stops++
		f.stopPath = p
		if f.stopCode == 202 && f.stopTo != "" {
			f.checkout = f.stopTo
		}
		return nil, f.stopCode, true
	}
	return nil, 404, true
}

func cancelLeftover(t *testing.T, flag string, f *leftoverSumUp, kv kvStore, clk clock, p eventPayload) bool {
	t.Helper()
	return cancelHookFromSettings(withFlag(flag), func(string, string) sumupAPI { return f }, kv, clk, p)
}

func leftoverWorld() (*leftoverSumUp, memKV, *fakeClock) {
	kv := memKV{}
	_ = putAttempt(kv, attemptEntry{ID: "a", Ref: "cl-1", Checkout: "co-1", Reader: "rdr_1", At: 1_800_000_000 - 300})
	return &leftoverSumUp{checkout: "pending", stopTo: "cancelled", stopCode: 202}, kv, &fakeClock{t: time.Unix(1_800_000_000, 0)}
}

func TestCancelStopsALeftoverPayment(t *testing.T) {
	for _, flag := range []string{"", "false", "true"} {
		f, kv, clk := leftoverWorld()
		if !cancelLeftover(t, flag, f, kv, clk, eventPayload{AuthorizeRequestID: "a", Now: clk.t.Unix()}) {
			t.Errorf("preview %q: not taken", flag)
		}
		if f.stops != 1 || !strings.HasSuffix(f.stopPath, "/readers/rdr_1/terminate") {
			t.Errorf("preview %q: %d stops, last %q; want one on rdr_1", flag, f.stops, f.stopPath)
		}
		if cancelAsked(kv, "a") {
			t.Errorf("preview %q: a mark stays for a call that does not run: %q", flag, kv[cancelKey])
		}
	}
}

// There is one cancel mark. The hook can take seconds, and by then the cashier
// may have cancelled the next sale: that Cancel must stay.
func TestCancelOfALeftoverKeepsALaterCancel(t *testing.T) {
	for _, stopTo := range []string{"cancelled", ""} { // stopped, not stopped
		f, kv, clk := leftoverWorld()
		f.stopTo = stopTo
		f.onRead = func() { markCancel(kv, "b", clk.t.Unix()) }
		cancelLeftover(t, "true", f, kv, clk, eventPayload{AuthorizeRequestID: "a", ReaderKind: "solo", Now: clk.t.Unix()})
		if !cancelAsked(kv, "b") {
			t.Errorf("stop to %q: the later Cancel is gone, the mark is %q", stopTo, kv[cancelKey])
		}
	}
}

// Everything that does not prove that the machine still shows this payment
// stops nothing: another sale may be on it.
func TestCancelNeverStopsWhatItCannotProve(t *testing.T) {
	for _, c := range []struct {
		name  string
		edit  func(f *leftoverSumUp, kv memKV)
		taken bool // true = the machine no longer asks for this payment
		asks  int  // requests sent to SumUp
	}{
		{"paid", func(f *leftoverSumUp, _ memKV) { f.checkout = "successful" }, true, 1},
		{"failed", func(f *leftoverSumUp, _ memKV) { f.checkout = "failed" }, true, 1},
		{"cancelled", func(f *leftoverSumUp, _ memKV) { f.checkout = "cancelled" }, true, 1},
		// Sandbox 2026-12-26: an expired checkout was paid on the reader afterwards.
		{"expired", func(f *leftoverSumUp, _ memKV) { f.checkout = "expired" }, false, 1},
		{"a new word", func(f *leftoverSumUp, _ memKV) { f.checkout = "parked" }, false, 1},
		{"unknown to SumUp", func(f *leftoverSumUp, _ memKV) { f.checkout = "" }, false, 1},
		{"no connection", func(f *leftoverSumUp, _ memKV) { f.down = true }, false, 1},
		{"start answer lost, no checkout id", func(_ *leftoverSumUp, kv memKV) {
			_ = putAttempt(kv, attemptEntry{ID: "a", Ref: "ut-a-1", Reader: "rdr_1"})
		}, false, 0},
		{"Go payment", func(_ *leftoverSumUp, kv memKV) {
			_ = putAttempt(kv, attemptEntry{ID: "a", Ref: "utgo-a", Checkout: "co-1", Reader: "rdr_1"})
		}, false, 0},
		{"no record", func(_ *leftoverSumUp, kv memKV) { delete(kv, attemptsKey) }, false, 0},
	} {
		f, kv, clk := leftoverWorld()
		c.edit(f, kv)
		taken := cancelLeftover(t, "", f, kv, clk, eventPayload{AuthorizeRequestID: "a", Now: clk.t.Unix()})
		if f.stops != 0 || taken != c.taken || f.calls != c.asks {
			t.Errorf("%s: %d stops, taken %v, %d requests; want none, %v and %d", c.name, f.stops, taken, f.calls, c.taken, c.asks)
		}
	}
}

// SumUp does not confirm a stop, so the checkout is read again. While it still
// waits, the till is told that the stop did not work.
func TestCancelSaysWhenTheStopIsNotConfirmed(t *testing.T) {
	for name, edit := range map[string]func(f *leftoverSumUp){
		"accepted, still waiting": func(f *leftoverSumUp) { f.stopTo = "" },
		"machine offline":         func(f *leftoverSumUp) { f.stopCode = 422 },
	} {
		f, kv, clk := leftoverWorld()
		edit(f)
		start := clk.t
		if cancelLeftover(t, "", f, kv, clk, eventPayload{AuthorizeRequestID: "a", Now: clk.t.Unix()}) {
			t.Errorf("%s: taken", name)
		}
		if f.stops != 1 || clk.t.Sub(start) > 5*time.Second {
			t.Errorf("%s: %d stops in %s; want one, within the till's 8 s", name, f.stops, clk.t.Sub(start))
		}
	}
}

// While the payment call runs it is the only one that stops the machine: with
// the preview on it gets the mark, with the preview off nothing changes.
func TestCancelLeavesARunningPaymentToItsOwnCall(t *testing.T) {
	for _, flag := range []string{"true", ""} {
		clk, reader, kv := newWorld()
		f := &leftoverSumUp{checkout: "pending", stopCode: 202}
		seen := false
		c := newReaderCharger(reader, kv, "a")
		c.caps = flag == "true"
		c.wait = 225 * time.Second
		reader.onCall = func(m, p string) {
			if seen || clk.t.Sub(c.start) < 5*time.Second {
				return
			}
			seen = true
			if taken := cancelLeftover(t, flag, f, kv, clk, eventPayload{AuthorizeRequestID: "a", ReaderKind: "solo", Now: clk.t.Unix()}); taken != c.caps {
				t.Errorf("preview %q: taken %v", flag, taken)
			}
			if f.stops != 0 || f.reads != 0 {
				t.Errorf("preview %q: the cancel itself made %d stops, %d reads", flag, f.stops, f.reads)
			}
		}
		runWait(t, c, clk)
		if !seen {
			t.Fatalf("preview %q: the cancel never came", flag)
		}
		if runningNow(kv, "a", clk.t.Unix()) {
			t.Errorf("preview %q: the payment still counts as running after its call", flag)
		}
	}
}

// A call the till killed leaves its note; it is over when its time is over.
func TestRunningNoteEndsWithTheCallsTime(t *testing.T) {
	kv := memKV{}
	noteRunning(kv, "a", time.Unix(1000, 0), 0)
	if !runningNow(kv, "a", 1029) || runningNow(kv, "a", 1031) || runningNow(kv, "b", 1001) {
		t.Errorf("30 s call: %q", kv[runningKey])
	}
	noteRunning(kv, "a", time.Unix(1000, 0), 4*time.Minute)
	if !runningNow(kv, "a", 1239) || runningNow(kv, "a", 1241) || runningNow(kv, "a", 900) {
		t.Errorf("4 min call: %q", kv[runningKey])
	}
}

// Storage that cannot be written never stops a payment from being taken.
func TestRunningNoteIsBestEffort(t *testing.T) {
	noteRunning(failingRunningKV{memKV{}}, "a", time.Unix(1000, 0), 0)
}

type failingRunningKV struct{ memKV }

func (k failingRunningKV) put(string, []byte) error { return errors.New("full") }
