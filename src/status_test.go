package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// payment.sumup.status after the Proposed contract text (ut-docs PR 8775,
// section A, ut-docs#6577): read only; approved needs the asked amount;
// anything not proven is pending.

func statusOf(t *testing.T, api sumupAPI, kv kvStore, p eventPayload) map[string]any {
	t.Helper()
	mk := func(string, string) sumupAPI { return api }
	out := statusHookFromSettings(withFlag("true"), mk, kv, &fakeClock{t: time.Unix(1_800_000_000, 0)}, p)
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestStatusHook(t *testing.T) {
	const paid = `{"id":"u1","status":"SUCCESSFUL","amount":13.75,"tip_amount":1.25}`
	for _, c := range []struct {
		name, txn, checkout string
		rec                 *attemptEntry
		want                string
	}{
		{"paid with a tip on top", paid, "", &attemptEntry{ID: "a", Ref: "cl"}, "approved"},
		{"another amount", `{"id":"u1","status":"SUCCESSFUL","amount":20}`, "", &attemptEntry{ID: "a", Ref: "cl"}, "pending"},
		{"no amount", `{"id":"u1","status":"SUCCESSFUL"}`, "", &attemptEntry{ID: "a", Ref: "cl"}, "pending"},
		{"failed", `{"id":"u1","status":"FAILED"}`, "", &attemptEntry{ID: "a", Ref: "cl"}, "declined"},
		{"cancelled", `{"id":"u1","status":"CANCELLED"}`, "", &attemptEntry{ID: "a", Ref: "cl"}, "cancelled"},
		{"being paid", `{"id":"u1","status":"PENDING"}`, "", &attemptEntry{ID: "a", Ref: "cl"}, "pending"},
		{"no transaction, checkout open", "", "pending", &attemptEntry{ID: "a", Ref: "cl", Checkout: "co", Reader: "rdr_1"}, "pending"},
		{"no transaction, checkout cancelled", "", "cancelled", &attemptEntry{ID: "a", Ref: "cl", Checkout: "co", Reader: "rdr_1", Ended: 1_799_999_900}, "cancelled"},
		// Sandbox 2026-12-26: an expired checkout was paid on the reader afterwards.
		{"no transaction, checkout expired", "", "expired", &attemptEntry{ID: "a", Ref: "cl", Checkout: "co", Reader: "rdr_1", Ended: 1_799_999_000}, "pending"},
		{"no transaction, nothing to ask", "", "", &attemptEntry{ID: "a", Ref: "ut-a-1"}, "pending"},
		{"Go payment", paid, "", &attemptEntry{ID: "a", Ref: "utgo-a", Seq: 1}, "approved"},
		{"Go payment with the till's own tip inside", `{"id":"u1","status":"SUCCESSFUL","amount":12.5,"tip_amount":1.5}`, "", &attemptEntry{ID: "a", Ref: "utgo-a", Seq: 1}, "approved"},
		{"the till was told the end already", "", "", &attemptEntry{ID: "a"}, "declined"},
		{"never heard of it", paid, "", nil, "pending"},
	} {
		api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
			switch {
			case m != "GET":
				t.Errorf("%s: %s %s: status must only read", c.name, m, p)
			case strings.Contains(p, "/transactions?") && c.txn != "":
				return []byte(c.txn), 200, true
			case strings.Contains(p, "/checkout/co") && c.checkout != "":
				return []byte(`{"data":{"status":"` + c.checkout + `","payment_status":"` + c.checkout + `"}}`), 200, true
			}
			return nil, 404, true
		})
		kv := memKV{}
		if c.rec != nil {
			putAttempt(kv, *c.rec)
		}
		before := kv[attemptsKey]
		m := statusOf(t, api, kv, eventPayload{AuthorizeRequestID: "a", Amount: 1250, Kind: "authorize"})
		if m["outcome"] != c.want {
			t.Errorf("%s: %v want %s", c.name, m, c.want)
		}
		if c.want == "approved" && (m["amount"] != 1250.0 || m["transaction_ref"] != "u1" || m["tip_amount"] != map[bool]float64{true: 0, false: 125}[strings.Contains(c.name, "inside")]) {
			t.Errorf("%s: %v", c.name, m)
		}
		if kv[attemptsKey] != before {
			t.Errorf("%s: the attempt record changed", c.name)
		}
	}
}

func TestStatusHookEdges(t *testing.T) {
	kv := memKV{}
	putAttempt(kv, attemptEntry{ID: "a", Ref: "cl"})
	down := apiFunc(func(string, string, []byte) ([]byte, int, bool) { return nil, 0, false })
	if m := statusOf(t, down, kv, eventPayload{AuthorizeRequestID: "a", Amount: 1250}); m["outcome"] != "pending" {
		t.Errorf("no connection: %v", m)
	}
	if m := statusOf(t, down, kv, eventPayload{AuthorizeRequestID: "a", Amount: 1250, Kind: "capture"}); m["outcome"] != "pending" {
		t.Errorf("SumUp has no holds: %v", m)
	}
}

// The lookup is not part of the preview: a till that asks before it charges
// again keeps the sale locked while the plugin does not answer. The card lines
// for the receipt stay part of it.
func TestStatusAnswersWithThePreviewOff(t *testing.T) {
	const card = `{"id":"u1","status":"SUCCESSFUL","amount":12.5,"card":{"last_4_digits":"4242","type":"VISA"}}`
	for _, c := range []struct{ txn, want string }{
		{card, "approved"},
		{`{"id":"u1","status":"FAILED"}`, "declined"},
		{`{"id":"u1","status":"PENDING"}`, "pending"},
		{"", "pending"},
	} {
		api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
			if m != "GET" {
				t.Errorf("%s %s: status must only read", m, p)
			}
			if c.txn != "" && strings.Contains(p, "/transactions?") {
				return []byte(c.txn), 200, true
			}
			return nil, 404, true
		})
		kv := memKV{}
		putAttempt(kv, attemptEntry{ID: "a", Ref: "cl", At: 1_799_999_000})
		for _, flag := range []string{"", "false"} {
			out := statusHookFromSettings(withFlag(flag), func(string, string) sumupAPI { return api }, kv, &fakeClock{t: time.Unix(1_800_000_000, 0)}, eventPayload{AuthorizeRequestID: "a", Amount: 1250})
			var m map[string]any
			if err := json.Unmarshal(out, &m); err != nil {
				t.Fatalf("%s: %v", out, err)
			}
			if m["outcome"] != c.want || m["receipt_text"] != nil {
				t.Errorf("flag %q, transaction %q: %v, want %s and no receipt text", flag, c.txn, m, c.want)
			}
		}
	}
}

// A checkout that never became a transaction: SumUp says it is over, and still
// says so a minute later. Only then it is an end, with the preview off too. The
// record of the payment is not touched: an authorize may be writing it.
func TestStatusFindsACheckoutThatEndedWithoutATransaction(t *testing.T) {
	checkout := "failed"
	api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		if strings.Contains(p, "/readers/rdr_1/checkout/co") {
			return []byte(`{"data":{"status":"` + checkout + `","payment_status":"` + checkout + `"}}`), 200, true
		}
		return nil, 404, true
	})
	kv, clk := memKV{}, &fakeClock{t: time.Unix(1_800_000_000, 0)}
	c := &readerCharger{requestID: "a", readerID: "rdr_1"} // preview off
	putAttempt(kv, c.attempt("cl", "co", clk.t.Unix()-120))
	before := kv[attemptsKey]
	ask := func() any {
		var m map[string]any
		_ = json.Unmarshal(statusHookFromSettings(withFlag("false"), func(string, string) sumupAPI { return api }, kv, clk, eventPayload{AuthorizeRequestID: "a", Amount: 1250}), &m)
		return m["outcome"]
	}
	steps := []struct {
		after    time.Duration
		checkout string
		want     string
	}{
		{0, "failed", "pending"},
		{59 * time.Second, "failed", "pending"},
		{time.Second, "pending", "pending"}, // open again: the minute starts anew
		{10 * time.Second, "failed", "pending"},
		{59 * time.Second, "failed", "pending"},
		{time.Second, "failed", "declined"},
	}
	for i, s := range steps {
		clk.t = clk.t.Add(s.after)
		checkout = s.checkout
		if got := ask(); got != s.want {
			t.Fatalf("step %d: %v, want %s", i, got, s.want)
		}
	}
	if kv[attemptsKey] != before {
		t.Error("the attempt record changed")
	}
}

// The reader is remembered with the preview off too, so the till can say that
// the payment has not reached it.
func TestStatusProgressWithThePreviewOff(t *testing.T) {
	api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
		if strings.HasSuffix(p, "/readers/rdr_1/status") {
			return []byte(`{"data":{"status":"OFFLINE","state":"IDLE"}}`), 200, true
		}
		return nil, 404, true
	})
	kv := memKV{}
	c := &readerCharger{requestID: "a", readerID: "rdr_1"}
	putAttempt(kv, c.attempt("cl", "co", 1_799_999_990))
	out := statusHookFromSettings(withFlag("false"), func(string, string) sumupAPI { return api }, kv, &fakeClock{t: time.Unix(1_800_000_000, 0)}, eventPayload{AuthorizeRequestID: "a", Amount: 1250})
	if string(out) != `{"outcome":"pending","progress":"not_on_machine"}` {
		t.Fatalf("%s", out)
	}
}

// progress is only for the cashier's waiting panel, only while pending.
func TestStatusProgress(t *testing.T) {
	for _, c := range []struct {
		name, txn, status, reader string
		ref                       string
		cancel                    bool
		want                      any
	}{
		{"start not answered yet", "", "ONLINE", "IDLE", "ut-a-1", false, "not_on_machine"},
		{"reader still idle", "", "ONLINE", "IDLE", "cl", false, "not_on_machine"},
		{"reader offline", "", "OFFLINE", "IDLE", "cl", false, "not_on_machine"},
		{"reader went offline with the payment", "", "OFFLINE", "WAITING_FOR_CARD", "cl", false, nil}, // sandbox 2026-12-26
		{"reader updates itself", "", "ONLINE", "UPDATING_FIRMWARE", "cl", false, "not_on_machine"},
		{"customer picks a tip", "", "ONLINE", "SELECTING_TIP", "cl", false, "on_machine"},
		{"card being read", `{"id":"u1","status":"PENDING"}`, "ONLINE", "IDLE", "cl", false, "on_machine"},
		{"cancel asked", "", "ONLINE", "WAITING_FOR_CARD", "cl", true, "cancelling"},
		{"reader state unknown", "", "", "", "cl", false, nil},
		{"Go: SumUp shows no state", "", "ONLINE", "IDLE", "utgo-a", false, nil},
		{"paid", `{"id":"u1","status":"SUCCESSFUL","amount":12.5}`, "ONLINE", "IDLE", "cl", true, nil},
	} {
		api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) {
			switch {
			case strings.Contains(p, "/transactions?") && c.txn != "":
				return []byte(c.txn), 200, true
			case strings.HasSuffix(p, "/status") && c.status != "":
				return []byte(`{"data":{"status":"` + c.status + `","state":"` + c.reader + `"}}`), 200, true
			}
			return nil, 404, true
		})
		kv := memKV{}
		putAttempt(kv, attemptEntry{ID: "a", Ref: c.ref, Checkout: "co", Reader: "rdr_1"})
		if c.cancel {
			markCancel(kv, "a", 1_700_000_000)
		}
		m := statusOf(t, api, kv, eventPayload{AuthorizeRequestID: "a", Amount: 1250})
		if m["progress"] != c.want {
			t.Errorf("%s: %v want progress %v", c.name, m, c.want)
		}
	}
}

// The asked amount includes the till's own tip; only a tip added on the reader
// comes on top.
func TestStatusTip(t *testing.T) {
	for _, c := range []struct {
		name, ref, txn string
		want           string
	}{
		{"Go reports the till's tip and one more", "utgo-a", `{"id":"u1","status":"SUCCESSFUL","amount":13.5,"tip_amount":2.5}`, "approved"},
		{"Go: the tips do not add up", "utgo-a", `{"id":"u1","status":"SUCCESSFUL","amount":13.5,"tip_amount":1.0}`, "pending"},
		{"Solo knows only the reader's tip", "cl", `{"id":"u1","status":"SUCCESSFUL","amount":13.5,"tip_amount":1.0}`, "approved"},
		{"less than asked", "cl", `{"id":"u1","status":"SUCCESSFUL","amount":11.0}`, "pending"},
	} {
		api := apiFunc(func(m, p string, b []byte) ([]byte, int, bool) { return []byte(c.txn), 200, true })
		kv := memKV{}
		putAttempt(kv, attemptEntry{ID: "a", Ref: c.ref})
		m := statusOf(t, api, kv, eventPayload{AuthorizeRequestID: "a", Amount: 1250, Tip: 150})
		if m["outcome"] != c.want || c.want == "approved" && (m["amount"] != 1250.0 || m["tip_amount"] != 100.0) {
			t.Errorf("%s: %v", c.name, m)
		}
	}
}
