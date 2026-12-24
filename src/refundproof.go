package main

// Settling a refund whose reply was lost (ut-docs#8554).
//
// SumUp's refund call has no idempotency key. Its page (developer.sumup.com/
// api/transactions/refund) says: "Retrieve the transaction afterwards to
// inspect its refunded amount and refund events." So a retry first reads the
// transaction (GET /v2.1/merchants/{m}/transactions?id=) and looks for OUR
// refund: exactly one REFUND event of exactly this amount, created around the
// moment we sent it, that no other refund of this till can claim.
//
// Found = done, nothing is sent. Found but still REFUND_PENDING = unknown, and
// nothing is sent. Not found proves nothing (the sandbox check
// of 2026-11-17 showed that a refund can be missing from the lookup), so a
// partial refund stays refund_outcome_unknown. A full refund may be sent again
// (SumUp never gives back more than was paid), and a refusal of that resend is
// ours only when SumUp says that nothing is left to refund.

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	refundEventBefore = 60  // seconds: the till's clock may be a little ahead
	refundEventAfter  = 120 // seconds: SumUp may record the refund a little later
)

type refundEventRow struct {
	ID        int64           `json:"id"`
	Type      string          `json:"type"`       // in events[]
	EventType string          `json:"event_type"` // in transaction_events[]
	Status    string          `json:"status"`
	Amount    json.RawMessage `json:"amount"` // major units
	Timestamp string          `json:"timestamp"`
}

func transactionPath(merchantCode, txnID string) string {
	return "/v2.1/merchants/" + url.PathEscape(merchantCode) + "/transactions?id=" + url.QueryEscape(txnID)
}

// final: the money is on its way back. Of the other statuses only FAILED is an
// end; PENDING, REFUND_PENDING and any new word are not.
func (e refundEventRow) final() bool { return e.Status == "REFUNDED" || e.Status == "SUCCESSFUL" }

// txView is what SumUp shows of one payment: its REFUND events but the failed
// ones. ok = it could be read.
type txView struct {
	ok      bool
	code    string
	amount  int64 // all that the payment took, tip included; 0 = not shown
	refunds []refundEventRow
}

func (t txView) pending() bool {
	return slices.ContainsFunc(t.refunds, func(e refundEventRow) bool { return !e.final() })
}

// takes: amount is the whole payment by SumUp's own figure. The till may not
// know a tip that was given on the reader, and SumUp's limit ("cannot exceed
// the amount eligible for a refund") only protects a refund of all of it.
func (t txView) takes(amount int64) bool { return t.ok && t.amount > 0 && amount >= t.amount }

func readTransaction(api sumupAPI, merchantCode, txnID string) txView {
	body, status, ok := api.call("GET", transactionPath(merchantCode, txnID), nil)
	if !ok || status < 200 || status >= 300 {
		return txView{}
	}
	var t struct {
		ID       string           `json:"id"`
		Code     string           `json:"transaction_code"`
		Amount   json.RawMessage  `json:"amount"`
		Events   []refundEventRow `json:"events"`
		Detailed []refundEventRow `json:"transaction_events"`
	}
	if json.Unmarshal(body, &t) != nil || t.ID != txnID {
		return txView{}
	}
	pick := func(rows []refundEventRow) (out []refundEventRow) {
		for _, e := range rows {
			if firstNonEmpty(e.Type, e.EventType) == "REFUND" && e.Status != "FAILED" {
				out = append(out, e)
			}
		}
		return out
	}
	// The two lists describe the same events: never add them up.
	v := txView{ok: true, code: t.Code, refunds: pick(t.Events)}
	v.amount, _ = rawMinor(t.Amount)
	if len(v.refunds) == 0 {
		v.refunds = pick(t.Detailed)
	}
	return v
}

func near(at, sentAt int64) bool {
	return at >= sentAt-refundEventBefore && at <= sentAt+refundEventAfter
}

// rivals looks at every other refund this till has on record for the same
// payment and amount around the same time. claimed are the events already
// matched to one of them; open means that one of them has no event yet, so an
// event we find could be its own.
func rivals(st refundStore, eventID, ref string, amount, sentAt int64) (claimed map[int64]bool, open bool) {
	parts, err := st.on(ref, eventID)
	if err != nil {
		return nil, true
	}
	claimed = map[int64]bool{}
	for _, p := range parts {
		switch l := p.get(); {
		case l.State == refundVoid:
		case l.Ev != 0:
			claimed[l.Ev] = true
		case l.At == 0 && (l.Amount == 0 || l.Amount == amount):
			open = true // from before v1.14.0: no time kept, no amount for a whole refund
		case l.Amount == amount && near(l.At, sentAt):
			open = true
		}
	}
	return claimed, open
}

// provenRefund returns the id of the one SumUp event that is this refund.
// pending: SumUp shows one that may be ours and is not final. sentAt 0 (a
// record from before v1.14.0) is never proven.
func provenRefund(st refundStore, tx txView, eventID, ref string, amount, sentAt int64) (ev int64, ok, pending bool) {
	if sentAt == 0 {
		return 0, false, false
	}
	claimed, open := rivals(st, eventID, ref, amount, sentAt)
	if open {
		return 0, false, false
	}
	var found []int64
	for _, e := range tx.refunds {
		minor, ok := rawMinor(e.Amount)
		at, err := time.Parse(time.RFC3339Nano, e.Timestamp)
		if !ok || err != nil || minor != amount || !near(at.Unix(), sentAt) || claimed[e.ID] {
			continue
		}
		if !e.final() {
			return 0, false, true
		}
		found = append(found, e.ID)
	}
	if len(found) != 1 {
		return 0, false, false
	}
	return found[0], true, false
}

// settleRefund answers a retry of a refund that is on record as open. full: the
// refund is all that the payment took. never: proven that it did not go
// through, so it may be sent again. Neither = not known.
func settleRefund(api sumupAPI, merchantCode string, st refundStore, eventID, ref string, amount, sentAt, seen, now int64, full bool) (ev int64, done, never bool) {
	tx := readTransaction(api, merchantCode, ref)
	ev, ok, pending := provenRefund(st, tx, eventID, ref, amount, sentAt)
	switch {
	case ok:
		return ev, true, false
	case pending || tx.pending():
		return 0, false, false
	case !full || !tx.takes(amount):
		return 0, false, st.notRefunded(api, merchantCode, tx, ref, max(sentAt, seen), now)
	}
	r := sendRefund(api, merchantCode, ref, amount)
	if r.done || r.nothingLeft {
		st.closeBeside(ref, eventID, amount, r.done)
		return 0, true, false
	}
	// Lost again, or refused but not because the money is already back: that
	// says nothing about the first request.
	return 0, false, false
}

// nothingLeft reads SumUp's 422 {"errors":[{"code":"INVALID_AMOUNT",
// "reason":"amount_too_high","max_refundable_amount":0}]}.
func nothingLeft(status int, body []byte) bool {
	if status != 422 {
		return false
	}
	var b struct {
		Errors []struct {
			Reason string `json:"reason"`
			Max    *int64 `json:"max_refundable_amount"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &b) != nil {
		return false
	}
	for _, e := range b.Errors {
		if e.Reason == "amount_too_high" && e.Max != nil && *e.Max == 0 {
			return true
		}
	}
	return false
}

// refundLegacySetting ("true") sends refunds to the endpoint used before
// v1.11.0. It is a hidden, manual way back in case SumUp refuses the v1.0 one
// for a shop: v1.0 has never run against real SumUp, the old one did
// (2026-11-17, one full refund). Never chosen automatically: a fallback after
// an unclear answer could refund twice.
const refundLegacySetting = "sumup_refund_legacy_api"

func refundAPIFor(get func(string) string, api sumupAPI) sumupAPI {
	if api == nil || !truthy(get(refundLegacySetting)) {
		return api
	}
	return legacyRefundAPI{api}
}

// legacyRefundAPI turns the v1.0 refund call into POST /v0.1/me/refund/{id}
// with a major-unit decimal; every other call passes through.
type legacyRefundAPI struct{ sumupAPI }

func (l legacyRefundAPI) call(method, path string, body []byte) ([]byte, int, bool) {
	rest, isRefund := strings.CutSuffix(path, "/refunds")
	_, id, found := strings.Cut(rest, "/payments/")
	if method != "POST" || !isRefund || !found {
		return l.sumupAPI.call(method, path, body)
	}
	var req struct {
		Amount int64 `json:"amount"`
	}
	_ = json.Unmarshal(body, &req)
	b, _ := json.Marshal(map[string]any{"amount": minorToMajor(req.Amount)})
	return l.sumupAPI.call(method, "/v0.1/me/refund/"+id, b)
}
