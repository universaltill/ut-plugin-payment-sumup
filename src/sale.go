package main

// Pay again on a locked sale (ut-docs PR 8775; universal-till PR 3128). The
// till frees the sale on a verdict code. A try closed only by the inference
// "no transaction, time over, reader idle" (settleEarlier, goneAndIdle, the Go
// resend) proves nothing: SumUp never showed FAILED or CANCELLED for it. So
// while such a try of the request id is not proven, no try of that id answers
// a verdict, and none says not_charged. Till v0.45.0 frees a locked sale on
// every answer but outcome_unknown (universal-till internal/pages/pos_api.go),
// so every answer but "approved" becomes outcome_unknown.

import "slices"

// verdictCodes say what happened to the payment (contract: "only a verdict
// about the payment frees it"), plus `failed`, the Solo end with the preview
// off. A till that follows the contract frees the sale on these; v0.45.0 on
// every code but outcome_unknown.
var verdictCodes = map[string]bool{
	"failed": true, "declined": true, "card_declined": true, "insufficient_funds": true, "expired_card": true, "pin_required": true,
	"cancelled": true, "cancelled_on_terminal": true, "reader_timeout": true, "payment_failed": true,
}

// maxUnproven: more tries without proof are not started; each one costs a
// lookup inside the till's 30 s gate on every Pay.
const maxUnproven = 3

// inferred records ref as a try of id that ended without proof. false: it
// could not be written down, or there are maxUnproven already. Then nothing
// new may start and the answer is outcome_unknown.
func inferred(kv kvStore, rec attemptEntry, e attemptEntry) bool {
	if len(rec.Unproven) >= maxUnproven {
		logf("sumup: %d earlier tries of this payment have no proof; no new one starts", len(rec.Unproven))
		return false
	}
	e.Unproven = slices.Clone(rec.Unproven)
	if !slices.Contains(e.Unproven, rec.Ref) { // Go sends the same id again
		e.Unproven = append(e.Unproven, rec.Ref)
	}
	return putAttempt(kv, e) == nil
}

// recheckUnproven looks again at the unproven tries of id. A paid one is this
// sale's payment and is returned; a FAILED or CANCELLED one is proven and
// dropped; the rest stay.
// can: time is left for one more call inside the till's gate.
func recheckUnproven(kv kvStore, id string, can func() bool, look func(ref string) (*transactionPollEntry, bool)) *transactionPollEntry {
	rec, found := findAttempt(kv, id)
	if !found || len(rec.Unproven) == 0 {
		return nil
	}
	left := []string{}
	for _, ref := range rec.Unproven {
		t, ok := (*transactionPollEntry)(nil), false
		if can() {
			t, ok = look(ref)
		}
		switch {
		case ok && t != nil && t.Status == "SUCCESSFUL":
			logf("sumup: an earlier try of this payment was paid after all (%s)", maskRef(ref))
			return t
		case ok && isFailed(t):
		default:
			left = append(left, ref)
		}
	}
	if len(left) < len(rec.Unproven) {
		rec.Unproven = left
		putAttempt(kv, rec)
	}
	return nil
}

// finishSale: with an unproven try on record every answer but approved
// becomes outcome_unknown, without not_charged.
func finishSale(kv kvStore, id string, out readerOutcome) readerOutcome {
	if out.approved {
		markPaid(kv, id)
		return out
	}
	if rec, found := findAttempt(kv, id); found && len(rec.Unproven) > 0 {
		out.notCharged = false
		if out.reason != "outcome_unknown" {
			logf("sumup: %s, but an earlier try of this payment is not proven; answered outcome_unknown", out.reason)
			out.reason = "outcome_unknown"
		}
	}
	return out
}
