package main

// The Solo flow with the capabilities preview on (darkgate.go): how long the
// call may run, the cashier's Cancel, and the proof of an end without a
// payment. With the preview off nothing here is used.

import (
	"encoding/json"
	"net/url"
	"strings"
	"time"
)

const (
	minDeclaredWait = 60 * time.Second // shorter: the till's plain 30 s gate plan
	maxDeclaredWait = 5 * time.Minute  // the till's own upper bound; more is not believed
	slowPollAfter   = 15 * time.Second
	slowPoll        = 2 * time.Second
	checkoutEvery   = 5 * time.Second  // Get checkout is read this often while no transaction shows
	cancelReads     = 30 * time.Second // after the cashier's Cancel: look this long for the end
	tipCardTime     = 45 * time.Second // time to present the card after the tip screen
)

// budget is the time plan of one authorize call, from the plugin's start.
type budget struct {
	poll time.Duration // follow the payment until here, then stop the reader
	hard time.Duration // no call starts at or after this
}

// budgetFor: wait is authorize_wait_seconds as the till sent it (0 = an older
// till: 30 s). After poll come the terminate and 25 s of reads; a call that
// starts just before hard still has 15 s until the 5 s margin the till's
// contract asks for (reference/payment-provider-contract.md in ut-docs).
func budgetFor(wait time.Duration) budget {
	if wait < minDeclaredWait {
		return budget{poll: pollBudget, hard: hardDeadline}
	}
	if wait > maxDeclaredWait {
		wait = maxDeclaredWait
	}
	return budget{poll: wait - 45*time.Second, hard: wait - 20*time.Second}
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

// cancelKey holds the ONE authorize request id the cashier asked to cancel;
// cancelNone (no request id is "-") clears it.
const (
	cancelKey  = "cancel_req"
	cancelNone = "-"
)

func markCancel(kv kvStore, id string) {
	if err := kv.put(cancelKey, []byte(id)); err != nil {
		logf("sumup: could not store the cancel request: %v", err)
	}
}

func cancelAsked(kv kvStore, id string) bool { return id != "" && kv.get(cancelKey) == id }

// cancelHook is payment.sumup.cancel. It only leaves a marker: the authorize
// call that is still running stops the reader (one sender, so a late terminate
// can never hit the next payment) and gives the verdict. false = not taken,
// and the till tells the cashier so: the preview is off, or a SumUp Go reader,
// for which SumUp documents no way to stop a payment.
func cancelHook(on bool, readerKind string, kv kvStore, p eventPayload) bool {
	id := strings.TrimSpace(p.AuthorizeRequestID)
	if !on || readerKind == "go" || id == "" {
		return false
	}
	markCancel(kv, id)
	return true
}

// ---- the end of a checkout ----

// checkoutEnd reads "Get a Reader Checkout" (GET .../readers/{id}/checkout/
// {checkout_id}, developer.sumup.com/api/readers/get-checkout): status
// pending, successful, failed or cancelled. It returns a final transaction
// only for an end WITHOUT a payment, after one more look at the transactions
// (a payment found there wins). Everything else is nil: not known.
// payment_failure_reason is free text and is not read.
func (c *readerCharger) checkoutEnd(ref, checkoutID string) *transactionPollEntry {
	if !c.caps || checkoutID == "" || !c.canCall() {
		return nil
	}
	body, code, ok := c.api.call("GET", c.readerPath("checkout/"+url.PathEscape(checkoutID)), nil)
	if !ok || code < 200 || code >= 300 {
		return nil
	}
	var r struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &r)
	status := strings.ToUpper(r.Data.Status)
	if status != "FAILED" && status != "CANCELLED" || !c.canCall() {
		return nil
	}
	t, ok := c.lookup(ref)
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
