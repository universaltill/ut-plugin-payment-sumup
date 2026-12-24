package main

// Pay again on a locked sale (ut-docs PR 8775; universal-till PR 3128). The
// till frees the sale on a verdict code. A try closed only by the inference
// "no transaction, time over, reader idle" (settleEarlier, goneAndIdle, the Go
// resend) proves nothing: SumUp never showed FAILED or CANCELLED for it. So
// while such a try of the request id is not proven, no try of that id answers
// a verdict, and none says not_charged.

import "slices"

// verdictCodes free a locked sale on the till (contract: "only a verdict about
// the payment frees it").
var verdictCodes = map[string]bool{
	"declined": true, "card_declined": true, "insufficient_funds": true, "expired_card": true, "pin_required": true,
	"cancelled": true, "cancelled_on_terminal": true, "reader_timeout": true, "payment_failed": true,
}

// inferred records ref as a try of id that ended without proof.
func inferred(rec attemptEntry, e attemptEntry) attemptEntry {
	e.Unproven = append(slices.Clone(rec.Unproven), rec.Ref)
	return e
}

// recheckUnproven looks again at the unproven tries of id. A paid one is this
// sale's payment and is returned; a FAILED or CANCELLED one is proven and
// dropped; the rest stay.
func recheckUnproven(kv kvStore, id string, look func(ref string) (*transactionPollEntry, bool)) *transactionPollEntry {
	rec, found := findAttempt(kv, id)
	if !found || len(rec.Unproven) == 0 {
		return nil
	}
	left := []string{}
	for _, ref := range rec.Unproven {
		t, ok := look(ref)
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

// finishSale: with an unproven try on record a verdict becomes outcome_unknown
// and not_charged is dropped.
func finishSale(kv kvStore, id string, out readerOutcome) readerOutcome {
	if out.approved {
		return out
	}
	if rec, found := findAttempt(kv, id); found && len(rec.Unproven) > 0 {
		out.notCharged = false
		if verdictCodes[out.reason] {
			logf("sumup: %s, but an earlier try of this payment is not proven; answered outcome_unknown", out.reason)
			out.reason = "outcome_unknown"
		}
	}
	return out
}
