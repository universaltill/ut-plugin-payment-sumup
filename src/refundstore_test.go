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
	captured   map[string]int64
	refunds    map[string][]shopRefund
	now        int64
	posts      int
	lose       int  // the next N refund requests get no answer
	loseUnsent bool // ... and never reached SumUp
	pending    bool // new refunds stay REFUND_PENDING
	hideEvents bool
	noHistory  bool
	rows       bool                             // refunds are own history rows of -amount, no events (sandbox 2026-11-17)
	refunded   string                           // what refunded_amount says instead of the truth; "-" = no such field
	row        func(i int, r shopRefund) string // another REFUND row
	unreadable bool                             // the transaction answers 500
	onPost     func()
	onGet      func() // runs once, during the next read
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
			return maxAmount(left), 400, !lose
		}
		st := "REFUNDED"
		if s.pending {
			st = "REFUND_PENDING"
		}
		s.refunds[ref] = append(s.refunds[ref], shopRefund{b.Amount, s.now, st})
		return nil, 201, !lose
	}
	if f := s.onGet; f != nil {
		s.onGet = nil
		f()
	}
	u, _ := url.Parse(path)
	if strings.HasSuffix(u.Path, "/history") {
		ref := strings.TrimPrefix(u.Query().Get("transaction_code"), "CODE-")
		if s.noHistory || s.captured[ref] == 0 {
			return []byte(`{"items":[]}`), 200, true
		}
		field := `,"refunded_amount":` + firstNonEmpty(s.refunded, major(s.back(ref)))
		if s.refunded == "-" {
			field = ""
		}
		items := []string{fmt.Sprintf(`{"id":%q,"transaction_id":%q,"transaction_code":%q,"type":"PAYMENT","status":"SUCCESSFUL","amount":%s,"timestamp":%q%s}`, ref, ref, "CODE-"+ref, major(s.captured[ref]), rfc(sentUnix), field)}
		for i, r := range s.refunds[ref] {
			if s.row != nil {
				items = append(items, s.row(i, r))
			} else if s.rows {
				items = append(items, refundRowJSON(fmt.Sprintf("r-%d", i), "CODE-"+ref, "-"+major(r.minor), r.at, map[string]string{"REFUNDED": "SUCCESSFUL", "REFUND_PENDING": "PENDING"}[r.status]))
			}
		}
		return []byte(`{"items":[` + strings.Join(items, ",") + `]}`), 200, true
	}
	if s.unreadable {
		return nil, 500, true
	}
	ref := u.Query().Get("id")
	ev := []string{`{"id":1,"type":"PAYOUT","status":"PAID_OUT","amount":12.5,"timestamp":"2027-01-15T08:00:01Z"}`}
	for i, r := range s.refunds[ref] {
		if !s.hideEvents && !s.rows && s.row == nil {
			ev = append(ev, refundEvent(100+i, major(r.minor), r.at, r.status))
		}
	}
	return []byte(fmt.Sprintf(`{"id":%q,"transaction_code":%q,"status":"SUCCESSFUL","amount":%s,"events":[%s]}`, ref, "CODE-"+ref, major(s.captured[ref]), strings.Join(ev, ","))), 200, true
}

// maxAmount is SumUp's answer to a refund above what is left (sandbox
// 2026-12-26, HTTP 400). Its page documents a 422 amount_too_high instead.
func maxAmount(left int64) []byte {
	return []byte(fmt.Sprintf(`{"errors":[{"code":"max_amount","detail":"Invalid amount.","reason":"Bad request","max_refundable_amount":%d}],"type":"https://developer.sumup.com/problem/bad-request","detail":"Refund failed.","status":400,"title":"Bad Request"}`, left))
}

func rfc(at int64) string { return time.Unix(at, 0).UTC().Format(time.RFC3339) }

func refundRowJSON(id, code, amount string, at int64, status string) string {
	return fmt.Sprintf(`{"id":%q,"transaction_code":%q,"type":"REFUND","status":%q,"amount":%s,"timestamp":%q}`, id, code, status, amount, rfc(at))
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

// SumUp shows the lost refund. Its own retry settles it; then the next refund of
// the same amount is a new one.
func TestSettledOpenRefundFreesThePayment(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.lose = 1
		w.want("e1", 500, declineRefundUnknown, 1, 500)
		w.s.now += 300
		w.want("e2", 500, declineRefundNotSent, 1, 500) // it may be meant as e1
		w.want("e1", 500, "", 1, 500)
		w.s.now += 300
		w.want("e3", 500, "", 2, 1000)
	})
	bothShapes(t, func(w *till) { // another amount may be meant as a correction of the lost one
		w.s.lose = 1
		w.refund("e1", 500)
		w.s.now += 300
		w.want("e2", 600, declineRefundNotSent, 1, 500)
		w.want("e1", 500, "", 1, 500)
		w.want("e2", 600, "", 2, 1100)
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
		w.want("e2", 1250, declineRefundDenied, 2, 500)
		w.s.hideEvents = false
		w.want("e3", 1250, declineRefundNotSent, 2, 500) // it shows now: SumUp is not asked
	})
	bothShapes(t, func(w *till) { // the open one was the whole payment too, and went through
		w.s.lose, w.s.hideEvents = 1, true
		w.want("e1", 1250, declineRefundUnknown, 1, 1250)
		w.want("e2", 1250, declineRefundDenied, 2, 1250)
		w.want("e1", 1250, "", 3, 1250)
	})
	bothShapes(t, func(w *till) { // SumUp cannot be read, or a refund is pending: not sent
		w.s.lose = 1
		w.refund("e1", 500)
		w.s.unreadable = true
		w.want("e2", 1250, declineRefundNotSent, 1, 500)
	})
}

// Third review: an open part refund never ends because time has passed, whatever
// SumUp does not show. Only proof that it was made ends it here.
func TestOpenPartNeverEndsByTime(t *testing.T) {
	for name, world := range map[string]func(s *shopSumUp){
		"nothing refunded at SumUp": func(s *shopSumUp) { s.loseUnsent = true },
		"late history row, amount null": func(s *shopSumUp) {
			s.refunded = "null"
			s.row = func(i int, r shopRefund) string {
				return refundRowJSON("late", "CODE-txn-1", "-"+major(r.minor), r.at+600, "SUCCESSFUL")
			}
		},
		"no events, amount null":        func(s *shopSumUp) { s.hideEvents, s.refunded = true, "null" },
		"no events, amount missing":     func(s *shopSumUp) { s.hideEvents, s.refunded = true, "-" },
		"no events, amount 0":           func(s *shopSumUp) { s.hideEvents, s.refunded = true, "0" },
		"no events, the amount changed": func(s *shopSumUp) { s.hideEvents = true },
		"no history":                    func(s *shopSumUp) { s.hideEvents, s.noHistory = true, true },
		"transaction not readable":      func(s *shopSumUp) { s.unreadable = true },
	} {
		for _, old := range []bool{false, true} { // true: a v1.13.0 record without a time
			bothShapes(t, func(w *till) {
				w.s.lose = 1
				world(w.s)
				if old {
					w.s.call("POST", refundPath(testMerchant, "txn-1"), []byte(`{"amount":500}`))
					w.kv.put(refundsKey, []byte(`[{"id":"e1","ref":"txn-1","state":"sending"}]`))
				} else {
					w.refund("e1", 500)
				}
				had := w.s.back("txn-1")
				for _, d := range []int64{0, 1, 2, 400} {
					w.s.now = sentUnix + 300 + d*day
					for _, id := range []string{"e1", "e2"} {
						settled := w.refund(id, 500) == "" && w.s.posts == 1
						if w.s.posts != 1 || w.s.back("txn-1") != had {
							t.Errorf("%s, legs=%v old=%v: %s after %d days sent again, back %d", name, w.legs, old, id, d, w.s.back("txn-1"))
							return
						}
						if settled && id == "e1" {
							return // by proof, for its own id: a later refund is a new one
						}
					}
				}
			})
		}
	}
}

// The refund as its own history row is proof, like an event.
func TestRefundRowIsProof(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.rows, w.s.lose = true, 1
		w.refund("e1", 500)
		w.want("e1", 500, "", 1, 500)
	})
	bothShapes(t, func(w *till) { // a new id: the same amount is that refund, another one is new
		w.s.rows, w.s.lose = true, 1
		w.refund("e1", 500)
		w.s.now += 300
		w.want("e2", 500, declineRefundNotSent, 1, 500)
		w.want("e1", 500, "", 1, 500)
		w.want("e2", 500, "", 2, 1000)
	})
	bothShapes(t, func(w *till) { // shown first as a row, later as an event: still one refund
		w.s.rows, w.s.lose = true, 2
		w.refund("e1", 500)
		w.want("e1", 500, "", 1, 500)
		w.s.rows, w.s.loseUnsent = false, true
		w.want("e2", 500, declineRefundUnknown, 2, 500)
		w.want("e2", 500, declineRefundUnknown, 2, 500)
	})
}

// Rows that do not prove our refund. Nothing is sent, not even the whole payment.
func TestRefundRowsThatProveNothing(t *testing.T) {
	good := func(id, code, amount, status string, off int64) string {
		return refundRowJSON(id, code, amount, sentUnix+off, status)
	}
	for name, c := range map[string]struct {
		row   string
		whole bool // a refund of the whole payment may still be tried
	}{
		"pending":          {good("r", "CODE-txn-1", "-5.00", "PENDING", 0), false},
		"no status":        {`{"id":"r","transaction_code":"CODE-txn-1","type":"REFUND","amount":-5.00,"timestamp":"` + rfc(sentUnix) + `"}`, false},
		"no amount":        {`{"id":"r","transaction_code":"CODE-txn-1","type":"REFUND","status":"SUCCESSFUL","timestamp":"` + rfc(sentUnix) + `"}`, false},
		"amount null":      {good("r", "CODE-txn-1", "null", "SUCCESSFUL", 0), false},
		"no time":          {`{"id":"r","transaction_code":"CODE-txn-1","type":"REFUND","status":"SUCCESSFUL","amount":-5.00}`, false},
		"no id":            {`{"transaction_code":"CODE-txn-1","type":"REFUND","status":"SUCCESSFUL","amount":-5.00,"timestamp":"` + rfc(sentUnix) + `"}`, false},
		"no type":          {`{"id":"r","transaction_code":"CODE-txn-1","status":"SUCCESSFUL","amount":-5.00,"timestamp":"` + rfc(sentUnix) + `"}`, false},
		"no code":          {`{"id":"r","type":"REFUND","status":"SUCCESSFUL","amount":-5.00,"timestamp":"` + rfc(sentUnix) + `"}`, false},
		"another payment":  {good("r", "CODE-other", "-5.00", "SUCCESSFUL", 0), true},
		"another amount":   {good("r", "CODE-txn-1", "-3.00", "SUCCESSFUL", 0), true},
		"long before":      {good("r", "CODE-txn-1", "-5.00", "SUCCESSFUL", -61), true},
		"failed":           {good("r", "CODE-txn-1", "-5.00", "FAILED", 0), true},
		"a charge-back":    {strings.Replace(good("r", "CODE-txn-1", "-5.00", "SUCCESSFUL", 0), "REFUND", "CHARGE_BACK", 1), true},
		"a second payment": {strings.Replace(good("r", "CODE-txn-1", "5.00", "SUCCESSFUL", 0), "REFUND", "PAYMENT", 1), true},
	} {
		bothShapes(t, func(w *till) {
			w.s.row = func(int, shopRefund) string { return c.row }
			w.s.lose = 1
			w.refund("e1", 500)
			w.want("e1", 500, declineRefundUnknown, 1, 500)
			w.want("e2", 500, declineRefundNotSent, 1, 500)
			w.refund("e3", 1250)
			if got := w.s.posts == 2; got != c.whole || w.s.back("txn-1") != 500 {
				t.Errorf("%s legs=%v: whole sent=%v back=%d", name, w.legs, got, w.s.back("txn-1"))
			}
		})
	}
}

// The payment itself is in the same history list: it is never its own refund.
func TestPaymentRowIsNoRefund(t *testing.T) {
	bothShapes(t, func(w *till) { // refunded in full within a minute of the sale
		w.s.lose, w.s.loseUnsent = 1, true
		w.want("e1", 1250, declineRefundUnknown, 1, 0)
		w.want("e1", 1250, "", 2, 1250)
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
			w.want("e2", 500, declineRefundNotSent, 1, 500)
			w.want("e3", 1250, declineRefundNotSent, 1, 500)
			w.s.refunds["txn-1"][0].status = "FAILED"
			w.want("e4", 500, declineRefundNotSent, 1, 0) // no proof that it was made
			w.want("e5", 1250, "", 2, 1250)
		})
	}
}

// A "sending" record of v1.13.0: no time, no amount, in the old list.
func TestOldOpenRecordCanEnd(t *testing.T) {
	const old = `[{"id":"e1","ref":"txn-1","state":"sending"}]`
	bothShapes(t, func(w *till) { // SumUp shows it
		w.kv.put(refundsKey, []byte(old))
		w.s.refunds["txn-1"] = []shopRefund{{500, sentUnix - 90*day, "REFUNDED"}}
		w.want("e2", 500, declineRefundNotSent, 0, 500)
		w.want("e3", 300, declineRefundNotSent, 0, 500)
		if r := w.after("e3", 300, "", minorPtr(500)); r != "" { // the till has booked it since
			t.Errorf("booked: %q", r)
		}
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
			w.want(second, 500, map[string]string{"e1": declineRefundUnknown, "e2": declineRefundNotSent}[second], 2, 600)
			raw.armed = false
			w.want(second, 500, map[string]string{"e1": declineRefundUnknown, "e2": declineRefundNotSent}[second], 2, 600)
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
			p.EventID, p.OriginalSaleID, p.OriginalPayments[0].TransactionRef = fmt.Sprintf("e%d", i), fmt.Sprintf("s%d", i), fmt.Sprintf("txn-%d", i)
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
		if r := w.refund("e1", 500); r != declineRefundUnknown || inner != declineRefundNotSent || w.s.posts != 1 {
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
		w.want("e2", 1250, declineRefundNotSent, 1, 500)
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

// ---- mutations that survived the third review ----

func TestOpenBeside(t *testing.T) {
	kv, links := legEnv()
	st := refundsOf(kv, links)
	st.save(refundRecord{ID: "open", Ref: "t", State: refundSending})
	st.save(refundRecord{ID: "done", Ref: "u", State: refundDone})
	st.save(refundRecord{ID: "leg", Ref: "x", State: "legs", Legs: []legRecord{{Ref: "x", State: refundDone}, {Ref: "v", State: refundSending}}})
	for _, c := range []struct {
		id, ref string
		beside  map[string]bool
		want    bool
	}{
		{"new", "t", nil, true}, {"open", "t", nil, false}, {"new", "t", map[string]bool{"open": true}, false},
		{"new", "t", map[string]bool{"other": true}, true}, {"new", "u", nil, false}, {"new", "v", nil, true}, {"new", "x", nil, false},
	} {
		if got := st.openBeside(c.id, c.ref, c.beside); got != c.want {
			t.Errorf("%s on %s beside %v: %v", c.id, c.ref, c.beside, got)
		}
	}
	b := newFakeBlobs()
	b.deny = true
	if !refundsOf(kv, linkStore{blobs: b}).openBeside("new", "t", nil) {
		t.Error("records that cannot be read count as open")
	}
}

// v1.14.0 stopped between two saves: SumUp's refund is recorded under e2 and e1
// still says "found". The till was told of it, so it does not block e3.
func TestEventThatWasToldDoesNotBlock(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.refunds["txn-1"] = []shopRefund{{500, sentUnix, "REFUNDED"}}
		st := refundsOf(w.kv, w.links)
		st.save(refundRecord{ID: "e1", Ref: "txn-1", State: refundFound, Amount: 500, At: sentUnix, Ev: 100})
		st.save(refundRecord{ID: "e2", Ref: "txn-1", State: refundDone, Amount: 500, At: sentUnix, Ev: 100})
		w.want("e3", 500, "", 1, 1000)
	})
}

// v1.13.0 could leave two versions of its list. Every refund of both counts,
// and one that is done in either of them is done.
func TestBothOldListsAreRead(t *testing.T) {
	const a = `[{"id":"x","ref":"t","state":"sending"},{"id":"only-a","ref":"t","state":"sending"}]`
	const b = `[{"id":"x","ref":"t","state":"done"},{"id":"only-b","ref":"t","state":"sending"}]`
	for _, c := range [][2]string{{a, b}, {b, a}} {
		blobs := newFakeBlobs()
		raw := memKV{refundsKey: c[0]}
		blobs.put("kv-"+refundsKey, []byte(c[1]))
		st := refundsOf(overflowKV{raw: raw, blobs: blobs}, linkStore{blobs: blobs})
		got := map[string]string{}
		for _, r := range st.load() {
			got[r.ID] = r.State
		}
		if len(got) != 3 || got["x"] != refundDone || got["only-a"] != refundSending || got["only-b"] != refundSending {
			t.Errorf("%v", got)
		}
	}
}

// The other refund starts, and loses its reply, after this one has looked for
// open refunds and before it has stored its own record. Only the second look in
// sendOnce can see it.
func TestRefundStartedBetweenLookAndRecordIsSeen(t *testing.T) {
	bothShapes(t, func(w *till) {
		w.s.hideEvents, w.s.lose = true, 1
		other := ""
		w.s.onGet = func() { other = w.refund("e2", 500) }
		w.want("e1", 500, declineRefundNotSent, 1, 500)
		if other != declineRefundUnknown {
			t.Errorf("legs=%v: the other refund: %q", w.legs, other)
		}
		if l := refundsOf(w.kv, w.links).load(); len(l) != 1 || l[0].ID != "e2" {
			t.Errorf("legs=%v: only the refund that was sent stays on record: %+v", w.legs, l)
		}
	})
}
