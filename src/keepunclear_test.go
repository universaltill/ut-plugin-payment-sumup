package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// ut-docs#8857: an unclear payment waits for a manager ("Ask the provider"),
// so its record must outlive the payments that come after it.

func unclear(id string) attemptEntry {
	return attemptEntry{ID: id, Ref: "cl-" + id, Checkout: "co-" + id, Reader: "rdr_1", At: 1_800_000_000}
}

// Through the real payment flow: one payment nobody hears about, then many paid
// ones. The status question still gets SumUp's answer for the first.
func TestStatusStillKnowsAnUnclearPaymentAfterManyPaidOnes(t *testing.T) {
	kv := memKV{}
	if err := putAttempt(kv, unclear("first")); err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{t: time.Unix(1_800_000_100, 0)}
	for i := range 3 * maxAttempts {
		f := &fakeSumUp{clk: clk, start: clk.t, tapAt: 2 * time.Second}
		c := &readerCharger{api: f, clk: clk, kv: kv, affiliateKey: "test-key-not-real", merchantCode: "M1", currency: "GBP",
			readerID: "rdr_1", requestID: fmt.Sprintf("later-%d", i), amount: 500, start: clk.t}
		if out := c.run(); !out.approved {
			t.Fatalf("setup: payment %d: %+v", i, out)
		}
	}
	api := apiFunc(func(m, p string, _ []byte) ([]byte, int, bool) {
		if strings.Contains(p, "client_transaction_id=cl-first") {
			return []byte(`{"id":"u1","status":"FAILED","amount":4}`), 200, true
		}
		return nil, 404, true
	})
	if m := statusOf(t, api, kv, eventPayload{AuthorizeRequestID: "first", Amount: 400, Kind: "authorize"}); m["outcome"] != "declined" {
		t.Fatalf("outcome = %v, want declined: the record of the unclear payment is gone", m)
	}
	if n := len(loadAttempts(kv)); n > maxAttempts {
		t.Fatalf("%d records, limit %d", n, maxAttempts)
	}
}

// Who goes first when the list is full: the oldest payment whose end is known,
// closed or paid, then the oldest unclear one. The payment that is being
// written always stays.
func TestFullAttemptListDropsTheOldestSettledPaymentFirst(t *testing.T) {
	kv := memKV{}
	put := func(e attemptEntry) {
		t.Helper()
		if err := putAttempt(kv, e); err != nil {
			t.Fatal(err)
		}
	}
	has := func(id string) bool { _, found := findAttempt(kv, id); return found }

	put(attemptEntry{ID: "unproven", Unproven: []string{"ut-unproven-1"}}) // no proof how it ended: unclear
	put(unclear("paid1"))
	markPaid(kv, "paid1")
	put(attemptEntry{ID: "closed"})
	put(unclear("paid2"))
	markPaid(kv, "paid2")
	for i := range maxAttempts - 4 {
		put(unclear(fmt.Sprintf("u%d", i)))
	}
	for i, gone := range []string{"paid1", "closed", "paid2", "unproven", "u0"} {
		if !has(gone) {
			t.Fatalf("%s went too early", gone)
		}
		put(unclear(fmt.Sprintf("new%d", i)))
		if has(gone) || !has(fmt.Sprintf("new%d", i)) || len(loadAttempts(kv)) != maxAttempts {
			t.Fatalf("after new%d: %s still there %v, records %d", i, gone, has(gone), len(loadAttempts(kv)))
		}
	}
	// A closed payment is written into a list of unclear ones: it stays itself.
	put(attemptEntry{ID: "newest"})
	if !has("newest") {
		t.Fatal("the payment being written was dropped")
	}
}

// The till may miss the answer to a refused payment too: its record must not go
// before the older paid ones.
func TestARefusedPaymentOutlivesOlderPaidOnes(t *testing.T) {
	kv := memKV{}
	paid := func(from, n int) {
		for i := range n {
			id := fmt.Sprintf("p%d", from+i)
			_ = putAttempt(kv, unclear(id))
			markPaid(kv, id)
		}
	}
	paid(0, maxAttempts)
	_ = putAttempt(kv, attemptEntry{ID: "refused"})
	paid(maxAttempts, 20)
	none := apiFunc(func(_, _ string, _ []byte) ([]byte, int, bool) { return nil, 404, true })
	if m := statusOf(t, none, kv, eventPayload{AuthorizeRequestID: "refused", Amount: 400, Kind: "authorize"}); m["outcome"] != "declined" {
		t.Fatalf("outcome = %v, want declined", m)
	}
}

// Another payment may write its record at the same moment, so the mark never
// touches the shared list. It belongs to one try: a new try is not paid because
// an earlier one was.
func TestPaidMarkLeavesTheListAloneAndIsForOneTry(t *testing.T) {
	kv := memKV{}
	_ = putAttempt(kv, unclear("a"))
	before := kv[attemptsKey]
	markPaid(kv, "a")
	if kv[attemptsKey] != before {
		t.Fatal("the mark rewrote the list of payments")
	}
	e, _ := findAttempt(kv, "a")
	if !settled(loadPaid(kv), e) {
		t.Fatal("not marked")
	}
	e.Ref = "cl-a-second-try"
	if settled(loadPaid(kv), e) {
		t.Fatal("a new try counts as paid")
	}
	for i := range 3 * maxAttempts {
		id := fmt.Sprintf("p%d", i)
		_ = putAttempt(kv, unclear(id))
		markPaid(kv, id)
		markPaid(kv, id)
	}
	if n := len(loadPaid(kv)); n != maxAttempts || len(kv[paidKey]) > 2<<10 {
		t.Fatalf("%d marks, %d bytes", n, len(kv[paidKey]))
	}
}

// The till refuses a value over 64 KiB, and no payment starts when its record
// cannot be saved: the list must stay below that, whatever the ids are.
func TestAttemptListStaysBelowTheTillsValueLimit(t *testing.T) {
	kv := memKV{}
	long := strings.Repeat("x", 600)
	for i := range maxAttempts {
		e := unclear(fmt.Sprintf("%d-%s", i, long))
		e.Unproven = []string{long + "1", long + "2", long + "3"}
		if err := putAttempt(kv, e); err != nil {
			t.Fatal(err)
		}
		if n := len(kv[attemptsKey]); n > 60<<10 {
			t.Fatalf("after %d records: %d bytes", i+1, n)
		}
		if _, found := findAttempt(kv, e.ID); !found {
			t.Fatalf("record %d was not kept", i)
		}
	}
}

// Without a record a Go payment is found by our own reference, which is made of
// the till's request id. Only "paid" counts: a failed or missing try says
// nothing about a later one, and a Solo reference holds the start time, which
// the till does not send.
// Go is part of the preview: with it off nothing is asked, see below.
func TestStatusFindsAGoPaymentWithoutARecord(t *testing.T) {
	const paid = `{"id":"u1","status":"SUCCESSFUL","amount":12.5}`
	for _, c := range []struct {
		name string
		txns map[string]string
		want string
	}{
		{"first try paid", map[string]string{"utgo-a": paid}, "approved"},
		{"second try paid", map[string]string{"utgo-a": `{"id":"u0","status":"FAILED","amount":12.5}`, "utgo-a-2": paid}, "approved"},
		{"failed", map[string]string{"utgo-a": `{"id":"u0","status":"FAILED","amount":12.5}`}, "pending"},
		{"another amount", map[string]string{"utgo-a": `{"id":"u1","status":"SUCCESSFUL","amount":20}`}, "pending"},
		{"nothing there", nil, "pending"},
	} {
		calls := 0
		api := apiFunc(func(m, p string, _ []byte) ([]byte, int, bool) {
			calls++
			if m != "GET" {
				t.Errorf("%s: %s %s: status must only read", c.name, m, p)
			}
			_, ref, _ := strings.Cut(p, "client_transaction_id=")
			if b, ok := c.txns[ref]; ok {
				return []byte(b), 200, true
			}
			return nil, 404, true
		})
		m := statusOf(t, api, memKV{}, eventPayload{AuthorizeRequestID: "a", Amount: 1250, Kind: "authorize"})
		if m["outcome"] != c.want || calls > maxGoSearch {
			t.Errorf("%s: %v after %d calls, want %s", c.name, m, calls, c.want)
		}
	}
}

// An earlier try that turns up paid settles the sale before anything is
// started: that payment is paid too.
func TestALateFindIsMarkedPaid(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	api := apiFunc(func(m, p string, _ []byte) ([]byte, int, bool) {
		if m == "GET" && strings.Contains(p, "/transactions?") {
			return []byte(`{"id":"u1","status":"SUCCESSFUL","amount":12.5}`), 200, true
		}
		return nil, 404, true
	})
	for name, pay := range map[string]func(kv kvStore) readerOutcome{
		"Solo": func(kv kvStore) readerOutcome {
			return (&readerCharger{api: api, clk: clk, kv: kv, affiliateKey: "test-key-not-real", merchantCode: "M1", currency: "GBP",
				readerID: "rdr_1", requestID: "a", amount: 1250, start: clk.t}).run()
		},
		"Go": func(kv kvStore) readerOutcome {
			return (&goCharge{api: api, clk: clk, kv: kv, affiliateKey: "test-key-not-real", merchantCode: "M1", currency: "GBP",
				readerID: "rdr_1", requestID: "a", amount: 1250, start: clk.t}).run()
		},
	} {
		kv := memKV{}
		_ = putAttempt(kv, attemptEntry{ID: "a", Unproven: []string{"ut-a-1"}})
		if out := pay(kv); !out.approved {
			t.Fatalf("%s: setup: %+v", name, out)
		}
		if e, _ := findAttempt(kv, "a"); !settled(loadPaid(kv), e) {
			t.Errorf("%s: not marked paid: %+v", name, e)
		}
	}
}

func TestStatusDoesNotSearchGoWithThePreviewOff(t *testing.T) {
	calls := 0
	api := apiFunc(func(_, _ string, _ []byte) ([]byte, int, bool) {
		calls++
		return []byte(`{"id":"u1","status":"SUCCESSFUL","amount":12.5}`), 200, true
	})
	out := statusHookFromSettings(withFlag("false"), func(string, string) sumupAPI { return api }, memKV{},
		&fakeClock{t: time.Unix(1_800_000_000, 0)}, eventPayload{AuthorizeRequestID: "a", Amount: 1250, Kind: "authorize"})
	if string(out) != `{"outcome":"pending"}` || calls != 0 {
		t.Fatalf("%s after %d calls, want pending and none", out, calls)
	}
}
