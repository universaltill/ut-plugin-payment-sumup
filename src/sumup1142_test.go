package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// v1.14.2, after the reviewer's second look at PR 36.

// twoTries leaves request "a" with ctx-a unproven and the later try ctx-b on
// record, already over (FAILED).
func twoTries(t *testing.T) (*fakeClock, *fakeSumUp, memKV) {
	t.Helper()
	clk, f, kv := firstUnknown(t)
	f.terminateFails = true
	retap(f, clk, 120*time.Second, 0)
	runReader(t, newReaderCharger(f, kv, "a"), clk)
	if rec, _ := findAttempt(kv, "a"); rec.Ref != "ctx-b" || len(rec.Unproven) != 1 || f.checkouts[1].status != "FAILED" {
		t.Fatalf("setup: %+v", rec)
	}
	return clk, f, kv
}

// The later try is over: nothing to stop. A terminate would stop another
// sale's checkout on the same reader (a reader shared by two tills).
func TestStopLaterLeavesAnotherSaleAlone(t *testing.T) {
	clk, f, kv := twoTries(t)
	other := &fakeCheckout{clientTxn: "ctx-other", waiting: true}
	f.checkouts = append(f.checkouts, other)
	f.checkouts[0].status, f.checkouts[0].tapped = "SUCCESSFUL", clk.t
	n := f.terminates
	retap(f, clk, 10*time.Second, 0)
	if out := runReader(t, newReaderCharger(f, kv, "a"), clk); !out.approved {
		t.Fatalf("%+v", out)
	}
	if f.terminates != n || !other.waiting {
		t.Errorf("terminates %d -> %d, other sale waiting=%v", n, f.terminates, other.waiting)
	}
}

// The warning about two payments names the try that was paid, and the later one.
func TestTwoPaymentsWarningNamesThePaidTry(t *testing.T) {
	var logs []string
	logHook = func(m string) { logs = append(logs, m) }
	t.Cleanup(func() { logHook = nil })
	kv := memKV{}
	clk := &fakeClock{t: time.Unix(sentUnix, 0)}
	putAttempt(kv, attemptEntry{ID: "a", Ref: "ctx-c", Unproven: []string{"ctx-a", "ctx-b"}})
	api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		for _, paid := range []string{"ctx-b", "ctx-c"} {
			if strings.Contains(p, "client_transaction_id="+paid) {
				return []byte(fmt.Sprintf(`{"id":"txn-paid-%s","status":"SUCCESSFUL","amount":12.5}`, paid)), 200, true
			}
		}
		return nil, 404, true
	})
	c := &readerCharger{api: api, clk: clk, kv: kv, affiliateKey: "k", merchantCode: "M", readerID: "r", requestID: "a", currency: "gbp", amount: 1250, start: clk.t}
	if out := c.run(); !out.approved || out.authCode != "txn-paid-ctx-b" {
		t.Fatalf("%+v", out)
	}
	all := strings.Join(logs, "\n")
	if !strings.Contains(all, "two payments") || !strings.Contains(all, maskRef("txn-paid-ctx-b")) || !strings.Contains(all, maskRef("txn-paid-ctx-c")) {
		t.Errorf("warning: %s", all)
	}
}

// A refund that never went through (void) is not one this till has made.
func TestVoidIsNotBooked(t *testing.T) {
	kv, links := legEnv()
	st := refundsOf(kv, links)
	st.save(refundRecord{ID: "e0", Ref: "txn-1", State: refundVoid, Amount: 500, At: sentUnix})
	if !st.unbooked(txView{ok: true, refunds: []refundSeen{{minor: 500}}}, "txn-1", "e1", 500) {
		t.Error("a void refund was counted as made")
	}
	st.save(refundRecord{ID: "e2", Ref: "txn-1", State: refundDone, Amount: 500, At: sentUnix})
	if st.unbooked(txView{ok: true, refunds: []refundSeen{{minor: 500}}}, "txn-1", "e1", 500) {
		t.Error("a made refund was not counted")
	}
}

// One claim per call: another call of the same refund id holds one, so
// nothing is sent; an old claim of a call that died is no hold.
func TestRefundClaims(t *testing.T) {
	for _, legs := range []bool{false, true} {
		s := newShop()
		w := newTill(t, s)
		w.legs = legs
		st := refundsOf(w.kv, w.links)
		st.blobs.put(claimPrefix("e1")+fmt.Sprintf("%d-x", s.now-1), []byte("{}"))
		if r := w.refund("e1", 500); r == "" || s.posts != 0 {
			t.Errorf("legs=%v held: %q posts=%d", legs, r, s.posts)
		}
		s2 := newShop()
		w2 := newTill(t, s2)
		w2.legs = legs
		refundsOf(w2.kv, w2.links).blobs.put(claimPrefix("e1")+fmt.Sprintf("%d-x", s2.now-int64(claimLease.Seconds())-1), []byte("{}"))
		if r := w2.refund("e1", 500); r != "" || s2.back("txn-1") != 500 {
			t.Errorf("legs=%v stale claim: %q back=%d", legs, r, s2.back("txn-1"))
		}
		names, _ := refundsOf(w2.kv, w2.links).blobs.list()
		for _, n := range names {
			if strings.HasPrefix(n, claimPrefix("e1")) && !strings.HasSuffix(n, "-x") {
				t.Errorf("legs=%v: own claim left behind: %s", legs, n)
			}
		}
	}
}

// Go sends the same id again: it is on the list once.
func TestUnprovenListHasNoDoubles(t *testing.T) {
	kv := memKV{}
	rec := attemptEntry{ID: "a", Ref: "utgo-a", Unproven: []string{"utgo-a"}}
	if !inferred(kv, rec, rec) {
		t.Fatal("not written")
	}
	if got, _ := findAttempt(kv, "a"); len(got.Unproven) != 1 {
		t.Errorf("%v", got.Unproven)
	}
}

// claimHook runs hook once, just before this call writes its claim.
type claimHook struct {
	*fakeBlobs
	hook func()
}

func (h *claimHook) put(name string, b []byte) error {
	if strings.HasPrefix(name, "rc-") && h.hook != nil {
		f := h.hook
		h.hook = nil
		f()
	}
	return h.fakeBlobs.put(name, b)
}

// The same id runs to its end just before the claim is written: the record is
// read again after the claim, so the first call sends nothing.
func TestSameIDEndedJustBeforeTheClaim(t *testing.T) {
	for _, legs := range []bool{false, true} {
		s := newShop()
		hb := &claimHook{fakeBlobs: newFakeBlobs()}
		w := &till{t: t, s: s, kv: memKV{}, links: linkStore{blobs: hb}, legs: legs}
		hb.hook = func() { w.refund("e1", 500) }
		w.refund("e1", 500)
		if s.back("txn-1") != 500 {
			t.Errorf("legs=%v: back %d", legs, s.back("txn-1"))
		}
	}
}

// failingClaims refuses every claim write; the rest works.
type failingClaims struct{ *fakeBlobs }

func (f failingClaims) put(name string, b []byte) error {
	if strings.HasPrefix(name, "rc-") {
		return fmt.Errorf("blob: -2")
	}
	return f.fakeBlobs.put(name, b)
}

// A claim that cannot be written: nothing was sent, and the till may say so.
func TestClaimNotWrittenIsNotSent(t *testing.T) {
	for _, legs := range []bool{false, true} {
		s := newShop()
		w := &till{t: t, s: s, kv: memKV{}, links: linkStore{blobs: failingClaims{newFakeBlobs()}}, legs: legs}
		if r := w.refund("e1", 500); r != declineRefundNotSent || s.posts != 0 {
			t.Errorf("legs=%v: %q posts=%d", legs, r, s.posts)
		}
	}
}

// Expired claims of the same id are deleted when seen; another id's stay.
func TestExpiredClaimsAreDeleted(t *testing.T) {
	s := newShop()
	b := newFakeBlobs()
	w := &till{t: t, s: s, kv: memKV{}, links: linkStore{blobs: b}}
	old := fmt.Sprintf("%s%d-aaaaaa", claimPrefix("e1"), s.now-600)
	future := fmt.Sprintf("%s%d-bbbbbb", claimPrefix("e1"), s.now+3600)
	other := fmt.Sprintf("%s%d-cccccc", claimPrefix("e9"), s.now-600)
	for _, n := range []string{old, future, other} {
		b.put(n, []byte("{}"))
	}
	if r := w.refund("e1", 500); r != "" {
		t.Fatalf("%q", r)
	}
	for n, want := range map[string]bool{old: false, future: false, other: true} {
		if _, there := b.m[n]; there != want {
			t.Errorf("%s there=%v", n, there)
		}
	}
}
