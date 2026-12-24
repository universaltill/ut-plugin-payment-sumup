package main

// Refunds of the same payment and one that is open: the till marked it as
// handled, or a plugin before v1.14.0 told the till "declined". First the open
// one is settled from SumUp. While it stays in doubt nothing is sent and the new
// refund is answered refund_not_sent, so the sale stays usable; the open refund's
// own id is still unknown (safeRefundCode).

// settleOthers settles the other open refunds on ref. blocked: one stays in
// doubt. whole: this refund gives back all that the payment took (txView.takes). It may be
// sent beside an open one, since SumUp refuses more than what is left: "It must
// be greater than zero and cannot exceed the amount eligible for a refund"
// (developer.sumup.com/api/transactions/refund, `amount`, read 2026-12-24). It
// does not say how a pending refund counts, so one that is not final or not clear blocks.
//
// Time never ends an open part refund: SumUp may not show it (refundproof.go).
func (st refundStore) settleOthers(api sumupAPI, merchantCode, id, ref string, amount int64, whole bool) (beside map[string]bool, blocked bool) {
	parts, err := st.on(ref, id)
	if err != nil {
		return nil, true
	}
	var tx txView
	read := false
	for _, p := range parts {
		l := p.get()
		if l.State != refundSending {
			continue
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
		ev, amount, done, pending := st.provenOther(tx, p, ref)
		switch {
		case done:
			err = st.update(p, func(l *legRecord) { l.State, l.Ev, l.Amount = refundFound, ev, amount })
		case pending:
			blocked = true
		case whole:
			if beside == nil {
				beside = map[string]bool{}
			}
			beside[p.rec.ID] = true
		default:
			blocked = true
		}
		if err != nil {
			return nil, true
		}
	}
	return beside, blocked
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

// adopt: SumUp made a refund of exactly this amount on ref that the till never
// recorded (refundFound). This refund is that one: nothing is sent, and the
// till's refunds add up to SumUp's again. record saves it as this refund's.
func (st refundStore) adopt(id, ref string, amount int64, record func(ev int64) error) (bool, error) {
	parts, err := st.on(ref, id)
	if err != nil {
		return false, err
	}
	used := map[int64]bool{}
	for _, p := range parts {
		if l := p.get(); l.State == refundDone {
			used[l.Ev] = true
		}
	}
	for _, p := range parts {
		l := p.get()
		if l.State != refundFound || l.Amount != amount || used[l.Ev] {
			continue
		}
		if err := record(l.Ev); err != nil {
			return false, err
		}
		logf("sumup: refund of %d on %s was already made by SumUp; recorded, nothing sent", amount, maskRef(ref))
		return true, st.update(p, func(l *legRecord) { l.State = refundTaken })
	}
	return false, nil
}

// closeBeside ends the open refunds that a refund of the whole payment passed.
// sent: SumUp took the whole refund, so none of them went through. Otherwise
// nothing was left: the open one of the same amount was it.
func (st refundStore) closeBeside(ref, id string, amount int64, sent bool) bool {
	parts, err := st.on(ref, id)
	if err != nil {
		return false
	}
	for _, p := range parts {
		l := p.get()
		if l.State != refundSending {
			continue
		}
		if sent {
			st.update(p, func(l *legRecord) { l.State = refundVoid })
		} else if l.Amount == amount || l.Amount == 0 {
			return st.update(p, func(l *legRecord) { l.State = refundTaken }) == nil
		}
	}
	return sent
}

// sendOnce sends one refund of this till: SumUp answers, the record is stored
// and read back, no other refund of the payment started meanwhile. mark stores
// the state of this refund; "" = nothing was sent.
func (st refundStore) sendOnce(api sumupAPI, merchantCode, id, ref string, amount int64, beside map[string]bool, mark func(state string) error) (done, tooLarge bool, reason string) {
	if !sumupAnswers(api, transactionPath(merchantCode, ref)) {
		return false, false, declineRefundNotSent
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
			st.closeBeside(ref, id, amount, true)
		}
		return true, false, ""
	case r.reason == declineRefundUnknown:
		return false, false, r.reason
	case r.nothingLeft && len(beside) > 0 && st.closeBeside(ref, id, amount, false):
		mark(refundDone)
		return true, false, ""
	}
	mark("") // a definite refusal of this refund; an open one keeps its own record
	return false, r.tooLarge, r.reason
}
