package main

// closed_refunds, "not_refunded" (ut-docs reference/payment-provider-contract.md):
// a manager says that an unknown refund was not made. SumUp is asked first, on
// every call that carries it, and before anything is sent. The new refund is sent
// only when SumUp shows that the old one was not made and is not pending,
// whatever the two amounts are.

import (
	"slices"
	"strings"
)

// closedNotMade: SumUp shows that none of the refunds closed as "not refunded"
// was made; those are void now. refs are the payments of this sale.
func (st refundStore) closedNotMade(api sumupAPI, merchantCode string, p eventPayload, refs []string) bool {
	asked := map[string]bool{p.EventID: true} // never about the running refund
	for _, c := range p.ClosedRefunds {
		if c.Decision != "not_refunded" || c.RefundID == "" || asked[c.RefundID] {
			continue
		}
		asked[c.RefundID] = true
		if !st.notMade(api, merchantCode, p, c.RefundID, refs) {
			logf("sumup: SumUp does not show that the refund closed as not refunded was not made; nothing is sent")
			return false
		}
	}
	return true
}

func (st refundStore) notMade(api sumupAPI, merchantCode string, p eventPayload, id string, refs []string) bool {
	rec, found, err := st.byID(id)
	if err != nil {
		return false
	}
	var parts []part // of the old refund; none without a record of it: then every payment of the sale is read
	if found {
		refs = nil
		for i := range max(1, len(rec.Legs)) {
			q := part{rec: rec, leg: i}
			if len(rec.Legs) == 0 {
				q.leg = -1
			}
			parts = append(parts, q)
			refs = append(refs, q.get().Ref)
		}
	}
	slices.Sort(refs)
	for _, ref := range slices.Compact(refs) {
		if ref == "" || strings.HasPrefix(ref, demoRefPrefix) {
			continue
		}
		if api == nil || merchantCode == "" {
			return false
		}
		tx := readTransaction(api, merchantCode, ref)
		if !tx.ok || tx.unclear || !tx.backKnown || !st.explained(tx, ref, id, bookedOn(p, ref)) {
			return false
		}
		for _, q := range parts {
			l := q.get()
			if l.Ref != ref || l.State != refundSending && l.State != refundFound {
				continue
			}
			if st.onItsWay(q, p.Now, refundEventAfter) {
				return false // just sent: SumUp may show it a little later
			}
			if l.State == refundFound && tx.back < l.Amount {
				return false // SumUp did show it: what it leaves out now proves nothing
			}
		}
	}
	for _, q := range parts {
		if s := q.get().State; s != refundSending && s != refundFound {
			continue
		}
		if st.update(q, func(l *legRecord) { l.State = refundVoid }) != nil {
			return false
		}
	}
	return true
}

// openWait: without a manager's decision an open refund that SumUp clearly does
// not show blocks this long (seconds; as in the Stripe plugin).
const openWait = 600

// onItsWay: the part was sent less than wait seconds ago, so SumUp may show it
// later. A time in the future (the till's clock was ahead then) becomes now: it
// blocks for one wait, not until the clock gets there. No time (a record from
// before v1.14.0): long ago.
func (st refundStore) onItsWay(q part, now, wait int64) bool {
	l := q.get()
	if l.At > now {
		logf("sumup: an open refund has a time in the future; it counts from now")
		_ = st.update(q, func(l *legRecord) { l.At = now })
		return true
	}
	return now-l.At < wait
}

// neverMade: SumUp clearly shows, openWait after the request, that the open part
// q was not made: the payment could be read with all of its rows, nothing is
// pending or incomplete, SumUp says the refunded total, and none of it is
// unexplained. "Not shown" alone proves nothing.
func (st refundStore) neverMade(tx txView, q part, ref string, booked, now int64) bool {
	if tx.ok && !tx.backKnown {
		logf("sumup: SumUp does not say how much of %s was given back; an open refund there cannot be ruled out", maskRef(ref))
	}
	return tx.ok && !tx.unclear && tx.backKnown && st.explained(tx, ref, q.rec.ID, booked) && !st.onItsWay(q, now, openWait)
}

// explained: all the money that SumUp shows as given back is booked on the till
// or belongs to a refund other than id that this till has made. Money that is
// not explained counts as refund id's, whatever its amount.
func (st refundStore) explained(tx txView, ref, id string, booked int64) bool {
	parts, err := st.on(ref, id)
	if err != nil {
		return false
	}
	ours := int64(0)
	for _, p := range parts {
		if l := p.get(); l.State == refundDone || l.State == refundTaken {
			ours += l.Amount
		}
	}
	return tx.ok && tx.back <= max(booked, ours)
}

// bookedOn is what the till says it has booked as refunded on ref; -1 = it does
// not say.
func bookedOn(p eventPayload, ref string) int64 {
	for _, o := range p.OriginalPayments {
		if o.TransactionRef == ref && o.RefundedAmount != nil && !p.Reversal {
			return *o.RefundedAmount
		}
	}
	return -1
}
