package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// Second independent review of PR 35 (2026-12-24): an open refund must not
// block a payment for ever, no storage fault may lose its record, and two
// refunds at once must both stay on record.

type shopRefund struct {
	minor  int64
	at     int64
	status string
}

// shopSumUp is one payment ledger made from SumUp's public pages: the refund
// call refuses more than what is left, the transaction shows REFUND events,
// the history shows refunded_amount.
type shopSumUp struct {
	captured    map[string]int64
	refunds     map[string][]shopRefund
	now         int64
	posts       int
	lose        int  // the next N refund requests get no answer
	loseUnsent  bool // ... and never reached SumUp
	pending     bool // new refunds stay REFUND_PENDING
	hideEvents  bool
	noHistory   bool
	unreadable  bool // the transaction answers 500
	onPost      func()
	beforeReply func()
}

func newShop() *shopSumUp {
	return &shopSumUp{captured: map[string]int64{"txn-1": 1250}, refunds: map[string][]shopRefund{}, now: sentUnix}
}

func (s *shopSumUp) back(ref string) (sum int64) {
	for _, r := range s.refunds[ref] {
		if r.status != "FAILED" {
			sum += r.minor
		}
	}
	return sum
}

func (s *shopSumUp) call(method, path string, body []byte) ([]byte, int, bool) {
	if method == "POST" {
		s.posts++
		if s.onPost != nil {
			f := s.onPost
			s.onPost = nil
			f()
		}
		ref, _ := refundTxnFromPath(path)
		var b struct {
			Amount int64 `json:"amount"`
		}
		_ = json.Unmarshal(body, &b)
		lose := s.lose > 0
		if lose {
			s.lose--
			if s.loseUnsent {
				return nil, 0, false
			}
		}
		left := s.captured[ref] - s.back(ref)
		if b.Amount > left {
			return []byte(fmt.Sprintf(`{"errors":[{"code":"INVALID_AMOUNT","reason":"amount_too_high","max_refundable_amount":%d}]}`, left)), 422, !lose
		}
		st := "REFUNDED"
		if s.pending {
			st = "REFUND_PENDING"
		}
		s.refunds[ref] = append(s.refunds[ref], shopRefund{b.Amount, s.now, st})
		return nil, 201, !lose
	}
	u, _ := url.Parse(path)
	if strings.HasSuffix(u.Path, "/history") {
		ref := strings.TrimPrefix(u.Query().Get("transaction_code"), "CODE-")
		if s.noHistory || s.captured[ref] == 0 {
			return []byte(`{"items":[]}`), 200, true
		}
		return []byte(fmt.Sprintf(`{"items":[{"transaction_id":%q,"type":"PAYMENT","status":"SUCCESSFUL","refunded_amount":%s}]}`, ref, major(s.back(ref)))), 200, true
	}
	if s.unreadable {
		return nil, 500, true
	}
	ref := u.Query().Get("id")
	ev := []string{`{"id":1,"type":"PAYOUT","status":"PAID_OUT","amount":12.5,"timestamp":"2027-01-15T08:00:01Z"}`}
	for i, r := range s.refunds[ref] {
		if !s.hideEvents {
			ev = append(ev, refundEvent(100+i, major(r.minor), r.at, r.status))
		}
	}
	return []byte(fmt.Sprintf(`{"id":%q,"transaction_code":%q,"status":"SUCCESSFUL","amount":%s,"events":[%s]}`, ref, "CODE-"+ref, major(s.captured[ref]), strings.Join(ev, ","))), 200, true
}

func major(n int64) string { return fmt.Sprintf("%d.%02d", n/100, n%100) }

// till is one shop till with its storage.
type till struct {
	t     *testing.T
	s     *shopSumUp
	kv    kvStore
	links linkStore
	legs  bool
}

func newTill(t *testing.T, s *shopSumUp) *till {
	kv, links := legEnv()
	return &till{t: t, s: s, kv: kv, links: links}
}

func (w *till) refund(id string, amount int64) string {
	p := retryPayload(amount, origPayment{TransactionRef: "txn-1", Amount: 1250})
	p.EventID, p.Now = id, w.s.now
	if w.legs {
		p = perLeg(p)
	}
	_, r := refundSale(w.s, testMerchant, w.kv, w.links, p)
	return r
}

func (w *till) want(id string, amount int64, code string, posts int, back int64) {
	w.t.Helper()
	got := w.refund(id, amount)
	if got != code || w.s.posts != posts || w.s.back("txn-1") != back {
		w.t.Errorf("legs=%v refund %s of %d: %q posts=%d back=%d, want %q posts=%d back=%d", w.legs, id, amount, got, w.s.posts, w.s.back("txn-1"), code, posts, back)
	}
}

func bothShapes(t *testing.T, f func(w *till)) {
	for _, legs := range []bool{false, true} {
		w := newTill(t, newShop())
		w.legs = legs
		f(w)
	}
}

const day = int64(86400)

// SumUp shows the lost refund. The till never recorded it, so the next refund
// of the same amount IS that one; the one after that is a new refund.
func TestSettledOpenRefundFreesThePayment(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.lose = 1
		w.want("e1", 500, declineRefundUnknown, 1, 500)
		w.s.now += 300
		w.want("e2", 500, "", 1, 500)
		w.want("e2", 500, "", 1, 500)                   // a repeat
		w.want("e1", 500, declineRefundUnknown, 1, 500) // its money is recorded under e2
		w.s.now += 300
		w.want("e3", 500, "", 2, 1000)
	})
	bothShapes(t, func(w *till) { // another amount is another refund
		w.s.lose = 1
		w.refund("e1", 500)
		w.s.now += 300
		w.want("e2", 600, "", 2, 1100)
		w.want("e1", 500, "", 2, 1100)
	})
}

// "amount ... cannot exceed the amount eligible for a refund"
// (developer.sumup.com/api/transactions/refund): a refund of the whole payment
// can not pay twice.
func TestWholeRefundPassesAnOpenPart(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.lose, w.s.loseUnsent = 1, true
		w.want("e1", 500, declineRefundUnknown, 1, 0)
		w.want("e2", 1250, "", 2, 1250)
		w.want("e1", 500, declineRefundUnknown, 2, 1250)
	})
	bothShapes(t, func(w *till) { // the part went through, not shown yet: refused, still in doubt
		w.s.lose, w.s.hideEvents = 1, true
		w.want("e1", 500, declineRefundUnknown, 1, 500)
		w.want("e2", 1250, declineRefundUnknown, 2, 500)
		w.s.hideEvents = false
		w.want("e3", 1250, "refund_denied", 3, 500)
	})
	bothShapes(t, func(w *till) { // the open one was the whole payment too, and went through
		w.s.lose, w.s.hideEvents = 1, true
		w.want("e1", 1250, declineRefundUnknown, 1, 1250)
		w.want("e2", 1250, "", 2, 1250)
		w.want("e1", 1250, declineRefundUnknown, 2, 1250)
	})
	bothShapes(t, func(w *till) { // SumUp cannot be read, or a refund is pending: not sent
		w.s.lose = 1
		w.refund("e1", 500)
		w.s.unreadable = true
		w.want("e2", 1250, declineRefundUnknown, 1, 500)
	})
}

func TestOpenPartEndsOnlyWithProof(t *testing.T) {
	bothShapes(t, func(w *till) { // a new id
		w.s.lose, w.s.loseUnsent = 1, true
		w.refund("e1", 500)
		w.s.now = sentUnix + day - 1
		w.want("e2", 500, declineRefundUnknown, 1, 0)
		w.s.now++
		w.want("e2", 500, "", 2, 500)
		w.want("e1", 500, declineRefundUnknown, 2, 500)
	})
	bothShapes(t, func(w *till) { // the same id is sent again
		w.s.lose, w.s.loseUnsent = 1, true
		w.refund("e1", 500)
		w.s.now = sentUnix + day
		w.want("e1", 500, "", 2, 500)
	})
	for name, hide := range map[string]func(s *shopSumUp){
		"the refunded amount changed": func(s *shopSumUp) { s.hideEvents = true },
		"no refunded amount to read":  func(s *shopSumUp) { s.hideEvents, s.noHistory = true, true },
		"transaction not readable":    func(s *shopSumUp) { s.unreadable = true },
	} {
		bothShapes(t, func(w *till) {
			w.s.lose = 1
			w.refund("e1", 500)
			hide(w.s)
			w.s.now += 30 * day
			for _, id := range []string{"e1", "e2"} {
				if r := w.refund(id, 500); r != declineRefundUnknown || w.s.back("txn-1") != 500 {
					t.Errorf("%s: %s %q back %d", name, id, r, w.s.back("txn-1"))
				}
			}
		})
	}
	bothShapes(t, func(w *till) { // no history at all, nothing refunded: no proof either
		w.s.lose, w.s.loseUnsent, w.s.noHistory = 1, true, true
		w.refund("e1", 500)
		w.s.now += 30 * day
		w.want("e2", 500, declineRefundUnknown, 1, 0)
	})
	bothShapes(t, func(w *till) { // an earlier finished refund is no change
		w.refund("e0", 300)
		w.s.lose, w.s.loseUnsent = 1, true
		w.s.now += 600
		w.refund("e1", 500)
		w.s.now += day
		w.want("e2", 500, "", 3, 800)
	})
}

func TestPendingRefundNeverEndsByTime(t *testing.T) {
	for _, st := range []string{"REFUND_PENDING", "PENDING"} {
		bothShapes(t, func(w *till) {
			w.s.lose, w.s.pending = 1, true
			w.refund("e1", 500)
			w.s.refunds["txn-1"][0].status = st
			w.s.now += 400 * day
			w.want("e1", 500, declineRefundUnknown, 1, 500)
			w.want("e2", 500, declineRefundUnknown, 1, 500)
			w.want("e3", 1250, declineRefundUnknown, 1, 500)
			w.s.refunds["txn-1"][0].status = "FAILED"
			w.want("e4", 500, "", 2, 500)
		})
	}
}

// A "sending" record of v1.13.0: no time, no amount, in the old list.
func TestOldOpenRecordCanEnd(t *testing.T) {
	const old = `[{"id":"e1","ref":"txn-1","state":"sending"}]`
	bothShapes(t, func(w *till) { // SumUp shows it
		w.kv.put(refundsKey, []byte(old))
		w.s.refunds["txn-1"] = []shopRefund{{500, sentUnix - 90*day, "REFUNDED"}}
		w.want("e2", 500, "", 0, 500)
		w.want("e3", 500, "", 1, 1000)
	})
	bothShapes(t, func(w *till) { // SumUp never had it: 24 h from when we first look
		w.kv.put(refundsKey, []byte(old))
		w.want("e2", 500, declineRefundUnknown, 0, 0)
		w.s.now += day - 1
		w.want("e2", 500, declineRefundUnknown, 0, 0)
		w.s.now++
		w.want("e2", 500, "", 1, 500)
	})
}

// ---- storage ----

// failSet refuses every write once armed; reads go on.
type failSet struct {
	kvStore
	armed bool
}

func (f *failSet) put(k string, v []byte) error {
	if f.armed {
		return fmt.Errorf("storage_set: -3")
	}
	return f.kvStore.put(k, v)
}

func TestStorageFaultNeverPaysTwice(t *testing.T) {
	for _, second := range []string{"e1", "e2"} {
		bothShapes(t, func(w *till) {
			raw := &failSet{kvStore: newCapKV()}
			w.kv = overflowKV{raw: raw, blobs: w.links.blobs}
			w.refund("e0", 100)
			raw.armed = true
			w.s.hideEvents, w.s.lose = true, 1
			w.want("e1", 500, declineRefundUnknown, 2, 600)
			w.want(second, 500, declineRefundUnknown, 2, 600)
			raw.armed = false
			w.want(second, 500, declineRefundUnknown, 2, 600)
		})
	}
}

// lyingBlobs says yes to a write and keeps the old content.
type lyingBlobs struct{ *fakeBlobs }

func (lyingBlobs) put(string, []byte) error { return nil }

func TestRefundWithoutAStoredRecordIsNotSent(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.links.blobs = lyingBlobs{newFakeBlobs()}
		w.want("e1", 500, "refund_not_sent", 0, 0)
		full := newFakeBlobs()
		full.quota = 1
		w.links.blobs = full
		w.want("e1", 500, "refund_not_sent", 0, 0)
	})
	bothShapes(t, func(w *till) { // unreadable: an earlier try may be open
		b := newFakeBlobs()
		b.deny = true
		w.links.blobs = b
		w.want("e1", 500, declineRefundUnknown, 0, 0)
	})
}

// lockedKV and lockedBlobs: the host serves several events of one plugin at once.
type lockedKV struct {
	mu *sync.Mutex
	memKV
}

func (l lockedKV) get(k string) string { l.mu.Lock(); defer l.mu.Unlock(); return l.memKV[k] }
func (l lockedKV) put(k string, v []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.memKV.put(k, v)
}

type lockedBlobs struct {
	mu *sync.Mutex
	f  *fakeBlobs
}

func (l lockedBlobs) get(n string) ([]byte, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.get(n)
}
func (l lockedBlobs) put(n string, b []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.put(n, b)
}
func (l lockedBlobs) del(n string) error      { l.mu.Lock(); defer l.mu.Unlock(); return l.f.del(n) }
func (l lockedBlobs) list() ([]string, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.f.list() }

func TestRefundsAtTheSameTimeAllStayOnRecord(t *testing.T) {
	mu := &sync.Mutex{}
	kv, links := lockedKV{mu, memKV{}}, linkStore{blobs: lockedBlobs{mu, newFakeBlobs()}}
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := proofPayload(500)
			p.EventID, p.OriginalPayments[0].TransactionRef = fmt.Sprintf("e%d", i), fmt.Sprintf("txn-%d", i)
			refundSale(&proofSumUp{postReply: lost, events: "[]"}, testMerchant, kv, links, p)
		}()
	}
	wg.Wait()
	if n := len(refundsOf(kv, links).load()); n != 40 {
		t.Fatalf("%d of 40 records", n)
	}
}

// The second refund of the same payment starts while the first is at SumUp.
func TestTwoRefundsOfOnePaymentAtTheSameTime(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.lose = 1
		inner := ""
		w.s.onPost = func() { inner = w.refund("e2", 500) }
		if r := w.refund("e1", 500); r != declineRefundUnknown || inner != declineRefundUnknown || w.s.posts != 1 {
			t.Errorf("legs=%v: %q %q posts=%d", w.legs, r, inner, w.s.posts)
		}
	})
}

// A value that went to the fallback file is the newest one, also after storage
// works again, and a leftover of an older plugin never hides a newer value.
func TestOverflowKVReadsTheNewestValue(t *testing.T) {
	raw, blobs := &failSet{kvStore: newCapKV()}, newFakeBlobs()
	kv := overflowKV{raw: raw, blobs: blobs}
	kv.put("attempts", []byte("one"))
	raw.armed = true
	if err := kv.put("attempts", []byte("two")); err != nil || kv.get("attempts") != "two" {
		t.Fatalf("%v %q", err, kv.get("attempts"))
	}
	raw.armed = false
	kv.put("attempts", []byte("three"))
	if kv.get("attempts") != "three" {
		t.Fatalf("%q", kv.get("attempts"))
	}
	blobs.put("kv-attempts", []byte("left over by v1.13.0"))
	if kv.get("attempts") != "three" {
		t.Fatalf("%q", kv.get("attempts"))
	}
}

// ---- a started refund never unlocks ----

func TestRefusalOnARetryOfAStartedRefundIsUnknown(t *testing.T) {
	fake := newLegFake(map[string]int64{"txn-A": 3000, "txn-B": 100}) // B refuses 500
	kv, links := legEnv()
	p := lp(3500, "e1", leg("txn-A", 3000, 0, ra(3000)), leg("txn-B", 2000, 0, ra(500)))
	if _, r := refundSale(fake, testMerchant, kv, links, p); r != declineRefundPartial {
		t.Fatalf("%q", r)
	}
	if _, r := refundSale(nil, testMerchant, kv, links, p); r != declineRefundUnknown {
		t.Errorf("no key: %q", r)
	}
	if _, r := refundSale(fake, "", kv, links, p); r != declineRefundUnknown {
		t.Errorf("no merchant code: %q", r)
	}
	bad := p
	bad.Amount = 1
	if _, r := refundSale(fake, testMerchant, kv, links, bad); r != declineRefundUnknown {
		t.Errorf("another request under the same id: %q", r)
	}
}

func TestCurrencyRefusalLooksAtTheOpenRequestFirst(t *testing.T) {
	kv, links := legEnv()
	refundsOf(kv, links).save(refundRecord{ID: "r", Ref: "txn-1", State: "sending", Amount: 500, At: 1})
	putAttempt(kv, attemptEntry{ID: "s", Ref: "cl"})
	for _, c := range []struct{ typ, id, want string }{
		{"payment.sumup.refund", "r", declineRefundUnknown}, {"payment.sumup.refund", "new", "currency_mismatch"},
		{"payment.sumup.authorize", "s", "outcome_unknown"}, {"payment.sumup.authorize", "new", "currency_mismatch"},
	} {
		if got := earlyCode(kv, links, event{ID: c.id, Type: c.typ}, "currency_mismatch"); got != c.want {
			t.Errorf("%s %s: %q want %q", c.typ, c.id, got, c.want)
		}
	}
}

// ---- preview: the end of a checkout ----

// The last look of checkoutEnd decides, not the one before it.
func TestCheckoutEndAsksOnceMore(t *testing.T) {
	for _, c := range []struct {
		name, txn string
		code      int
		ok        bool
		want      string // status; "" = not known
	}{
		{"no transaction", "", 404, true, "CANCELLED"},
		{"paid meanwhile", `{"id":"u1","status":"SUCCESSFUL"}`, 200, true, "SUCCESSFUL"},
		{"failed meanwhile", `{"id":"u1","status":"FAILED"}`, 200, true, "FAILED"},
		{"card being read", `{"id":"u1","status":"PENDING"}`, 200, true, ""},
		{"no answer", "", 0, false, ""},
		{"server error", "", 500, true, ""},
	} {
		looks := 0
		clk := &fakeClock{t: time.Unix(sentUnix, 0)}
		ch := &readerCharger{clk: clk, start: clk.t, kv: memKV{}, caps: true, wait: 285 * time.Second, merchantCode: "M1", readerID: "rdr_1",
			api: apiFunc(func(_, p string, _ []byte) ([]byte, int, bool) {
				if strings.Contains(p, "/checkout/") {
					return []byte(`{"data":{"status":"cancelled","payment_status":"cancelled"}}`), 200, true
				}
				looks++
				return []byte(c.txn), c.code, c.ok
			})}
		got := ""
		if e := ch.checkoutEnd(&attemptEntry{ID: "a", Ref: "cl", Checkout: "co", Ended: sentUnix - 60}); e != nil {
			got = e.Status
		}
		if got != c.want || looks != 1 {
			t.Errorf("%s: %q want %q, %d looks", c.name, got, c.want, looks)
		}
	}
}

// SumUp gives no payment_status: the payment may show after any time, here
// 100 s. It is unknown until it shows.
func TestEndWithoutPaymentStatusIsUnknown(t *testing.T) {
	clk, f, kv := newWorld()
	f.payStatus, f.checkoutSays, f.visibleAfter = "null", "cancelled", 100*time.Second
	f.tapAt, f.procDur = 194*time.Second, time.Second
	if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); out.reason != "outcome_unknown" {
		t.Fatalf("%+v", out)
	}
	if out := runWait(t, newCapsCharger(f, kv, "a", 285*time.Second), clk); !out.approved || len(f.checkouts) != 1 {
		t.Fatalf("next Pay: %+v checkouts=%d", out, len(f.checkouts))
	}
}

// refundOne is one refund request on its own.
func refundOne(api sumupAPI, merchantCode, txnID string, amount int64) (done, tooLarge bool, reason string) {
	r := sendRefund(api, merchantCode, txnID, amount)
	return r.done, r.tooLarge, r.reason
}

// The payment took more than the till knows (a tip on the reader): a refund of
// all the till knows is not the whole payment, so SumUp's limit does not
// protect it.
func TestWholeForTheTillIsNotWholeForSumUp(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.captured["txn-1"] = 3000 // the till knows 1250
		w.s.lose, w.s.hideEvents = 1, true
		w.want("e1", 500, declineRefundUnknown, 1, 500)
		w.want("e2", 1250, declineRefundUnknown, 1, 500)
	})
	bothShapes(t, func(w *till) { // the same id again: 1250 twice fits into 3000
		w.s.captured["txn-1"] = 3000
		w.s.lose, w.s.hideEvents = 1, true
		w.want("e1", 1250, declineRefundUnknown, 1, 1250)
		w.want("e1", 1250, declineRefundUnknown, 1, 1250)
		w.s.hideEvents = false
		w.want("e1", 1250, "", 1, 1250)
	})
}

// A finished refund of v1.13.0 has no amount on record: it explains one event.
func TestFinishedOldRecordExplainsOneRefund(t *testing.T) {
	for _, extra := range []int64{0, 200} {
		bothShapes(t, func(w *till) {
			w.kv.put(refundsKey, []byte(`[{"id":"e0","ref":"txn-1","state":"done"}]`))
			w.s.refunds["txn-1"] = []shopRefund{{300, sentUnix - 9*day, "REFUNDED"}}
			w.s.lose, w.s.loseUnsent = 1, true
			w.refund("e1", 500)
			if extra > 0 { // made in SumUp's own app: not explained
				w.s.refunds["txn-1"] = append(w.s.refunds["txn-1"], shopRefund{extra, sentUnix, "REFUNDED"})
			}
			w.s.now += day
			if extra > 0 {
				w.want("e2", 500, declineRefundUnknown, 1, 500)
			} else {
				w.want("e2", 500, "", 2, 800)
			}
		})
	}
}
