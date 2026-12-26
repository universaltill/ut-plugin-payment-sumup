package main

// The decline codes the till acts on (ut-docs reference/
// payment-provider-contract.md, "Refund: which answers are a refusal", PR
// 8775). A code that says "refused" or "not sent" lets the till free the sale
// and start a refund with a new id, so it must be certain. Till v0.45.0 frees
// a refund on every code but refund_partial and (refund_)outcome_unknown, and
// a locked sale on every code but outcome_unknown.
//
// The host gives one code for "no connection" and for "reply lost", so one
// failed request proves nothing. sumupAnswers does: it asks a read-only
// question first, and only an answer lets the money request go out. No answer =
// that request was never made.

import "strings"

const (
	declineRefundDenied  = "refund_denied"   // SumUp refused it for good (a definite 4xx)
	declineRefundNotSent = "refund_not_sent" // certain: no refund request left the till

	// declineNotRecorded: the payment could not be written down, so it was not
	// started: nobody could find it again (status.go). The till shows "The card
	// reader could not start. Nothing was charged."
	declineNotRecorded = "reader_not_ready"
)

// sumupAnswers reports whether SumUp answers this GET at all, whatever it says.
func sumupAnswers(api sumupAPI, path string) bool {
	_, _, ok := api.call("GET", path, nil)
	return ok
}

// safeRefundCode is the last step of every declined refund: only codes on the
// till's list go out, and none of them once money of this very refund moved or
// may have moved.
func safeRefundCode(st refundStore, eventID, code string) string {
	switch code {
	case "", declineRefundPartial, declineRefundUnknown:
		return code
	}
	if rec, found, err := st.byID(eventID); err != nil || found && rec.started() {
		return declineRefundUnknown
	}
	switch code {
	case declineRefundDenied, declineRefundNotSent, declineUnknownOriginal, declineTooManyLegs,
		declineInvalidRefundAmount, declineNoMerchantCode, "no_api_key", "currency_mismatch":
		return code
	case "currency_unknown", "unsupported_currency", "unsupported_decimals":
		return declineRefundNotSent // decided before any request; the till does not list these
	}
	return declineRefundUnknown
}

// earlySaleCode is for a decline before SumUp was asked (no key, no reader,
// currency). It says nothing about an earlier try of the same payment that is
// still open.
func earlySaleCode(kv kvStore, requestID, code string) string {
	if rec, found := findAttempt(kv, requestID); found && (rec.Ref != "" || len(rec.Unproven) > 0) {
		return "outcome_unknown"
	}
	return code
}

// earlyCode is the code of a call that is refused before anything is asked
// (currency, reader, key): an open request of the same id stays open.
func earlyCode(kv kvStore, links linkStore, ev event, code string) string {
	if strings.HasSuffix(ev.Type, ".refund") {
		return safeRefundCode(refundsOf(kv, links), ev.ID, code)
	}
	return earlySaleCode(kv, ev.ID, code)
}
