package main

// The Solo flow with the capabilities preview on (darkgate.go): how long the
// call may run, the cashier's Cancel, and the proof of an end without a
// payment. With the preview off nothing here is used.

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	minDeclaredWait = 60 * time.Second // shorter: the till's plain 30 s gate plan
	maxDeclaredWait = 5 * time.Minute  // the till's own upper bound; more is not believed
	slowPollAfter   = 15 * time.Second
	slowPoll        = 2 * time.Second
	checkoutEvery   = 5 * time.Second // Get checkout is read this often while no transaction shows
	// endProof: how long an end must stand before it is believed. In the
	// sandbox (2026-11-17) the lookup answered 404 for about 40 s before a
	// refused payment showed: one measurement, no promise.
	endProof     = 60 * time.Second
	endReads     = endProof + 10*time.Second // look this long for the end of a stopped payment
	offlineReads = 30 * time.Second          // the same when SumUp did not answer at all
	cancelMaxAge = maxDeclaredWait           // an older Cancel belongs to an earlier try
	tipCardTime  = 45 * time.Second          // time to present the card after the tip screen
)

// budget is the time plan of one authorize call, from the plugin's start.
type budget struct {
	poll time.Duration // follow the payment until here, then stop the reader
	hard time.Duration // no call starts at or after this
}

// budgetFor: wait is authorize_wait_seconds as the till sent it (0 = an older
// till: 30 s). The customer gets 120 s first; what is left goes to the terminate
// and the reads that prove an end (endReads), 25 to 70 s. A call that starts
// just before hard still has 15 s until the 5 s margin the till's contract asks
// for (reference/payment-provider-contract.md in ut-docs).
func budgetFor(wait time.Duration) budget {
	if wait < minDeclaredWait {
		return budget{poll: pollBudget, hard: hardDeadline}
	}
	if wait > maxDeclaredWait {
		wait = maxDeclaredWait
	}
	return budget{poll: max(min(wait-45*time.Second, 2*time.Minute), wait-20*time.Second-endReads), hard: wait - 20*time.Second}
}

func (c *readerCharger) plan() budget {
	if !c.caps {
		return budgetFor(0)
	}
	return budgetFor(c.wait)
}

// interval is the pause between two looks.
func (c *readerCharger) interval() time.Duration {
	if c.plan().poll > pollBudget && c.elapsed() >= slowPollAfter {
		return slowPoll
	}
	return pollInterval
}

// tipFits: the reader may show the tip screen for tipTimeout seconds and the
// customer can still pay before we stop the reader.
func (c *readerCharger) tipFits() bool {
	return !c.caps || c.elapsed()+time.Duration(c.tipTimeout)*time.Second+tipCardTime <= c.plan().poll
}

// ---- the cashier's Cancel ----

// cancelKey holds the ONE authorize request id the cashier asked to cancel and
// when ("id@unix"); cancelNone (no request id is "-") clears it. The Cancel can
// come before the authorize call runs (the till queues plugin calls), so run
// honours a marker it finds and clears it when the try is over.
const (
	cancelKey  = "cancel_req"
	cancelNone = "-"
)

func markCancel(kv kvStore, id string, at int64) {
	putCancel(kv, fmt.Sprintf("%s@%d", id, at))
}

func putCancel(kv kvStore, v string) {
	if err := kv.put(cancelKey, []byte(v)); err != nil {
		logf("sumup: could not store the cancel request: %v", err)
	}
}

// cancelledAt: did the cashier ask to cancel id, and when (unix seconds).
func cancelledAt(kv kvStore, id string) (at int64, asked bool) {
	return idAt(kv.get(cancelKey), id)
}

// idAt reads "id@unix"; asked = it names id.
func idAt(v, id string) (at int64, asked bool) {
	i := strings.LastIndex(v, "@")
	if i < 0 || id == "" || v[:i] != id {
		return 0, false
	}
	at, _ = strconv.ParseInt(v[i+1:], 10, 64)
	return at, true
}

func cancelAsked(kv kvStore, id string) bool {
	_, asked := cancelledAt(kv, id)
	return asked
}

// clearCancel forgets a Cancel of this payment that is used up or too old.
func (c *readerCharger) clearCancel() {
	if c.caps && cancelAsked(c.kv, c.requestID) {
		putCancel(c.kv, cancelNone)
	}
}

// cancelHook leaves the mark for the authorize call that runs, or is about to:
// that call stops the reader (one sender, so a late terminate can never hit the
// next payment) and gives the verdict. A payment without a running call is
// stopLeftover's (leftover.go). false = not taken, and the till tells the
// cashier so: the preview is off, or a SumUp Go reader, for which SumUp
// documents no way to stop a payment.
func cancelHook(on bool, readerKind string, kv kvStore, p eventPayload) bool {
	id := strings.TrimSpace(p.AuthorizeRequestID)
	if !on || readerKind == "go" || id == "" {
		return false
	}
	markCancel(kv, id, p.Now)
	return true
}

// ---- the end of a checkout ----

// What "Get a Reader Checkout" (GET .../readers/{id}/checkout/{checkout_id},
// developer.sumup.com/api/readers/get-checkout) says about an end without a
// payment, besides FAILED and CANCELLED.
const (
	checkoutUnread = ""     // no usable answer
	checkoutOpen   = "OPEN" // not over, or its payment_status does not say "no payment"
	checkoutGone   = "GONE" // SumUp does not know it, or we have no id
)

// checkoutStatus: FAILED or CANCELLED only when status and payment_status both
// say so. Any other payment_status (paid, pending, a word we do not know, or
// null: "no payment status is available") is OPEN, however long it lasts: a
// payment may still show. payment_failure_reason is free text and is not read.
func (c *readerCharger) checkoutStatus(rec *attemptEntry) string {
	if rec.Checkout == "" {
		return checkoutGone
	}
	if !c.canCall() {
		return checkoutUnread
	}
	body, code, ok := c.api.call("GET", c.readerPath("checkout/"+url.PathEscape(rec.Checkout)), nil)
	switch {
	case ok && code == 404:
		return checkoutGone
	case !ok || code < 200 || code >= 300:
		return checkoutUnread
	}
	var r struct {
		Data struct {
			Status  string `json:"status"`
			Payment string `json:"payment_status"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &r) != nil || r.Data.Status == "" {
		return checkoutUnread
	}
	status := strings.ToUpper(r.Data.Status)
	if status != "FAILED" && status != "CANCELLED" {
		return checkoutOpen
	}
	switch strings.ToUpper(r.Data.Payment) {
	case "FAILED", "CANCELLED":
		return status
	}
	return checkoutOpen
}

// seenOver notes on the record when the checkout was first seen over, and
// tells whether that was endProof ago. The record stays, so the count goes on
// at the next Pay. The outcome lookup (readOnly) keeps its own note (status.go).
func (c *readerCharger) seenOver(rec *attemptEntry) bool {
	now := c.clk.now().Unix()
	if c.readOnly && rec.Ended == 0 {
		rec.Ended = overSince(c.kv, rec.Ref, now)
	}
	if rec.Ended == 0 || rec.Ended > now {
		c.setEnded(rec, now)
	}
	return time.Duration(now-rec.Ended)*time.Second >= endProof
}

func (c *readerCharger) setEnded(rec *attemptEntry, at int64) {
	if rec.Ended = at; !c.readOnly {
		putAttempt(c.kv, *rec)
	}
}

// checkoutEnd returns a final transaction only for an end WITHOUT a payment:
// SumUp says that the checkout is over, still says so endProof after we first
// saw it, and one more look shows no transaction (a payment found there wins).
// Everything else is nil: not known.
func (c *readerCharger) checkoutEnd(rec *attemptEntry) *transactionPollEntry {
	if !c.caps {
		return nil
	}
	status := c.checkoutStatus(rec)
	switch status {
	case checkoutOpen:
		if rec.Ended != 0 {
			c.setEnded(rec, 0)
		}
		if c.readOnly {
			forgetOver(c.kv, rec.Ref)
		}
		return nil
	case checkoutGone, checkoutUnread:
		return nil
	}
	if !c.seenOver(rec) || !c.canCall() {
		return nil
	}
	t, ok := c.lookup(rec.Ref)
	switch {
	case !ok:
		return nil
	case t == nil:
		return &transactionPollEntry{Status: status}
	case t.Status == "SUCCESSFUL" || isFailed(t):
		return t
	}
	return nil
}

// goneAndIdle is the way out when SumUp has no checkout to ask about (its id
// was never seen): the reader could not start it any more (settleWindow) and
// is idle, and both were so endProof ago already. The caller has just looked
// for the transaction.
func (c *readerCharger) goneAndIdle(rec *attemptEntry) bool {
	if rec.At <= 0 || c.clk.now().Sub(time.Unix(rec.At, 0)) < settleWindow {
		return false
	}
	return c.checkoutStatus(rec) == checkoutGone && c.canCall() && c.readerIdle() && c.seenOver(rec)
}

// settleCaps settles the earlier checkout of this basket with the preview on.
// It reports what happened and never starts a payment: only the next Pay does
// (the till's contract for a retry after outcome_unknown).
func (c *readerCharger) settleCaps(rec attemptEntry) readerOutcome {
	if rec.Reader != "" && rec.Reader != c.readerID {
		on := *c // the cashier picked another reader since
		on.readerID = rec.Reader
		c = &on
	}
	t, ok := c.lookup(rec.Ref)
	if !ok {
		return refusedReader("outcome_unknown")
	}
	if t == nil {
		if t = c.checkoutEnd(&rec); t == nil && c.goneAndIdle(&rec) {
			return c.inferredEnd(rec)
		}
	}
	if t == nil || t.Status != "SUCCESSFUL" && !isFailed(t) {
		if rec.Ended == 0 && c.canCall() { // over = nothing to stop; another sale may be on that reader
			c.api.call("POST", c.readerPath("terminate"), nil)
		}
		if t = c.awaitTransaction(&rec, c.elapsed()+endReads); t == nil && c.canCall() && c.goneAndIdle(&rec) {
			return c.inferredEnd(rec)
		}
	}
	switch {
	case t != nil && t.Status == "SUCCESSFUL":
		return paidReader(t)
	case isFailed(t):
		return c.proven(c.endCode(t))
	}
	return refusedReader("outcome_unknown")
}

// canCall: nothing starts so late that the till may stop us before the answer.
func (c *readerCharger) canCall() bool { return c.elapsed()+pollInterval < c.plan().hard }

// endCode is the decline code of a payment that ended without a charge.
// SumUp does not say why (a refused card and a cancel on the reader are both
// FAILED, sandbox 2026-11-17), so a failure is never called a refused card.
func (c *readerCharger) endCode(t *transactionPollEntry) string {
	switch {
	case !c.caps:
		return strings.ToLower(t.Status)
	case t.Status == "CANCELLED":
		return "cancelled"
	}
	return "payment_failed"
}

// ended reports an end without a payment. With the preview on the attempt is
// closed: the till was told, so the next Pay is a new payment.
func (c *readerCharger) ended(reason string) readerOutcome {
	if c.caps {
		putAttempt(c.kv, attemptEntry{ID: c.requestID})
	}
	return refusedReader(reason)
}

// proven: SumUp showed this try FAILED or CANCELLED (not_charged, sale.go).
func (c *readerCharger) proven(reason string) readerOutcome {
	out := c.ended(reason)
	out.notCharged = true
	return out
}

// inferredEnd: no checkout to ask about, the reader idle for a minute. That is
// no proof (sale.go): the try is closed as unproven, so the next Pay may start
// afresh, but no try of this id says a verdict until SumUp shows this one.
func (c *readerCharger) inferredEnd(rec attemptEntry) readerOutcome {
	inferred(c.kv, rec, attemptEntry{ID: c.requestID}) // not written: the try stays open, as unknown
	logf("sumup: the earlier try shows no payment and the reader is idle; not proven, so outcome_unknown")
	return refusedReader("outcome_unknown")
}
