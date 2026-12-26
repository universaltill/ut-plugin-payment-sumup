package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

// Cancel around a Pay again whose earlier payment is still open, preview off
// (ut-docs#8948). Tills v0.44.0 to v0.46.1 send the same request id again; the
// plugin starts a new checkout when the earlier one is over. Only the time the
// till sent each event tells a Cancel of this Pay from one before it.

// payAgainWorld: one checkout of "a" waits on the reader and nobody follows it.
func payAgainWorld(t *testing.T) (*fakeClock, *fakeSumUp, memKV) {
	t.Helper()
	clk, f, kv := newWorld()
	f.terminateFails = true // the sandbox shows a stopped checkout as FAILED
	f.call("POST", "/v0.1/merchants/M1/readers/rdr_1/checkout", []byte(`{}`))
	if err := putAttempt(kv, attemptEntry{ID: "a", Ref: "ctx-a", Checkout: "co-ctx-a", Reader: "rdr_1", At: clk.t.Unix()}); err != nil {
		t.Fatal(err)
	}
	clk.sleep(10 * time.Second)
	return clk, f, kv
}

func cancelPay(f *fakeSumUp, kv kvStore, clk clock, id string, sent int64) bool {
	return cancelHookFromSettings(withFlag(""), func(string, string) sumupAPI { return f }, kv, clk,
		eventPayload{AuthorizeRequestID: id, Now: clk.now().Unix(), Sent: sent})
}

func payAgain(t *testing.T, f *fakeSumUp, kv memKV, clk *fakeClock, sent int64) readerOutcome {
	t.Helper()
	c, _, _ := planCharge(withFlag(""), "", chargeBase{api: f, clk: clk, kv: kv, affiliateKey: "aff", merchantCode: "M1",
		currency: "gbp", readerID: "rdr_1", requestID: "a", amount: 1250, sent: sent})
	f.start, f.tapAt = clk.t, 3*time.Second // the customer pays whatever the reader asks for
	return runReader(t, c, clk)
}

func TestCancelAfterPayAgainStartsNoNewPayment(t *testing.T) {
	for _, late := range []time.Duration{0, 2 * time.Second} { // the same second, and later
		clk, f, kv := payAgainWorld(t)
		sent := clk.t.Unix() // Pay again waits for its turn
		clk.sleep(late)
		if !cancelPay(f, kv, clk, "a", clk.t.Unix()) {
			t.Fatalf("%s: the Cancel was not taken", late)
		}
		out := payAgain(t, f, kv, clk, sent)
		if len(f.checkouts) != 1 || f.charged() != 0 {
			t.Errorf("%s: %d checkouts, %d charged; want no new one", late, len(f.checkouts), f.charged())
		}
		if out.approved || out.reason != "cancelled" || !out.notCharged {
			t.Errorf("%s: %+v; want cancelled, not charged", late, out)
		}
		// That Cancel was for one Pay: the next is a new payment.
		if out := payAgain(t, f, kv, clk, clk.t.Unix()); !out.approved {
			t.Errorf("%s: the next Pay: %+v", late, out)
		}
	}
}

func TestCancelBeforePayAgainDoesNotStopIt(t *testing.T) {
	clk, f, kv := payAgainWorld(t)
	if !cancelPay(f, kv, clk, "a", clk.t.Unix()) {
		t.Fatal("the Cancel was not taken")
	}
	if out := payAgain(t, f, kv, clk, clk.t.Unix()); !out.approved || len(f.checkouts) != 2 {
		t.Errorf("Pay again after the Cancel: %+v, %d checkouts", out, len(f.checkouts))
	}
}

// The hook can be handled late. The time the till sent the Cancel counts.
func TestCancelHandledLateDoesNotStopALaterPay(t *testing.T) {
	clk, f, kv := payAgainWorld(t)
	cancelled := clk.t.Unix()
	clk.sleep(2 * time.Second)
	if !cancelPay(f, kv, clk, "a", cancelled) {
		t.Fatal("the Cancel was not taken")
	}
	if out := payAgain(t, f, kv, clk, cancelled+1); !out.approved {
		t.Errorf("a Pay sent after the Cancel: %+v", out)
	}
}

// main.go is built for wasip1 only, so no test runs it. Without this field a
// Pay that waited counts from its late start and the Cancel is missed.
func TestMainPassesTheSendTime(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "sent: ev.Payload.Sent,") {
		t.Error("main.go does not pass the time the till sent the Pay")
	}
}

// Between the Cancel's first look and its mark Pay again may have started. It
// is the one that acts then, and the till is not told that the Cancel worked.
func TestCancelWhilePayAgainStarts(t *testing.T) {
	clk, f, kv := payAgainWorld(t)
	noteRunning(kv, "a", clk.t, 0)
	sent := clk.t.Unix()
	if cancelPay(f, kv, clk, "a", sent) {
		t.Error("taken, but a payment call runs")
	}
	if f.terminates != 0 {
		t.Error("the Cancel stopped the reader beside a running call")
	}
	f.call("POST", "/v0.1/merchants/M1/readers/rdr_1/terminate", nil) // the earlier one ends
	if out := payAgain(t, f, kv, clk, sent); out.approved || len(f.checkouts) != 1 {
		t.Errorf("%+v, %d checkouts; want no new one", out, len(f.checkouts))
	}
}

func TestCancelOfAnotherPaymentDoesNotStopPayAgain(t *testing.T) {
	clk, f, kv := payAgainWorld(t)
	_ = putAttempt(kv, attemptEntry{ID: "b", Ref: "ctx-z", Checkout: "co-ctx-z", Reader: "rdr_1", At: clk.t.Unix()})
	sent := clk.t.Unix()
	cancelPay(f, kv, clk, "b", sent)
	f.call("POST", "/v0.1/merchants/M1/readers/rdr_1/terminate", nil) // the earlier one ends
	if out := payAgain(t, f, kv, clk, sent); !out.approved {
		t.Errorf("%+v", out)
	}
}

// A Cancel that cannot be written down cannot reach a Pay again that is on its
// way, so the till is not told that it worked.
func TestCancelThatIsNotKeptIsNotTaken(t *testing.T) {
	clk, f, kv := payAgainWorld(t)
	if cancelPay(f, failingRunningKV{kv}, clk, "a", clk.t.Unix()) {
		t.Error("taken")
	}
}

func TestEventTimeIsRead(t *testing.T) {
	if got := parseEvent([]byte(`{"timestamp":"2027-01-15T08:00:00Z","payload":{}}`)).Payload.Sent; got != 1_800_000_000 {
		t.Errorf("sent %d", got)
	}
	if got := parseEvent([]byte(`{"timestamp":"soon","payload":{}}`)).Payload.Sent; got != 0 {
		t.Errorf("bad time: %d", got)
	}
}
