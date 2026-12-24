package main

// payment.sumup.status (ut-docs#6577, #6440): what happened to an authorize
// whose outcome the till does not know. Built against the PROPOSED contract
// text (ut-docs PR 8775, reference/payment-provider-contract.md, section A);
// no released till calls it yet and an older one ignores the hook. Read only:
// it never stops, starts or refunds anything and never changes the attempt
// record. Whatever SumUp does not prove is "pending".

import (
	"encoding/json"
	"strings"
)

// statusHookFromSettings returns the answer, or false while the capabilities
// preview is off (non-zero exit: the till then knows nothing, as today).
func statusHookFromSettings(get func(string) string, mk apiMaker, kv kvStore, clk clock, p eventPayload) ([]byte, bool) {
	if !capsEnabled(get) {
		return nil, false
	}
	m := map[string]any{"status": "pending"}
	key, merchant := strings.TrimSpace(get("sumup_api_key")), strings.TrimSpace(get("sumup_merchant_code"))
	rec, found := findAttempt(kv, strings.TrimSpace(p.AuthorizeRequestID))
	// SumUp has no holds, so capture and release are never ours. Without a
	// record we do not know what to ask for: that is not "not_found".
	if found && (p.Kind == "" || p.Kind == "authorize") {
		if rec.Ref == "" {
			m["status"] = "declined" // refused, or ended without a payment
		} else if key != "" && merchant != "" {
			c := &readerCharger{api: mk(key, merchant), clk: clk, kv: kv, merchantCode: merchant,
				readerID: rec.Reader, start: clk.now(), caps: true}
			m = c.statusOf(rec, p.Amount)
		}
	}
	b, _ := json.Marshal(m)
	return b, true
}

func (c *readerCharger) statusOf(rec attemptEntry, asked int64) map[string]any {
	pending := map[string]any{"status": "pending"}
	t, ok := c.lookup(rec.Ref)
	if ok && t == nil && rec.Reader != "" {
		t = c.checkoutEnd(rec.Ref, rec.Checkout)
	}
	switch {
	case !ok || t == nil:
		return pending
	case t.Status == "CANCELLED":
		return map[string]any{"status": "cancelled"}
	case t.Status == "FAILED":
		return map[string]any{"status": "declined"}
	case t.Status != "SUCCESSFUL":
		return pending
	}
	// The amount the till asked for must match: SumUp's amount includes the
	// tip the customer added on the reader.
	total, okAmount := rawMinor(t.Amount)
	tip := parseTipAmountMinor(t.TipAmount)
	switch {
	case !okAmount || total <= 0 || t.ID == "":
		return pending
	case total == asked:
		tip = 0
	case total-tip != asked:
		return pending
	}
	m := map[string]any{"status": "approved", "amount": asked, "transaction_ref": t.ID, "tip_amount": tip}
	if r := receiptText(t); r != "" {
		m["receipt_text"] = r
	}
	return m
}
