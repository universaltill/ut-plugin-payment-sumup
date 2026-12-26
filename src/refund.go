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
// refund" answers (409 not refundable in its state, 422 processor refused, or
// a 400 that names less than amount as what is left); only these let a
// split-tender refund move on to the next leg. Never any other 400.
func sumupTooLarge(status int, body []byte, amount int64) bool {
	left, known := maxRefundable(status, body)
	return status == 409 || status == 422 || known && left < amount
}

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
	left, known := maxRefundable(status, body)
	return refundReply{tooLarge: sumupTooLarge(status, body, amount), nothingLeft: known && left == 0, reason: declineRefundDenied}
}

const declineRefundUnknown = "refund_outcome_unknown"

// refundRecord remembers a refund sent for one event id (ut-docs#6598).
// SumUp's refund call has no idempotency key, so a retry after a lost reply
// must be answered from this record or sent to the same leg only.
type refundRecord struct {
	ID    string `json:"id"`
	Ref   string `json:"ref"`
	State string `json:"state"` // refundstore.go; per-leg: "legs" or "done"
	// Legs is set only by a per-leg refund (v1.7.0, ut-docs#6603); a v1.6.0
	// record has none and is read as one whole-amount refund on Ref.
	Legs []legRecord `json:"legs,omitempty"`
	Sale string      `json:"sale,omitempty"` // "" before v1.14.3, or not known
	// Since v1.14.0 (refundproof.go): what was sent, when (unix seconds) and,
	// once matched, SumUp's refund event id. Unused when Legs is set.
	Amount int64 `json:"amount,omitempty"`
	At     int64 `json:"at,omitempty"`
	Ev     int64 `json:"ev,omitempty"`
	Said   bool  `json:"said,omitempty"` // as in legRecord
}

// legRecord is one leg of a per-leg refund; State "" = not sent.
type legRecord struct {
	Ref    string `json:"ref"`
	Amount int64  `json:"amount"`
	State  string `json:"state,omitempty"`
	At     int64  `json:"at,omitempty"` // as in refundRecord
	Ev     int64  `json:"ev,omitempty"`
	// Said: done because a manager said so. SumUp did not: it explains no money there.
	Said bool `json:"said,omitempty"`
}

// started: money of this refund moved or may have moved.
func (r refundRecord) started() bool {
	for _, l := range r.Legs {
		if l.State != "" {
			return true
		}
	}
	return len(r.Legs) == 0 && r.State != ""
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
// call (refundstore.go): a repeat of a finished refund is answered from it; a
// retry after a lost reply is settled on the SAME transaction only
// (settleRefund, refundproof.go). Another open refund of the payment is settled
// first (refundsettle.go).
//
// Every decline goes through safeRefundCode (declinecodes.go).
func refundSale(api sumupAPI, merchantCode string, kv kvStore, links linkStore, p eventPayload) (txnID, decline string) {
	txnID, decline = refundAny(api, strings.TrimSpace(merchantCode), kv, links, p)
	return txnID, safeRefundCode(refundsOf(kv, links), p.EventID, decline)
}

func refundAny(api sumupAPI, merchantCode string, kv kvStore, links linkStore, p eventPayload) (txnID, decline string) {
	st := refundsOf(kv, links)
	if perLegMode(p) {
		return refundLegs(api, merchantCode, st, p)
	}
	rec, found, err := st.byID(p.EventID)
	switch {
	case err != nil:
		logf("sumup: the refund records cannot be read: %v", err)
		return "", declineRefundUnknown
	case !found:
	case rec.State == refundDone:
		return rec.Ref, ""
	case rec.State == refundFound && rec.Amount == p.Amount: // SumUp shows it; a v1.13.0 record got its amount from there
		rec.State = refundDone
		st.save(rec)
		return rec.Ref, ""
	case rec.State != refundSending || rec.Amount != 0 && rec.Amount != p.Amount:
		return "", declineRefundUnknown
	case api == nil || merchantCode == "":
		logf("sumup: an open refund cannot be looked up without the API key and the merchant code")
		return "", declineRefundUnknown
	default:
		st.nameSale(&rec, p)
		t := legTotal(p, rec.Ref)
		ev, done := settleRefund(api, merchantCode, st, p.EventID, rec.Ref, p.Amount, rec.At, t > 0 && p.Amount >= t)
		if !done {
			return "", declineRefundUnknown // the record stays: a later retry looks again
		}
		rec.State, rec.Amount, rec.Ev = refundDone, p.Amount, ev
		st.save(rec)
		return rec.Ref, ""
	}
	refs := refundRefs(kv, links, p, "sale_txn:")
	if len(refs) == 0 {
		return "", declineUnknownOriginal
	}
	mark := func(id string) func(state string) error {
		return func(state string) error {
			if p.EventID == "" {
				return nil // an older till sends no id: nothing to repeat
			}
			return st.save(refundRecord{ID: p.EventID, Ref: id, Sale: p.OriginalSaleID, State: state, Amount: p.Amount, At: p.Now})
		}
	}
	// Every payment of the sale is looked at before anything is sent. "Whole" only
	// counts with one candidate: the refund could go to another payment.
	beside := map[string]map[string]bool{}
	if !st.closedNotMade(api, merchantCode, p, slices.Clone(refs)) {
		return "", declineRefundNotSent
	}
	if slices.ContainsFunc(refs, func(id string) bool { return !strings.HasPrefix(id, demoRefPrefix) }) && !st.settleSaleRefunds(api, merchantCode, p, refs) {
		return "", declineRefundNotSent
	}
	for _, id := range refs {
		if strings.HasPrefix(id, demoRefPrefix) {
			continue
		}
		t := legTotal(p, id)
		b, blocked := st.settleOthers(api, merchantCode, p, id, p.Amount, len(refs) == 1 && t > 0 && p.Amount >= t)
		if blocked {
			logf("sumup: an earlier refund on %s is not settled on the till; nothing more is sent", maskRef(id))
			return "", declineRefundNotSent
		}
		beside[id] = b
	}
	last := declineRefundNotSent
	for _, id := range refs {
		if strings.HasPrefix(id, demoRefPrefix) {
			return id, "" // nothing real was charged: nothing to send back
		}
		if api == nil {
			return "", "no_api_key"
		}
		if merchantCode == "" {
			return "", declineNoMerchantCode
		}
		done, tooLarge, reason := st.sendOnce(api, merchantCode, p.EventID, id, p.Amount, beside[id], mark(id), func() bool {
			rec, found, err := st.byID(p.EventID)
			return err == nil && (p.EventID == "" || !found || !rec.started())
		}, p.Now)
		if done {
			logf("sumup: REFUNDED %d on %s", p.Amount, maskRef(id))
			return id, ""
		}
		if last = reason; !tooLarge {
			break
		}
	}
	return "", last
}
