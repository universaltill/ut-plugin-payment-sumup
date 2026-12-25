package main

// Refunds of the same payment and one that is open: the till marked it as
// handled, or a plugin before v1.14.0 told the till "declined". First the open
// one is settled from SumUp. While it stays in doubt nothing is sent and the new
// refund is answered refund_not_sent, so the sale stays usable; the open refund's
// own id is still unknown (safeRefundCode).
//
// "Approved" without sending is only for a refund that is tied to this same
// event id (ut-docs reference/payment-provider-contract.md). An older refund
// that SumUp shows as done is settled for its own id only: by its own retry, by
// the manager's decision (closed_refunds), or when the till has booked all that
// SumUp shows (refunded_amount). Until then no other refund is sent beside it,
// whatever the amount. "Not refunded" is checked before this: refundnotmade.go.

import (
	"slices"
	"strings"
)

// settleOthers settles the other open refunds on ref. blocked: one stays in
// doubt. whole: this refund gives back all that the payment took (txView.takes). It may be
// sent beside an open one, since SumUp refuses more than what is left: "It must
// be greater than zero and cannot exceed the amount eligible for a refund"
// (developer.sumup.com/api/transactions/refund, `amount`, read 2026-12-24). It
// does not say how a pending refund counts, so one that is not final or not clear blocks.
//
// Time alone never ends an open part refund: SumUp may not show it
// (refundproof.go). Its answer has to show clearly that nothing went back
// (neverMade, refundnotmade.go).
func (st refundStore) settleOthers(api sumupAPI, merchantCode string, p eventPayload, ref string, amount int64, whole bool) (beside map[string]bool, blocked bool) {
	id, now, booked, decided := p.EventID, p.Now, bookedOn(p, ref), decisions(p.ClosedRefunds)
	parts, err := st.on(ref, id)
	if err != nil {
		return nil, true
	}
	var tx txView
	read := false
	for _, p := range parts {
		l := p.get()
		if l.State != refundSending && l.State != refundFound {
			continue
		}
		if decided[p.rec.ID] == "refunded" { // the till has booked it
			if st.update(p, func(l *legRecord) { l.State = refundDone }) != nil {
				return nil, true
			}
			continue
		}
		if l.State == refundFound && booked < 0 {
			continue // foundUntold looks at these
		}
		if api == nil || merchantCode == "" {
			return nil, true
		}
		if !read {
			tx, read = readTransaction(api, merchantCode, ref), true
			whole = whole && tx.takes(amount)
		}
		if !tx.ok || tx.unclear && whole {
			return nil, true
		}
		if l.State == refundFound {
			if !tx.unclear && booked >= tx.back && tx.back >= l.Amount { // nothing is missing in the till's books
				if st.update(p, func(l *legRecord) { l.State = refundDone }) != nil {
					return nil, true
				}
			}
			continue
		}
		ev, amount, done, pending := st.provenOther(tx, p, ref)
		switch {
		case done:
			state := refundFound
			if !tx.unclear && booked >= tx.back {
				state = refundDone // booked on the till since then
			}
			err = st.update(p, func(l *legRecord) { l.State, l.Ev, l.Amount = state, ev, amount })
		case pending:
			blocked = true
		case whole:
			if beside == nil {
				beside = map[string]bool{}
			}
			beside[p.rec.ID] = true
		case st.neverMade(tx, p, ref, booked, now):
			err = st.update(p, func(l *legRecord) { l.State = refundVoid })
		default:
			blocked = true
		}
		if err != nil {
			return nil, true
		}
	}
	return beside, blocked || st.foundUntold(id, ref)
}

// settleSaleRefunds settles the open refunds of the same sale on payments that
// this refund does not touch (refs are its own). false: one was made or cannot be
// ruled out. SumUp is asked only when there is an open one.
func (st refundStore) settleSaleRefunds(api sumupAPI, merchantCode string, p eventPayload, refs []string) bool {
	others, err := st.saleRefs(p.OriginalSaleID, p.EventID)
	if err != nil {
		return false
	}
	slices.Sort(others)
	for _, ref := range slices.Compact(others) {
		if slices.Contains(refs, ref) || strings.HasPrefix(ref, demoRefPrefix) {
			continue
		}
		if _, blocked := st.settleOthers(api, merchantCode, p, ref, 0, false); blocked {
			logf("sumup: an earlier refund of this sale on %s is not settled on the till; nothing more is sent", maskRef(ref))
			return false
		}
	}
	return true
}

// decisions: what a manager decided, per refund id. Of two decisions about one
// refund the careful one counts.
func decisions(closed []closedRefund) map[string]string {
	out := map[string]string{}
	for _, c := range closed {
		if out[c.RefundID] != "not_refunded" {
			out[c.RefundID] = c.Decision
		}
	}
	return out
}

// foundUntold: SumUp made an older refund and the till was never told, so
// nothing is sent beside it. An event that another refund has claimed is told.
func (st refundStore) foundUntold(id, ref string) bool {
	parts, err := st.on(ref, id)
	if err != nil {
		return true
	}
	told := map[int64]bool{}
	for _, p := range parts {
		if l := p.get(); l.State == refundDone {
			told[l.Ev] = true
		}
	}
	return slices.ContainsFunc(parts, func(p part) bool {
		l := p.get()
		return l.State == refundFound && !told[l.Ev]
	})
}

// alone: this till has no other refund on ref that went through or may have.
func (st refundStore) alone(id, ref string) bool {
	parts, err := st.on(ref, id)
	return err == nil && !slices.ContainsFunc(parts, func(p part) bool { return p.get().State != refundVoid })
}

// openBeside: another refund on ref is open that settleOthers did not allow,
// i.e. it started at the same time as this one.
func (st refundStore) openBeside(id, ref string, beside map[string]bool) bool {
	parts, err := st.on(ref, id)
	if err != nil {
		return true
	}
	for _, p := range parts {
		if p.get().State == refundSending && !beside[p.rec.ID] {
			return true
		}
	}
	return false
}

// provenOther: SumUp shows the refund p. A v1.13.0 record has no time and
// maybe no amount: then it is the only refund there that no other one claims.
func (st refundStore) provenOther(tx txView, p part, ref string) (ev, amount int64, done, pending bool) {
	l := p.get()
	if l.At != 0 {
		ev, done, pending = provenRefund(st, tx, p.rec.ID, ref, l.Amount, l.At)
		return ev, l.Amount, done, pending
	}
	others, err := st.on(ref, p.rec.ID)
	if err != nil {
		return 0, 0, false, false
	}
	claimed := map[int64]bool{}
	for _, o := range others {
		switch s := o.get(); {
		case s.Ev != 0 && (s.Ev < 0) == tx.rows:
			claimed[s.Ev] = true
		case s.State != refundVoid:
			return 0, 0, false, tx.unclear
		}
	}
	n := 0
	for _, e := range tx.refunds {
		if e.ev != 0 && claimed[e.ev] || l.Amount != 0 && e.minor != 0 && e.minor != l.Amount {
			continue
		}
		if !e.clear() {
			return 0, 0, false, true
		}
		n++
		ev, amount = e.ev, e.minor
	}
	return ev, amount, n == 1, false
}

// voidBeside ends the open refunds that a refund of the whole payment passed:
// SumUp took the whole refund, so none of them went through.
func (st refundStore) voidBeside(ref, id string) {
	parts, _ := st.on(ref, id)
	for _, p := range parts {
		if p.get().State == refundSending {
			st.update(p, func(l *legRecord) { l.State = refundVoid })
		}
	}
}

// sendOnce sends one refund of this till: SumUp answers, the record is stored
// and read back, no other refund of the payment started meanwhile. mark stores
// the state of this refund; "" = nothing was sent.
func (st refundStore) sendOnce(api sumupAPI, merchantCode, id, ref string, amount int64, beside map[string]bool, mark func(state string) error, unchanged func() bool, now int64) (done, tooLarge bool, reason string) {
	if !sumupAnswers(api, transactionPath(merchantCode, ref)) {
		return false, false, declineRefundNotSent
	}
	release, held := st.claim(id, now) // refundclaim.go: before the re-read
	if held != "" {
		return false, false, held
	}
	defer release()
	if !unchanged() { // the same refund id ran meanwhile (review of PR 36): never a second request
		return false, false, declineRefundUnknown
	}
	if err := mark(refundSending); err != nil {
		mark("")
		return false, false, declineRefundNotSent
	}
	if st.openBeside(id, ref, beside) {
		mark("")
		return false, false, declineRefundNotSent
	}
	r := sendRefund(api, merchantCode, ref, amount)
	switch {
	case r.done:
		mark(refundDone)
		if len(beside) > 0 {
			st.voidBeside(ref, id)
		}
		return true, false, ""
	case r.reason == declineRefundUnknown:
		return false, false, r.reason
	}
	mark("") // a definite refusal of this refund; an open one keeps its own record
	return false, r.tooLarge, r.reason
}
