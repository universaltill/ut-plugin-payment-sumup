package main

// Provider refund against the original SumUp transaction (ut-docs#6438).
// Untagged so the money path is covered by `go test`; main.go only wires the
// host.

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

const declineUnknownOriginal = "unknown_original_payment"

// sumupTooLarge are SumUp's definite "this transaction cannot take that
// refund" answers (409 not refundable in its state, 422 processor refused
// with max_refundable_amount); only these let a split-tender refund move on
// to the next leg.
func sumupTooLarge(status int) bool { return status == 409 || status == 422 }

// declineNoMerchantCode: the v1.0 refund endpoint needs the merchant code
// (setting sumup_merchant_code). Never falls back to the retired legacy path.
const declineNoMerchantCode = "no_merchant_code"

// refundPath is SumUp's v1.0 payments refunds endpoint (ut-docs#6695).
func refundPath(merchantCode, txnID string) string {
	return "/v1.0/merchants/" + url.PathEscape(merchantCode) + "/payments/" + url.PathEscape(txnID) + "/refunds"
}

// refundReply is SumUp's answer to one refund request.
type refundReply struct {
	done        bool
	tooLarge    bool   // definite: this transaction cannot take that refund
	nothingLeft bool   // definite: everything was given back already
	reason      string // "" when done; declineRefundUnknown = no definite answer
}

// sendRefund asks SumUp to refund amount (integer minor units) on one
// transaction. Only a 2xx and a 4xx are answers. Everything else (no reply,
// 5xx, 3xx, 408) may have been applied and is declineRefundUnknown: the till
// takes any other code for "nothing sent" and lets the cashier start a new
// refund. The host reports a failed connection and a lost reply with the same
// code, so "nothing was sent" can not be proven here (sumupAnswers does that
// before the call). SumUp's own code goes to the log only.
func sendRefund(api sumupAPI, merchantCode, txnID string, amount int64) refundReply {
	reqBody, _ := json.Marshal(map[string]any{"amount": amount})
	body, status, ok := api.call("POST", refundPath(merchantCode, txnID), reqBody)
	if !ok {
		return refundReply{reason: declineRefundUnknown}
	}
	// The v1.0 endpoint answers 201 on success; treat any 2xx as success.
	if status >= 200 && status < 300 {
		return refundReply{done: true}
	}
	if status < 400 || status >= 500 || status == 408 {
		return refundReply{reason: declineRefundUnknown}
	}
	var errResp struct {
		Error string `json:"error_code"`
	}
	_ = json.Unmarshal(body, &errResp)
	logf("sumup: refund refused: http %d %s", status, scrubRefs(sanitizeType(errResp.Error)))
	return refundReply{tooLarge: sumupTooLarge(status), nothingLeft: nothingLeft(status, body), reason: declineRefundDenied}
}

// refundOne is sendRefund for a first try.
func refundOne(api sumupAPI, merchantCode, txnID string, amount int64) (done, tooLarge bool, reason string) {
	r := sendRefund(api, merchantCode, txnID, amount)
	return r.done, r.tooLarge, r.reason
}

const (
	refundsKey           = "refunds"
	maxRefundRecords     = 8
	declineRefundUnknown = "refund_outcome_unknown"
	declineRefundStorage = "refund_storage_error"
)

// refundRecord remembers a refund sent for one event id (ut-docs#6598).
// SumUp's refund call has no idempotency key, so a retry after a lost reply
// must be answered from this record or sent to the same leg only.
type refundRecord struct {
	ID    string `json:"id"`
	Ref   string `json:"ref"`
	State string `json:"state"` // "sending" (reply not seen) or "done"; per-leg: "legs" or "done"
	// Legs is set only by a per-leg refund (v1.7.0, ut-docs#6603); a v1.6.0
	// record has none and is read as one whole-amount refund on Ref.
	Legs []legRecord `json:"legs,omitempty"`
	// Since v1.14.0 (refundproof.go): what was sent, when (unix seconds) and,
	// once matched, SumUp's refund event id. Unused when Legs is set.
	Amount int64 `json:"amount,omitempty"`
	At     int64 `json:"at,omitempty"`
	Ev     int64 `json:"ev,omitempty"`
}

// legRecord is one leg of a per-leg refund; State "" = not sent, "sending",
// "done".
type legRecord struct {
	Ref    string `json:"ref"`
	Amount int64  `json:"amount"`
	State  string `json:"state,omitempty"`
	At     int64  `json:"at,omitempty"` // as in refundRecord
	Ev     int64  `json:"ev,omitempty"`
}

// open: a refund was sent and its answer was never seen.
func (r refundRecord) open() bool {
	for _, l := range r.Legs {
		if l.State == "sending" {
			return true
		}
	}
	return len(r.Legs) == 0 && r.State == "sending"
}

// openElsewhere: ANOTHER refund on ref is open. Nothing more may be sent on
// that payment: the till may have taken the first one for declined (plugins
// before v1.14.0 told it so) and be asking for the same money again.
func openElsewhere(kv kvStore, eventID, ref string) bool {
	for _, r := range loadRefundRecords(kv) {
		if r.ID == eventID {
			continue
		}
		if len(r.Legs) == 0 && r.Ref == ref && r.State == "sending" {
			return true
		}
		for _, l := range r.Legs {
			if l.Ref == ref && l.State == "sending" {
				return true
			}
		}
	}
	return false
}

func loadRefundRecords(kv kvStore) []refundRecord {
	var l []refundRecord
	_ = json.Unmarshal([]byte(kv.get(refundsKey)), &l)
	return l
}

// saveRefundRecord upserts rec (newest last, bounded: the oldest finished one
// goes first, an open one only when all are open); state "" removes it.
// It returns the storage error (also logged). Callers that write "sending"
// before a money call must fail closed on it (ut-docs#6650); the ones that
// write "done" or clear may ignore it: the call already happened or nothing
// was sent.
func saveRefundRecord(kv kvStore, rec refundRecord) error {
	out := make([]refundRecord, 0, maxRefundRecords)
	for _, o := range loadRefundRecords(kv) {
		if o.ID != rec.ID {
			out = append(out, o)
		}
	}
	if rec.State != "" {
		out = append(out, rec)
	}
	for len(out) > maxRefundRecords {
		drop := max(0, slices.IndexFunc(out[:len(out)-1], func(r refundRecord) bool { return !r.open() }))
		out = slices.Delete(out, drop, drop+1)
	}
	b, _ := json.Marshal(out)
	err := kv.put(refundsKey, b)
	if err != nil {
		logf("sumup: could not save the refund record (%v); a retry of this refund may need the SumUp dashboard", err)
	}
	return err
}

// legTotal is what core says the original payment on ref took (0 = unknown).
func legTotal(p eventPayload, ref string) int64 {
	for _, o := range p.OriginalPayments {
		if o.TransactionRef == ref {
			return o.Amount + o.TipAmount
		}
	}
	return 0
}

// refundSale finds the original transaction (refundRefs) and refunds it: one
// transaction only, never split across two. With several candidate legs it
// moves on only after a definite "too large" answer; any other failure
// declines. It never guesses: no reference means unknown_original_payment.
//
// A demo- reference is approved without a call; a real one needs api (nil =
// no key: no_api_key). With an event id, a record is written before the
// call: a repeat of a finished refund is answered from it; a retry after a
// lost reply is settled on the SAME transaction only (settleRefund,
// refundproof.go) and is refund_outcome_unknown when SumUp shows no proof.
//
// Every decline goes through safeRefundCode (declinecodes.go).
func refundSale(api sumupAPI, merchantCode string, kv kvStore, links linkStore, p eventPayload) (txnID, decline string) {
	txnID, decline = refundAny(api, merchantCode, kv, links, p)
	return txnID, safeRefundCode(kv, p.EventID, decline)
}

func refundAny(api sumupAPI, merchantCode string, kv kvStore, links linkStore, p eventPayload) (txnID, decline string) {
	if perLegMode(p) {
		return refundLegs(api, merchantCode, kv, p)
	}
	if p.EventID != "" {
		for _, rec := range loadRefundRecords(kv) {
			if rec.ID != p.EventID {
				continue
			}
			if rec.State == "done" {
				return rec.Ref, ""
			}
			if api == nil || strings.TrimSpace(merchantCode) == "" {
				logf("sumup: an open refund cannot be looked up without the API key and the merchant code")
				return "", declineRefundUnknown
			}
			t := legTotal(p, rec.Ref)
			ev, done, reason := settleRefund(api, merchantCode, kv, p.EventID, rec.Ref, p.Amount, rec.At, t > 0 && p.Amount >= t)
			if !done {
				return "", reason // the record stays: a later retry looks again
			}
			rec.State, rec.Amount, rec.Ev = "done", p.Amount, ev
			saveRefundRecord(kv, rec)
			return rec.Ref, ""
		}
	}
	refs := refundRefs(kv, links, p, "sale_txn:")
	if len(refs) == 0 {
		return "", declineUnknownOriginal
	}
	for _, id := range refs {
		if openElsewhere(kv, p.EventID, id) {
			logf("sumup: an earlier refund on %s has no answer yet; nothing more is sent", maskRef(id))
			return "", declineRefundUnknown
		}
	}
	last := declineRefundNotSent
	for _, id := range refs {
		if strings.HasPrefix(id, demoRefPrefix) {
			return id, "" // nothing real was charged: nothing to send back
		}
		if api == nil {
			return "", "no_api_key"
		}
		if strings.TrimSpace(merchantCode) == "" {
			return "", declineNoMerchantCode
		}
		if !sumupAnswers(api, transactionPath(merchantCode, id)) {
			return "", declineRefundNotSent
		}
		if p.EventID != "" {
			// Fail closed: without the "sending" record a lost reply would be
			// retried as a new refund (double refund, ut-docs#6650).
			if err := saveRefundRecord(kv, refundRecord{ID: p.EventID, Ref: id, State: "sending", Amount: p.Amount, At: p.Now}); err != nil {
				saveRefundRecord(kv, refundRecord{ID: p.EventID}) // best effort: no stale earlier candidate
				return "", declineRefundStorage
			}
		}
		done, tooLarge, reason := refundOne(api, merchantCode, id, p.Amount)
		if done {
			if p.EventID != "" {
				saveRefundRecord(kv, refundRecord{ID: p.EventID, Ref: id, State: "done", Amount: p.Amount, At: p.Now})
			}
			logf("sumup: REFUNDED %d on %s", p.Amount, maskRef(id))
			return id, ""
		}
		last = reason
		if !tooLarge {
			if p.EventID != "" && reason != declineRefundUnknown {
				saveRefundRecord(kv, refundRecord{ID: p.EventID}) // definite refusal: nothing sent
			}
			return "", reason
		}
		if p.EventID != "" {
			// Definite "too large": nothing sent on id. Clear now, before the
			// next candidate's "sending" save: a stale "sending" record on id
			// would make a retry resend here, read "nothing left" as ours and
			// approve with no money moved (ut-docs#6650 review F1).
			saveRefundRecord(kv, refundRecord{ID: p.EventID})
		}
	}
	return "", last
}
