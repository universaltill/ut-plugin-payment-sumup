package main

// Hook routing decisions, untagged so the dark gate is tested where it is
// decided (main.go, wasip1 only, just calls these and writes the answer).
// Every function reads the settings through get and builds a SumUp client
// through mk only when it will use one.

import (
	"encoding/json"
	"strings"
	"time"
)

// apiMaker builds the SumUp client (main.go: hostSumUp).
type apiMaker func(apiKey, merchantCode string) sumupAPI

// chargeBase is what both checkouts share for one authorize call.
type chargeBase struct {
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
	sent         int64         // when the till sent the event (unix seconds); 0 = not known
	wait         time.Duration // authorize_wait_seconds; 0 = not sent
	tip          int64         // the till's own tip, part of amount
}

// planCharge picks the checkout for an authorize call: exactly one of solo
// and goc is set. With the preview off it is always the v1.12.0 Solo charge
// with no tip screen, whatever the capability settings or the payload's
// reader_kind say. tipInvalid: the tip setting is set but unusable (the
// caller logs it; the tip screen stays off).
func planCharge(get func(string) string, payloadKind string, b chargeBase) (solo *readerCharger, goc *goCharge, tipInvalid bool) {
	caps := capsOptions(get, payloadKind)
	if caps.readerKind == "go" {
		return nil, &goCharge{
			api: b.api, clk: b.clk, kv: b.kv, affiliateKey: b.affiliateKey, appID: b.appID,
			merchantCode: b.merchantCode, currency: b.currency, readerID: b.readerID,
			requestID: b.requestID, amount: b.amount, start: b.start, wait: b.wait, tip: b.tip,
		}, false
	}
	return &readerCharger{
		api: b.api, clk: b.clk, kv: b.kv, affiliateKey: b.affiliateKey, appID: b.appID,
		merchantCode: b.merchantCode, currency: b.currency, readerID: b.readerID,
		requestID: b.requestID, amount: b.amount, start: b.start, sent: b.sent,
		tipRates: caps.tipRates, tipTimeout: caps.tipTimeout,
		caps: capsEnabled(get), wait: b.wait,
	}, nil, caps.tipInvalid
}

// readersHookAnswer is payment.sumup.readers' stdout JSON. Op "list" is
// served in every shop (ut-docs#8943); an unknown op answers an empty list.
func readersHookAnswer(get func(string) string, mk apiMaker, p eventPayload) []byte {
	key := strings.TrimSpace(get("sumup_api_key"))
	merchant := strings.TrimSpace(get("sumup_merchant_code"))
	if p.Op == "list" {
		if key == "" {
			return listAnswerJSON([]listedReader{}, "no_api_key")
		}
		if merchant == "" {
			return listAnswerJSON([]listedReader{}, "no_merchant_code")
		}
		return readersListAnswer(mk(key, merchant), time.Now)
	}
	if key == "" {
		rows := []readerState{}
		if p.Op == "state" {
			for i, r := range p.Readers {
				if i >= maxStateReaders {
					break
				}
				rows = append(rows, readerState{ReaderID: r, State: "unknown", Reason: "no_api_key"})
			}
		}
		b, _ := json.Marshal(map[string]any{"readers": rows})
		return b
	}
	if p.Op != "state" {
		b, _ := json.Marshal(map[string]any{"readers": []readerState{}})
		return b
	}
	return readersAnswer(mk(key, merchant), merchant, p)
}

// cancelHookFromSettings runs payment.sumup.cancel. true = the running payment
// call will stop the machine, or the machine no longer asks for this payment.
// false = it may still ask, and has to be cancelled there.
func cancelHookFromSettings(get func(string) string, mk apiMaker, kv kvStore, clk clock, p eventPayload) bool {
	mark := func() bool {
		return cancelHook(capsEnabled(get), chooseReaderKind(p.ReaderKind, get("sumup_reader_kind")), kv, p)
	}
	rec, found := findAttempt(kv, strings.TrimSpace(p.AuthorizeRequestID))
	if !found || rec.Ref == "" {
		return mark()
	}
	// Written before the look at the running calls, and a Pay again reads it
	// after its own note there: one of the two always sees the other.
	sent := p.Sent
	if sent == 0 {
		sent = p.Now
	}
	noted := noteStop(kv, rec.ID, sent)
	if runningNow(kv, rec.ID, clk.now().Unix()) {
		return mark()
	}
	// For a Pay again that has not started yet. Before the first call: there is
	// one mark, and seconds later it may be the next sale's.
	mark()
	key, merchant := strings.TrimSpace(get("sumup_api_key")), strings.TrimSpace(get("sumup_merchant_code"))
	if key == "" || merchant == "" {
		return false
	}
	c := &readerCharger{api: mk(key, merchant), clk: clk, kv: kv, merchantCode: merchant, readerID: rec.Reader, start: clk.now(), readOnly: true}
	if c.stopLeftover(rec) {
		if cancelAsked(kv, rec.ID) {
			putCancel(kv, cancelNone)
		}
		return noted // else a Pay again on its way does not know
	}
	logf("sumup: the machine may still ask for the payment of %s; cancel it there", maskRef(rec.Ref))
	return false
}

// receiptHookFromSettings is payment.sumup.receipt's stdout JSON; dark, it
// builds no client and makes no call.
func receiptHookFromSettings(get func(string) string, mk apiMaker, ref string) []byte {
	if !capsEnabled(get) {
		return capHookDark()
	}
	var api sumupAPI
	if k := strings.TrimSpace(get("sumup_api_key")); k != "" {
		api = mk(k, strings.TrimSpace(get("sumup_merchant_code")))
	}
	return receiptHookAnswer(true, api, ref)
}

// setupFromSettings builds the setup card; dark, it has no client and
// answers an empty document (setupCtx.answer).
func setupFromSettings(get func(string) string, mk apiMaker, kv kvStore, now func() time.Time) *setupCtx {
	c := &setupCtx{kv: kv, now: now, enabled: capsEnabled(get)}
	if !c.enabled {
		return c
	}
	if k := strings.TrimSpace(get("sumup_api_key")); k != "" {
		if m := strings.TrimSpace(get("sumup_merchant_code")); m != "" {
			c.api = mk(k, m)
		}
	}
	return c
}
