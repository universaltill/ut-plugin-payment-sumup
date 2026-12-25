package main

import (
	"strings"
	"testing"
	"time"
)

// Second look of the independent reviewer (b52485c).

// The cap: a fourth try without proof never starts and none is forgotten.
func TestRev2_CapSoloOff(t *testing.T) {
	clk, f, kv := firstUnknown(t)
	for i := 0; i < 7; i++ {
		retap(f, clk, 120*time.Second, 0)
		out := runReader(t, newReaderCharger(f, kv, "a"), clk)
		if out.reason != "outcome_unknown" || out.notCharged {
			t.Fatalf("run %d: %+v", i, out)
		}
	}
	rec, _ := findAttempt(kv, "a")
	refs := append([]string{}, rec.Unproven...)
	if rec.Ref != "" {
		refs = append(refs, rec.Ref)
	}
	if len(f.checkouts) != len(refs) || len(rec.Unproven) > maxUnproven {
		t.Fatalf("started %d checkouts, on record %v (ref %q)", len(f.checkouts), rec.Unproven, rec.Ref)
	}
	t.Logf("checkouts=%d unproven=%v ref=%q", len(f.checkouts), rec.Unproven, rec.Ref)
	// every started checkout is still found when it turns up paid
	for i := range f.checkouts {
		clk2, f2, kv2 := firstUnknown(t)
		for j := 0; j < 7; j++ {
			retap(f2, clk2, 120*time.Second, 0)
			runReader(t, newReaderCharger(f2, kv2, "a"), clk2)
		}
		f2.checkouts[i].status, f2.checkouts[i].tapped = "SUCCESSFUL", clk2.t
		retap(f2, clk2, 120*time.Second, 0)
		n := len(f2.checkouts)
		if out := runReader(t, newReaderCharger(f2, kv2, "a"), clk2); !out.approved || out.authCode != "txn-"+f2.checkouts[i].clientTxn || len(f2.checkouts) != n {
			t.Errorf("checkout %d paid later: %+v (checkouts %d -> %d)", i, out, n, len(f2.checkouts))
		}
	}
}

func TestRev2_CapWithThePreview(t *testing.T) {
	clk, f, kv := newWorld()
	f.getCheckoutBad = true
	for i := 0; i < 16; i++ {
		out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk)
		if out.approved || out.reason != "outcome_unknown" || out.notCharged {
			t.Fatalf("run %d: %+v", i, out)
		}
		clk.sleep(100 * time.Second)
		f.start = clk.t
	}
	rec, _ := findAttempt(kv, "a")
	n := len(rec.Unproven)
	if rec.Ref != "" {
		n++
	}
	t.Logf("checkouts=%d unproven=%v ref=%q", len(f.checkouts), rec.Unproven, rec.Ref)
	if len(f.checkouts) != n || len(rec.Unproven) > maxUnproven {
		t.Fatalf("started %d, on record %d", len(f.checkouts), n)
	}
}

func TestRev2_CapGo(t *testing.T) {
	kv := memKV{}
	clk := &fakeClock{t: time.Unix(sentUnix, 0)}
	putAttempt(kv, attemptEntry{ID: "a", Ref: goPrefix + "a", Seq: 1, At: sentUnix - 600})
	posts := 0
	api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		switch {
		case m == "POST":
			posts++
			if !strings.Contains(string(b), `"`+goPrefix+`a"`) {
				t.Errorf("another id was sent: %s", b)
			}
			return []byte(`{}`), 503, true
		case strings.HasSuffix(p, "/status"):
			return []byte(`{"data":{"status":"ONLINE","state":"IDLE"}}`), 200, true
		}
		return nil, 404, true
	})
	for i := 0; i < 8; i++ {
		clk.sleep(200 * time.Second)
		g := &goCharge{api: api, clk: clk, kv: kv, affiliateKey: "k", merchantCode: "M", readerID: "r", requestID: "a", currency: "GBP", amount: 100, start: clk.t}
		if out := g.run(); out.approved || out.reason != "outcome_unknown" || out.notCharged {
			t.Fatalf("run %d: %+v", i, out)
		}
	}
	rec, _ := findAttempt(kv, "a")
	t.Logf("posts=%d record=%+v", posts, rec)
	if rec.Ref != goPrefix+"a" {
		t.Errorf("the open try is gone: %+v", rec)
	}
}

// M2 with two tills: the other till's refund of the same amount is at SumUp
// and not on this till. "Not refunded" for a refund that DID arrive must block.
func TestRev2_TwoTillsNotRefunded(t *testing.T) {
	for _, legs := range []bool{false, true} {
		s := newShop()
		a, b := newTill(t, s), newTill(t, s)
		a.legs, b.legs = legs, legs
		if r := a.refund("a1", 300); r != "" {
			t.Fatal(r)
		}
		s.now += 3600
		s.lose = 1
		if r := b.refund("b1", 300); r != declineRefundUnknown || s.back("txn-1") != 600 {
			t.Fatalf("setup %q %d", r, s.back("txn-1"))
		}
		s.now += 3600
		if r := b.closed("b2", 300, `[{"refund_id":"b1","decision":"not_refunded"}]`); r != declineRefundNotSent || s.back("txn-1") != 600 {
			t.Errorf("legs=%v arrived: %q back=%d", legs, r, s.back("txn-1"))
		}
		// b1 never arrived, but the other till's 300 is there: blocked too (safe side).
		s = newShop()
		a, b = newTill(t, s), newTill(t, s)
		a.legs, b.legs = legs, legs
		a.refund("a1", 300)
		s.now += 3600
		s.lose, s.loseUnsent = 1, true
		b.refund("b1", 300)
		s.now += 3600
		r := b.closed("b2", 300, `[{"refund_id":"b1","decision":"not_refunded"}]`)
		t.Logf("legs=%v other till's refund only: %q back=%d", legs, r, s.back("txn-1"))
		if s.back("txn-1") > 600 {
			t.Errorf("legs=%v: paid %d", legs, s.back("txn-1"))
		}
	}
}

// A booked "refunded" by the manager's word that SumUp does not show hides one
// real refund from the count.
func TestRev2_CountHiddenByAManagerBookedRefund(t *testing.T) {
	s := newShop()
	w := newTill(t, s)
	s.lose, s.loseUnsent = 1, true
	w.refund("e0", 300) // never arrived
	s.now += 3600
	// manager: e0 refunded (wrong); e1 goes out and its answer is lost, it arrived
	s.lose, s.loseUnsent = 1, false
	r := w.closed("e1", 300, `[{"refund_id":"e0","decision":"refunded"}]`)
	if r != declineRefundUnknown || s.back("txn-1") != 300 {
		t.Fatalf("setup %q %d", r, s.back("txn-1"))
	}
	s.now += 3600
	r = w.closed("e2", 300, `[{"refund_id":"e0","decision":"refunded"},{"refund_id":"e1","decision":"not_refunded"}]`)
	t.Logf("two wrong decisions: %q back=%d state e1=%q", r, s.back("txn-1"), w.state("e1"))
}

// hookBlobs runs hook once, just before the first write of a refund record.
type hookBlobs struct {
	*fakeBlobs
	hook func()
}

func (h *hookBlobs) put(name string, b []byte) error {
	if strings.HasPrefix(name, "rf-") && h.hook != nil {
		f := h.hook
		h.hook = nil
		f()
	}
	return h.fakeBlobs.put(name, b)
}

// L3: the same id runs again between the re-read and the own record.
func TestRev2_SameIDWindowAfterTheReRead(t *testing.T) {
	for _, legs := range []bool{false, true} {
		s := newShop()
		hb := &hookBlobs{fakeBlobs: newFakeBlobs()}
		w := &till{t: t, s: s, kv: memKV{}, links: linkStore{blobs: hb}, legs: legs}
		inner := ""
		hb.hook = func() { inner = w.refund("e1", 500) }
		outer := w.refund("e1", 500)
		t.Logf("legs=%v inner=%q outer=%q back=%d", legs, inner, outer, s.back("txn-1"))
		if s.back("txn-1") != 500 {
			t.Errorf("legs=%v: SumUp gave back %d", legs, s.back("txn-1"))
		}
	}
}
