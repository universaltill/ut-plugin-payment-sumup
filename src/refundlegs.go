package main

// Per-leg refunds (ut-docs#6603, ADR-0196 d.4): when core splits a refund
// across 2+ original payments of this method it sends each leg's own
// `refund_amount`. The plugin refunds exactly that on each leg, in payload
// order, and never picks or skips a leg itself (no "too large -> next leg").
// Untagged so the money path is covered by `go test`.

import (
	"math"
	"slices"
	"strings"
)

const (
	declineRefundPartial       = "refund_partial"
	declineInvalidRefundAmount = "invalid_refund_amount"
	declineTooManyLegs         = "too_many_original_payments"
	maxRefundLegs              = 16
)

// refundLeg is one planned provider refund. Full: it refunds all the leg
// took (amount + tip), so a lost-reply resend is safe to treat as ours.
type refundLeg struct {
	Ref    string
	Amount int64
	Full   bool
}

// perLegMode: a (non-reversal) refund where core sent refund_amount on at
// least one leg. A reversal never reads the field; without it the legacy
// single-leg path runs unchanged.
func perLegMode(p eventPayload) bool {
	if p.Reversal {
		return false
	}
	for _, o := range p.OriginalPayments {
		if o.RefundAmount != nil {
			return true
		}
	}
	return false
}

// planLegs validates the whole allocation before any provider call.
func planLegs(p eventPayload) ([]refundLeg, string) {
	if len(p.OriginalPayments) > maxRefundLegs {
		return nil, declineTooManyLegs
	}
	for _, o := range p.OriginalPayments {
		if strings.TrimSpace(o.TransactionRef) == "" {
			return nil, declineUnknownOriginal
		}
	}
	legs := make([]refundLeg, 0, len(p.OriginalPayments))
	var sum int64
	for _, o := range p.OriginalPayments {
		if o.RefundAmount == nil || *o.RefundAmount <= 0 || o.Amount < 0 || o.TipAmount < 0 || o.Amount > math.MaxInt64-o.TipAmount {
			return nil, declineInvalidRefundAmount
		}
		r, total := *o.RefundAmount, o.Amount+o.TipAmount
		if r > total || sum > math.MaxInt64-r {
			return nil, declineInvalidRefundAmount
		}
		sum += r
		legs = append(legs, refundLeg{Ref: o.TransactionRef, Amount: r, Full: r == total})
	}
	if sum != p.Amount {
		return nil, declineInvalidRefundAmount
	}
	return legs, ""
}

func sameLegs(rec []legRecord, plan []refundLeg) bool {
	if len(rec) != len(plan) {
		return false
	}
	for i := range plan {
		if rec[i].Ref != plan[i].Ref || rec[i].Amount != plan[i].Amount {
			return false
		}
	}
	return true
}

// refundLegs refunds each planned leg exactly once per event id. The record
// (refunds, one entry per event id) keeps each leg's state: "" not sent,
// "sending" (call made, reply not seen) or "done". Returns the first leg's
// reference on success. Any failure stops at that leg. A leg without a definite
// answer is refund_outcome_unknown; after a definite refusal with an earlier
// leg done it is refund_partial (money already moved, never rolled back).
func refundLegs(api sumupAPI, merchantCode string, st refundStore, p eventPayload) (txnID, decline string) {
	legs, dec := planLegs(p)
	if dec != "" {
		return "", dec
	}
	real := false
	for _, l := range legs {
		if !strings.HasPrefix(l.Ref, demoRefPrefix) {
			real = true
		}
	}
	if !real {
		return legs[0].Ref, "" // nothing real was charged: nothing to send back
	}
	if api == nil {
		return "", "no_api_key"
	}
	if merchantCode == "" {
		return "", declineNoMerchantCode
	}

	rec := refundRecord{ID: p.EventID, Ref: legs[0].Ref, Sale: p.OriginalSaleID, State: "legs", Legs: make([]legRecord, len(legs))}
	for i, l := range legs {
		rec.Legs[i] = legRecord{Ref: l.Ref, Amount: l.Amount}
	}
	old, found, err := st.byID(p.EventID)
	switch {
	case err != nil:
		return "", declineRefundUnknown
	case !found:
	case len(old.Legs) == 0 && old.State == refundDone: // one whole-amount refund on one leg (v1.6.0)
		return old.Ref, ""
	case !sameLegs(old.Legs, legs):
		return "", declineRefundUnknown
	default:
		rec = old
		st.nameSale(&rec, p)
	}
	save := func() error {
		if p.EventID == "" {
			return nil
		}
		if !rec.started() {
			return st.save(refundRecord{ID: p.EventID}) // nothing sent: forget it
		}
		return st.save(rec)
	}
	set := func(i int, state string, ev int64) error {
		l := &rec.Legs[i]
		l.State, l.Ev = state, ev
		if state == refundSending {
			l.At = p.Now
		}
		return save()
	}

	repeated := rec.started()
	unsent := func(i int) bool { return rec.Legs[i].State == "" && !strings.HasPrefix(legs[i].Ref, demoRefPrefix) }

	// 1. Legs of an earlier try.
	for i, l := range legs {
		switch rec.Legs[i].State {
		case "", refundDone:
			if strings.HasPrefix(l.Ref, demoRefPrefix) {
				rec.Legs[i].State = refundDone // test-mode leg: nothing to send
			}
		case refundFound:
			set(i, refundDone, rec.Legs[i].Ev)
		case refundSending:
			ev, done, byRefusal := settleRefund(api, merchantCode, st, p.EventID, l.Ref, l.Amount, rec.Legs[i].At, l.Full)
			for j := range legs {
				done = done && !(byRefusal && unsent(j))
			}
			if !done {
				logf("sumup: refund leg %s (%d) outcome unknown", maskRef(l.Ref), l.Amount)
				return "", declineRefundUnknown // the record stays: a later retry looks again
			}
			set(i, refundDone, ev)
			logf("sumup: REFUNDED %d on %s", l.Amount, maskRef(l.Ref))
		default:
			return "", declineRefundUnknown // settled under another refund id
		}
	}

	// 2. Other refunds of these payments, before the first call.
	beside := make([]map[string]bool, len(legs))
	var refs []string
	open := false
	for i, l := range legs {
		refs = append(refs, l.Ref)
		open = open || rec.Legs[i].State == ""
	}
	if open && !(st.closedNotMade(api, merchantCode, p, refs) && st.settleSaleRefunds(api, merchantCode, p, refs)) {
		return "", declineRefundNotSent
	}
	for i, l := range legs {
		if rec.Legs[i].State != "" {
			continue
		}
		blocked := false
		if beside[i], blocked = st.settleOthers(api, merchantCode, p, l.Ref, l.Amount, l.Full); blocked {
			logf("sumup: an earlier refund on %s is not settled on the till; nothing more is sent", maskRef(l.Ref))
			return "", declineRefundNotSent
		}
	}

	// A repeat: a leg that was not sent may have been given back in SumUp's own
	// app since then. Compared before any of them is sent.
	for i, l := range legs {
		if repeated && unsent(i) && !st.nothingUnknownBack(api, merchantCode, p, l.Ref) {
			logf("sumup: SumUp shows money back on %s that this till does not know, or cannot say; it is not sent", maskRef(l.Ref))
			return "", declineRefundUnknown
		}
	}

	// 3. Send what is left.
	for i, l := range legs {
		if rec.Legs[i].State != "" {
			continue
		}
		done, _, reason := st.sendOnce(api, merchantCode, p.EventID, l.Ref, l.Amount, beside[i], func(state string) error { return set(i, state, 0) }, func() bool {
			stored, found, err := st.byID(p.EventID)
			switch {
			case err != nil:
				return false
			case p.EventID == "" || !found || !stored.started():
				return !rec.started()
			}
			return sameLegStates(stored.Legs, rec.Legs)
		}, p.Now)
		if done {
			logf("sumup: REFUNDED %d on %s", l.Amount, maskRef(l.Ref))
			continue
		}
		logf("sumup: refund leg %s (%d) failed: %s", maskRef(l.Ref), l.Amount, reason)
		if reason != declineRefundUnknown && slices.ContainsFunc(rec.Legs, func(l legRecord) bool { return l.State == refundDone }) {
			return "", declineRefundPartial
		}
		return "", reason
	}
	rec.State = refundDone
	save()
	return legs[0].Ref, ""
}

// sameLegStates: the stored record is the one this call has in hand.
func sameLegStates(a, b []legRecord) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].State != b[i].State {
			return false
		}
	}
	return true
}
