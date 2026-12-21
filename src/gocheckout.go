package main

// SumUp Go reader checkout (ut-docs#8557): POST /v0/merchants/{m}/readers/{id}/
// go-checkout. See gocheckout_test.go for the documented contract and the [unverified]
// list. The flow is synchronous on SumUp's side (200 carries the transaction
// code), but a 200 alone is never an approval: the transaction is read back
// and must be SUCCESSFUL. Chosen with `reader_kind` "go" in the payload or the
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

const goPrefix = "utgo-"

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
}

// inBudget: no SumUp call starts at or after hardDeadline (reader.go; the
// host's payment gate is 30 s). A spent budget reads as "not known".
func (c *goCharge) inBudget() bool { return c.clk.now().Sub(c.start) < hardDeadline }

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

func (c *goCharge) verdict(t *transactionPollEntry) (readerOutcome, bool) {
	switch {
	case t == nil:
		return readerOutcome{}, false
	case t.Status == "SUCCESSFUL":
		return paidReader(t), true
	case isFailed(t):
		return refusedReader(strings.ToLower(t.Status)), true
	}
	return readerOutcome{}, false
}

func (c *goCharge) run() readerOutcome {
	if c.affiliateKey == "" {
		return refusedReader("no_affiliate_key")
	}
	now := c.clk.now()
	seq := 1
	rec, found := findAttempt(c.kv, c.requestID)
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
		if out, done := c.verdict(t); done {
			if out.approved {
				return out
			}
			seq++ // the earlier try failed: a fresh id, SumUp would replay the failure
		} else if t != nil || now.Sub(time.Unix(rec.At, 0)) < settleWindow {
			return refusedReader("outcome_unknown") // pending, or too early to say it never started
		}
	}
	clientID := goClientID(c.requestID, seq, now.Unix())
	putAttempt(c.kv, attemptEntry{ID: c.requestID, Ref: clientID, Seq: seq, At: now.Unix()})

	appID := c.appID
	if appID == "" {
		appID = defaultAppID
	}
	reqBody, _ := json.Marshal(map[string]any{
		"client_transaction_id": clientID,
		"total_amount":          map[string]any{"currency": strings.ToUpper(c.currency), "value": c.amount},
		"affiliate":             map[string]any{"app_id": appID, "key": c.affiliateKey},
	})
	path := fmt.Sprintf("/v0/merchants/%s/readers/%s/go-checkout", url.PathEscape(c.merchantCode), c.readerID)
	if !c.inBudget() {
		return refusedReader("outcome_unknown")
	}
	body, status, ok := c.api.call("POST", path, reqBody)
	if !ok || status < 400 && (status < 200 || status >= 300) || status >= 500 {
		// May have been charged (lost reply, 5xx, or a non-4xx non-2xx such as
		// a 3xx, as the Solo flow treats it, ut-docs#6987): read it back by our
		// own id; nothing found = unknown. The attempt stays for the re-tap.
		if t, ok := c.lookupBy("client_transaction_id", clientID); ok {
			if out, done := c.verdict(t); done {
				return out
			}
		}
		return refusedReader("outcome_unknown")
	}
	if status >= 400 && status < 500 {
		// A definite refusal: main's fixed slugs (readerdecline.go), which the
		// till already maps to cashier text; SumUp's text is never passed on.
		putAttempt(c.kv, attemptEntry{ID: c.requestID})
		code, sumupType := readerStartDecline(status, body)
		logReaderRefusal(status, code, sumupType)
		return refusedReader(code)
	}
	var reply struct {
		Data struct {
			TransactionCode string `json:"transaction_code"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &reply)
	t, ok := (*transactionPollEntry)(nil), false
	if code := reply.Data.TransactionCode; code != "" {
		t, ok = c.lookupBy("transaction_code", code)
	}
	if !ok || t == nil {
		t, _ = c.lookupBy("client_transaction_id", clientID)
	}
	if out, done := c.verdict(t); done {
		return out
	}
	return refusedReader("outcome_unknown")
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
