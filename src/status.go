package main

// payment.sumup.status (ut-docs#6577, #6440): what happened to an authorize
// whose outcome the till does not know. Built against the PROPOSED contract
// text (ut-docs PR 8775, reference/payment-provider-contract.md, section A);
// an older till ignores the hook. Read only: it never stops, starts or refunds
// anything and never changes the attempt record, which a running authorize may
// be writing. NOT part of the capabilities preview (v1.14.5): a till that asks
// keeps the sale locked while it gets no answer. Whatever SumUp does not prove is "pending". While the authorize runs
// the till also asks every 3 s (4 s limit) and shows "progress" to the cashier.

import (
	"encoding/json"
	"strconv"
	"strings"
)

func statusHookFromSettings(get func(string) string, mk apiMaker, kv kvStore, clk clock, p eventPayload) []byte {
	m := map[string]any{"outcome": "pending"}
	key, merchant := strings.TrimSpace(get("sumup_api_key")), strings.TrimSpace(get("sumup_merchant_code"))
	rec, found := findAttempt(kv, strings.TrimSpace(p.AuthorizeRequestID))
	// SumUp has no holds, so capture and release are never ours. Without a
	// record only a Go payment can be looked for: that is not "not_found".
	if found && (p.Kind == "" || p.Kind == "authorize") {
		if rec.Ref == "" && len(rec.Unproven) == 0 {
			m["outcome"] = "declined" // refused, or ended without a payment
		} else if rec.Ref != "" && key != "" && merchant != "" {
			c := &readerCharger{api: mk(key, merchant), clk: clk, kv: kv, merchantCode: merchant,
				readerID: rec.Reader, start: clk.now(), caps: true, readOnly: true}
			m = c.statusOf(rec, p)
			if !capsEnabled(get) {
				delete(m, "receipt_text") // the card lines are part of the preview
			}
		}
		if len(rec.Unproven) > 0 && m["outcome"] != "approved" {
			m = map[string]any{"outcome": "pending"} // an earlier try has no proof (sale.go)
		}
	} else if id := strings.TrimSpace(p.AuthorizeRequestID); !found && id != "" && (p.Kind == "" || p.Kind == "authorize") && key != "" && merchant != "" {
		c := &readerCharger{api: mk(key, merchant), clk: clk, kv: kv, merchantCode: merchant, start: clk.now(), caps: true, readOnly: true}
		if a := c.searchGo(id, p); a != nil {
			m = a
			if !capsEnabled(get) {
				delete(m, "receipt_text")
			}
		}
	}
	b, _ := json.Marshal(m)
	return b
}

// maxGoSearch: tries of one payment that searchGo looks for.
const maxGoSearch = 3

// searchGo looks for a paid Go payment that has no record any more
// (ut-docs#8857), by our own reference: it is made of the till's request id
// (goClientID). nil = none. A failed or missing try is no answer, a later one
// may be paid. A Solo reference cannot be made again: it holds the second the
// payment started, which the till does not send.
func (c *readerCharger) searchGo(id string, p eventPayload) map[string]any {
	for seq := 1; seq <= maxGoSearch; seq++ {
		if m := c.statusOf(attemptEntry{ID: id, Ref: goClientID(id, seq, 0), Seq: seq}, p); m["outcome"] == "approved" {
			return m
		}
	}
	return nil
}

func (c *readerCharger) statusOf(rec attemptEntry, p eventPayload) map[string]any {
	pending := map[string]any{"outcome": "pending"}
	asked := p.Amount
	t, ok := c.lookup(rec.Ref)
	if ok && t == nil && rec.Reader != "" {
		t = c.checkoutEnd(&rec)
	}
	switch {
	case !ok || t == nil:
		if w := c.progress(rec); w != "" {
			pending["progress"] = w
		}
		return pending
	case t.Status == "CANCELLED":
		return map[string]any{"outcome": "cancelled"}
	case t.Status == "FAILED":
		return map[string]any{"outcome": "declined"}
	case t.Status != "SUCCESSFUL":
		pending["progress"] = "on_machine" // the card is being read
		if cancelAsked(c.kv, rec.ID) {
			pending["progress"] = "cancelling"
		}
		return pending
	}
	// The amount the till asked for must match. SumUp's amount includes every
	// tip; the till's own tip is part of what it asked for, and only a Go
	// payment was told about it. The rest was added on the reader.
	total, okAmount := knownMinor(t.Amount)
	told := int64(0)
	if strings.HasPrefix(rec.Ref, goPrefix) {
		told = p.Tip
	}
	tip := total - asked
	if !okAmount || t.ID == "" || asked <= 0 || tip < 0 || tip > 0 && tip != parseTipAmountMinor(t.TipAmount)-told {
		return pending
	}
	m := map[string]any{"outcome": "approved", "amount": asked, "transaction_ref": t.ID, "tip_amount": tip}
	if r := receiptText(t); r != "" {
		m["receipt_text"] = r
	}
	return m
}

// progress says where an open Solo payment is, for the waiting panel; "" when
// SumUp does not tell (a Go reader has no state).
func (c *readerCharger) progress(rec attemptEntry) string {
	switch {
	case cancelAsked(c.kv, rec.ID):
		return "cancelling"
	case strings.HasPrefix(rec.Ref, foreignPrefix):
		return "not_on_machine" // SumUp has not confirmed the start
	case strings.HasPrefix(rec.Ref, goPrefix) || rec.Reader == "":
		return ""
	}
	status, state, code, ok := readerStatus(c.api, c.merchantCode, c.readerID)
	switch {
	case !ok || code != 200 || status == "":
		return ""
	case state == "SELECTING_TIP" || strings.HasPrefix(state, "WAITING_FOR_"):
		if status != "ONLINE" {
			return "" // it had the payment when the connection went; now nobody knows
		}
		return "on_machine"
	case status != "ONLINE" || state == "IDLE" || state == "UPDATING_FIRMWARE":
		return "not_on_machine"
	}
	return ""
}

// overKey is the status hook's own note of when it first saw a checkout over
// without a transaction ("ref@unix"): that must stand for endProof before it is
// an end, and with the preview off no authorize writes attemptEntry.Ended.
const overKey = "status_over"

func overSince(kv kvStore, ref string, now int64) int64 {
	v := kv.get(overKey)
	if i := strings.LastIndex(v, "@"); i >= 0 && v[:i] == ref {
		if at, err := strconv.ParseInt(v[i+1:], 10, 64); err == nil && at > 0 && at <= now {
			return at
		}
	}
	putOver(kv, ref, now)
	return now
}

// forgetOver: the checkout is open after all.
func forgetOver(kv kvStore, ref string) {
	if strings.HasPrefix(kv.get(overKey), ref+"@") {
		putOver(kv, "", 0)
	}
}

func putOver(kv kvStore, ref string, at int64) {
	if err := kv.put(overKey, []byte(ref+"@"+strconv.FormatInt(at, 10))); err != nil {
		logf("sumup: status: could not note the end of a checkout: %v", err)
	}
}
