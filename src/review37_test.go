package main

import (
	"fmt"
	"strings"
	"testing"
)

type putHook struct {
	*fakeBlobs
	prefix string
	before bool
	hook   func()
	drop   string // puts of this prefix are silently lost
}

func (h *putHook) put(name string, b []byte) error {
	fire := strings.HasPrefix(name, h.prefix) && h.hook != nil
	var f func()
	if fire {
		f, h.hook = h.hook, nil
	}
	if fire && h.before {
		f()
	}
	var err error
	if h.drop == "" || !strings.HasPrefix(name, h.drop) {
		err = h.fakeBlobs.put(name, b)
	}
	if fire && !h.before {
		f()
	}
	return err
}

func rev3Till(t *testing.T, legs bool, h *putHook) *till {
	return &till{t: t, s: newShop(), kv: memKV{}, links: linkStore{blobs: h}, legs: legs}
}

func claims(h *putHook) (n int) {
	names, _ := h.list()
	for _, x := range names {
		if strings.HasPrefix(x, "rc-") {
			n++
		}
	}
	return n
}

// A second call of the same id at every point around the claim.
func TestRev3_SecondCallAroundTheClaim(t *testing.T) {
	for _, legs := range []bool{false, true} {
		for _, at := range []struct {
			prefix string
			before bool
		}{{"rc-", true}, {"rc-", false}, {"rf-", true}, {"rf-", false}, {"ri-", true}} {
			h := &putHook{fakeBlobs: newFakeBlobs(), prefix: at.prefix, before: at.before}
			w := rev3Till(t, legs, h)
			inner := "-"
			h.hook = func() { inner = w.refund("e1", 500) }
			outer := w.refund("e1", 500)
			again := w.refund("e1", 500)
			t.Logf("legs=%v %s before=%v: inner=%q outer=%q again=%q back=%d posts=%d claims left=%d", legs, at.prefix, at.before, inner, outer, again, w.s.back("txn-1"), w.s.posts, claims(h))
			if w.s.back("txn-1") != 500 || again != "" || claims(h) != 0 {
				t.Errorf("legs=%v %s before=%v: back=%d again=%q claims=%d", legs, at.prefix, at.before, w.s.back("txn-1"), again, claims(h))
			}
		}
	}
}

// A claim that the store takes but does not keep.
func TestRev3_ClaimThatDoesNotReadBack(t *testing.T) {
	h := &putHook{fakeBlobs: newFakeBlobs(), prefix: "rf-", before: true, drop: "rc-"}
	w := rev3Till(t, false, h)
	h.hook = func() { w.refund("e1", 500) }
	out := w.refund("e1", 500)
	// No claim can be kept, so no call may send (fail closed, as for a record
	// that does not read back): never twice, and the till may say "not sent".
	if w.s.back("txn-1") > 500 || out != declineRefundNotSent {
		t.Errorf("the claim was not stored and nobody noticed: back=%d (%q)", w.s.back("txn-1"), out)
	}
}

// A dead call's claim, and the clock.
func TestRev3_DeadClaimAndClock(t *testing.T) {
	for _, c := range []struct {
		age  int64
		want string
	}{{0, declineRefundUnknown}, {60, declineRefundUnknown}, {119, declineRefundUnknown}, {120, declineRefundUnknown}, {121, ""}, {-3600, ""}, {-121, ""}, {-120, declineRefundUnknown}} {
		h := &putHook{fakeBlobs: newFakeBlobs()}
		w := rev3Till(t, false, h)
		h.fakeBlobs.put(fmt.Sprintf("%s%d-abcdef", claimPrefix("e1"), w.s.now-c.age), []byte("{}"))
		got := w.refund("e1", 500)
		t.Logf("claim %d s old: %q posts=%d claims left=%d", c.age, got, w.s.posts, claims(h))
		if got != c.want {
			t.Errorf("claim %d s old: %q want %q", c.age, got, c.want)
		}
		// another refund id is never held up by it
		if r := w.refund("e2", 300); r != "" && c.want != "" {
			t.Errorf("claim %d s old: another id answered %q", c.age, r)
		}
	}
}
