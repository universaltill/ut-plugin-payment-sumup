package main

// SumUp Go reader checkout (ut-docs#8557): POST /v0/merchants/{m}/readers/{id}/
// go-checkout. See gocheckout_test.go for the documented contract and the [unverified]
// list. A 200 only means that SumUp accepted the payment; it then runs on. The
// page "SumUp Go" (developer.sumup.com/terminal-payments/cloud-api/go, read
// 2026-12-24) says to poll the transaction about every 2 seconds until it is
// SUCCESSFUL, FAILED or CANCELLED, and that a 404 means "not yet". SumUp
// documents no way to stop a Go payment, so there is no Cancel and an
// unfinished one is outcome_unknown. Chosen with `reader_kind` "go" in the payload or the
// `sumup_reader_kind` setting; Solo stays the default.
//
// Idempotency: client_transaction_id is "utgo-<request id>[-N]". SumUp returns
// the ORIGINAL result for a repeated id, so a re-tap first reads the earlier
// try back (paid -> approve, never a second charge); only after a FAILED try
// does the next one use a new id (-2, -3 ...).

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	goPrefix       = "utgo-"
	goPollInterval = 2 * time.Second
)

func goClientID(requestID string, seq int, nowUnix int64) string {
	var b strings.Builder
	for _, r := range requestID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	id := b.String()
	if id == "" {
		id = fmt.Sprintf("t%d", nowUnix)
	}
	if len(id) > 48 {
		id = id[:48]
	}
	if seq > 1 {
		id += fmt.Sprintf("-%d", seq)
	}
	return goPrefix + id
}

type goCharge struct {
	api          sumupAPI
	clk          clock
	kv           kvStore
	affiliateKey string
	appID        string
	merchantCode string
	currency     string
	readerID     string
	requestID    string
	amount       int64
	start        time.Time
	wait         time.Duration // the till's authorize_wait_seconds; 0 = not sent
	tip          int64         // the till's own tip, already part of amount
}

func (c *goCharge) elapsed() time.Duration { return c.clk.now().Sub(c.start) }

// inBudget: no SumUp call starts at or after the plan's hard end (readerwait.go;
// the till stops the call soon after). A spent budget reads as "not known".
func (c *goCharge) inBudget() bool { return c.elapsed() < budgetFor(c.wait).hard }

func (c *goCharge) lookupBy(param, value string) (*transactionPollEntry, bool) {
	if !c.inBudget() {
		return nil, false
	}
	path := fmt.Sprintf("/v2.1/merchants/%s/transactions?%s=%s", url.PathEscape(c.merchantCode), param, url.QueryEscape(value))
	body, code, ok := c.api.call("GET", path, nil)
	switch {
	case !ok:
		return nil, false
	case code == 404:
		return nil, true
	case code < 200 || code >= 300:
		return nil, false
	}
	return firstTransaction(body), true
}

// verdict is the end of the try with number seq, or done=false while it has
// none. An end without a payment closes the attempt and keeps its number: the
// till was told, so the next Pay is a new payment and needs a new id (SumUp
// answers a repeated id with the ORIGINAL result).
func (c *goCharge) verdict(t *transactionPollEntry, seq int) (out readerOutcome, done bool) {
	switch {
	case t == nil:
		return readerOutcome{}, false
	case t.Status == "SUCCESSFUL":
		out = paidReader(t)
		out.tip = max(out.tip-c.tip, 0) // the till adds what we report on top
		return out, true
	case t.Status == "CANCELLED":
		out = refusedReader("cancelled")
	case t.Status == "FAILED":
		out = refusedReader("payment_failed")
	default:
		return readerOutcome{}, false
	}
	out.notCharged = true // SumUp shows this try over without money (sale.go)
	putAttempt(c.kv, attemptEntry{ID: c.requestID, Seq: seq})
	return out, true
}

// follow polls the transaction until it is final or until comes.
func (c *goCharge) follow(clientID, txnCode string, seq int, until time.Duration) readerOutcome {
	for {
		t, ok := (*transactionPollEntry)(nil), false
		if txnCode != "" {
			t, ok = c.lookupBy("transaction_code", txnCode)
		}
		if !ok || t == nil {
			t, _ = c.lookupBy("client_transaction_id", clientID)
		}
		if out, done := c.verdict(t, seq); done {
			return out
		}
		if c.elapsed()+goPollInterval >= min(until, budgetFor(c.wait).hard) {
			return refusedReader("outcome_unknown")
		}
		c.clk.sleep(goPollInterval)
	}
}

func (c *goCharge) run() readerOutcome {
	if t := recheckUnproven(c.kv, c.requestID, c.inBudget, func(ref string) (*transactionPollEntry, bool) {
		if strings.HasPrefix(ref, foreignPrefix) {
			return c.lookupBy("foreign_transaction_id", ref)
		}
		return c.lookupBy("client_transaction_id", ref)
	}); t != nil {
		out := paidReader(t)
		out.tip = max(out.tip-c.tip, 0)
		markPaid(c.kv, c.requestID)
		return out
	}
	return finishSale(c.kv, c.requestID, c.try())
}

func (c *goCharge) try() readerOutcome {
	now := c.clk.now()
	rec, found := findAttempt(c.kv, c.requestID)
	seq := 1
	if found {
		seq = rec.Seq + 1 // the earlier try of this basket is over
	}
	if found && rec.Ref != "" && !strings.HasPrefix(rec.Ref, goPrefix) {
		// A Solo checkout for this tender is on record (the reader kind
		// changed between taps): it may have been paid. Never overwrite it
		// or charge again; the Solo flow settles it on a re-tap.
		logf("sumup: a Solo checkout is on record for this tender; not starting a Go charge")
		return refusedReader("outcome_unknown")
	}
	if found && rec.Ref != "" {
		seq = rec.Seq
		if seq < 1 {
			seq = 1
		}
		t, ok := c.lookupBy("client_transaction_id", rec.Ref)
		if !ok {
			return refusedReader("outcome_unknown")
		}
		if out, done := c.verdict(t, seq); done {
			return out // paid, or its end: only the next Pay starts another payment
		} else if t != nil || now.Sub(time.Unix(rec.At, 0)) < settleWindow {
			return refusedReader("outcome_unknown") // pending, or too early to say it never started
		}
		if !inferred(c.kv, rec, rec) { // only the inference says it never started (sale.go)
			return refusedReader("outcome_unknown")
		}
	}
	// An earlier try may still be open here: it does not show and we send the
	// same id again. Nothing below settles it, so no refusal may close it.
	resend := found && rec.Ref != ""
	if c.affiliateKey == "" {
		return refusedReader(earlySaleCode(c.kv, c.requestID, "no_affiliate_key"))
	}
	if !c.inBudget() {
		return refusedReader("outcome_unknown")
	}
	if !sumupAnswers(c.api, readerStatusPath(c.merchantCode, c.readerID)) {
		return refusedReader(earlySaleCode(c.kv, c.requestID, "network_error")) // offline, and nothing was sent (declinecodes.go)
	}
	clientID := goClientID(c.requestID, seq, now.Unix())
	if putAttempt(c.kv, attemptEntry{ID: c.requestID, Ref: clientID, Seq: seq, At: now.Unix()}) != nil {
		return refusedReader(earlySaleCode(c.kv, c.requestID, declineNotRecorded))
	}

	appID := c.appID
	if appID == "" {
		appID = defaultAppID
	}
	cur := strings.ToUpper(c.currency)
	req := map[string]any{
		"client_transaction_id": clientID,
		"total_amount":          map[string]any{"currency": cur, "value": c.amount},
		"affiliate":             map[string]any{"app_id": appID, "key": c.affiliateKey},
	}
	if c.tip > 0 && c.tip < c.amount {
		req["tip_amount"] = c.tip // minor units, inside total_amount; a plain integer (developer.sumup.com/terminal-payments/cloud-api/go)
	}
	reqBody, _ := json.Marshal(req)
	path := fmt.Sprintf("/v0/merchants/%s/readers/%s/go-checkout", url.PathEscape(c.merchantCode), c.readerID)
	if !c.inBudget() {
		return refusedReader("outcome_unknown")
	}
	body, status, ok := c.api.call("POST", path, reqBody)
	if !ok || status < 400 && (status < 200 || status >= 300) || status >= 500 {
		// May have been charged (lost reply, 5xx, or a non-4xx non-2xx such as
		// a 3xx, as the Solo flow treats it, ut-docs#6987): read it back by our
		// own id; nothing found = unknown. The attempt stays for the re-tap.
		return c.follow(clientID, "", seq, c.elapsed()+hardDeadline)
	}
	if status >= 400 && status < 500 {
		// A definite refusal: main's fixed slugs (readerdecline.go), which the
		// till already maps to cashier text; SumUp's text is never passed on.
		code, sumupType := readerStartDecline(status, body)
		logReaderRefusal(status, code, sumupType)
		if resend {
			return refusedReader("outcome_unknown") // refused now; the first start stays open
		}
		putAttempt(c.kv, attemptEntry{ID: c.requestID, Seq: seq - 1})
		return refusedReader(code)
	}
	var reply struct {
		Data struct {
			TransactionCode string `json:"transaction_code"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &reply)
	return c.follow(clientID, reply.Data.TransactionCode, seq, budgetFor(c.wait).hard)
}

// chooseReaderKind: the till's per-call reader_kind ("go" or "solo") wins; a
// missing or unknown one falls back to the `sumup_reader_kind` setting; the
// default is Solo (today's behaviour).
func chooseReaderKind(payloadKind, settingKind string) string {
	for _, k := range []string{payloadKind, settingKind} {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "go":
			return "go"
		case "solo":
			return "solo"
		}
	}
	return "solo"
}
