//go:build wasip1

// SumUp card payments — a WASI command (GOOS=wasip1 GOARCH=wasm) the till
// runs in-process for every payment.sumup.authorize event. Authorization is
// BLOCKING and runs BEFORE the sale completes: exit 0 = approved (tender
// proceeds), non-zero = declined (basket intact).
//
// Two modes, chosen by settings:
//   - READER (card-present) when a reader id is available (the till's per-call `reader_id`, or the
//     legacy hidden `sumup_reader_id` setting; readers are added on the till's Card readers page): drives a paired
//     SumUp Solo reader via SumUp's Cloud API — this is SumUp's actual
//     product (unlike Stripe, SumUp has no synchronous online-charge API a
//     till can confirm within one blocking call; card-present via a physical
//     reader is the only real production path). Starts a checkout on the
//     reader, then polls the Transactions API for a terminal status, same
//     shape as the Stripe plugin's reader-polling loop. A tip the customer
//     selects on the reader itself comes back on that same poll; this
//     plugin reports it on the approve response's `tip_amount` field
//     (integer minor units) so the till can apply it to the payment even
//     though the original tender request carried no tip — see
//     README "Tips" for the caveat on this field's shape.
//   - DEMO (no reader configured): deterministic outcomes, no real API call
//     — same "amount ends .13 declines / .99 times out / else approves"
//     contract as ut-plugin-payment-demo. Not a real payment path (see
//     README "Design note" for why SumUp has no equivalent to Stripe's
//     online-charge fallback).
//
// Config (plugin settings): `sumup_api_key` (merchant's own SumUp API key,
// created in the SumUp developer portal), `sumup_merchant_code`,
// the affiliate app id `sumup_app_id` (Universal Till's integrator key is
// built in at release time, not a setting — see affiliate.go),
// `currency` (a picker; default "auto" = the shop's currency, never a
// silent eur for a UK shop), and the legacy hidden `sumup_reader_id` setting (paired reader id,
// register-scoped, never shown; readers are added on the till's Card readers page).
package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unsafe"
)

//go:wasmimport ut log_write
func logWrite(ptr, n uint32)

//go:wasmimport ut settings_get
func settingsGet(kPtr, kLen, dstPtr, dstCap uint32) int32

//go:wasmimport ut view_query
func viewQuery(nPtr, nLen, aPtr, aLen, dstPtr, dstCap uint32) int32

//go:wasmimport ut http_request
func httpRequest(rPtr, rLen, dstPtr, dstCap uint32) int32

//go:wasmimport ut storage_set
func storageSet(kPtr, kLen, vPtr, vLen uint32) int32

//go:wasmimport ut storage_get
func storageGet(kPtr, kLen, dstPtr, dstCap uint32) int32

//go:wasmimport ut blob_put_open
func blobPutOpen(nPtr, nLen uint32) int32

//go:wasmimport ut blob_write
func blobWrite(h int32, ptr, n uint32) int32

//go:wasmimport ut blob_commit
func blobCommit(h int32) int32

//go:wasmimport ut blob_get_open
func blobGetOpen(nPtr, nLen uint32) int32

//go:wasmimport ut blob_delete
func blobDelete(nPtr, nLen uint32) int32

//go:wasmimport ut blob_list
func blobList(dstPtr, dstCap uint32) int32

//go:wasmimport ut blob_read
func blobRead(h int32, dstPtr, dstCap uint32) int32

const apiBase = "https://api.sumup.com"

func ptrOf(b []byte) (uint32, uint32) {
	if len(b) == 0 {
		return 0, 0
	}
	return uint32(uintptr(unsafe.Pointer(&b[0]))), uint32(len(b))
}

func init() {
	logHook = func(m string) {
		p, n := ptrOf([]byte(m))
		logWrite(p, n)
	}
}

// setting reads one of the plugin's own settings. Grows the buffer once if the
// host reports a longer value than fits (writeGuest returns the full length).
func setting(key string) string {
	kp, kl := ptrOf([]byte(key))
	buf := make([]byte, 4096)
	bp, bc := ptrOf(buf)
	n := settingsGet(kp, kl, bp, bc)
	if n < 0 {
		return ""
	}
	if int(n) > len(buf) {
		buf = make([]byte, n)
		bp, bc = ptrOf(buf)
		n = settingsGet(kp, kl, bp, bc)
		if n < 0 || int(n) > len(buf) {
			return ""
		}
	}
	return string(buf[:n])
}

// shopContext reads the shop's currency from the core view shop.context.v2
// (view:shop). Known is false when the view is unavailable (permission not
// granted, older till, ...): the caller then falls back, never guesses.
func shopContext() shopInfo {
	np, nl := ptrOf([]byte("shop.context.v2"))
	ap, al := ptrOf([]byte("{}"))
	buf := make([]byte, 8192)
	bp, bc := ptrOf(buf)
	n := viewQuery(np, nl, ap, al, bp, bc)
	if n >= 0 && int(n) > len(buf) {
		// Longer than the buffer: views are read-only, so re-query once
		// with the full length (same contract as setting()).
		buf = make([]byte, n)
		bp, bc = ptrOf(buf)
		n = viewQuery(np, nl, ap, al, bp, bc)
	}
	if n < 0 || int(n) > len(buf) {
		return shopInfo{}
	}
	code, dec, ok := parseShopContext(buf[:n])
	return shopInfo{Code: code, Decimals: dec, Known: ok}
}

// hostStorage is the raw plugin storage; put reports the host's code.
type hostStorage struct{}

func (hostStorage) put(key string, v []byte) error {
	kp, kl := ptrOf([]byte(key))
	vp, vl := ptrOf(v)
	if rc := storageSet(kp, kl, vp, vl); rc != 0 {
		return fmt.Errorf("storage_set %q: host code %d", key, rc)
	}
	return nil
}

func (hostStorage) get(key string) string {
	kp, kl := ptrOf([]byte(key))
	v, _ := readGrow(func(dst []byte) int32 {
		dp, dc := ptrOf(dst)
		return storageGet(kp, kl, dp, dc)
	})
	return v
}

// hostBlobs is blob:own (ADR-0121). Codes: -1 no such blob, -2 permission not
// granted, -4 bad name, -5 quota.
type hostBlobs struct{}

const maxBlobRead = 1 << 20

// del removes a blob; one that is not there is no error.
func (hostBlobs) del(name string) error {
	np, nl := ptrOf([]byte(name))
	if rc := blobDelete(np, nl); rc != 0 && rc != -1 {
		return fmt.Errorf("blob_delete %q: host code %d", name, rc)
	}
	return nil
}

// list returns the names of all blobs of this plugin.
func (hostBlobs) list() ([]string, error) {
	var raw string
	var n int32
	for range 3 { // another event may add a file between the two calls
		raw, n = readGrow(func(dst []byte) int32 {
			p, c := ptrOf(dst)
			return blobList(p, c)
		})
		if n >= 0 {
			break
		}
	}
	if n < 0 {
		return nil, fmt.Errorf("blob_list: host code %d", n)
	}
	return blobNames([]byte(raw))
}

func (hostBlobs) put(name string, b []byte) error {
	np, nl := ptrOf([]byte(name))
	h := blobPutOpen(np, nl)
	if h < 0 {
		return fmt.Errorf("blob_put_open %q: host code %d", name, h)
	}
	if len(b) > 0 {
		bp, bl := ptrOf(b)
		if n := blobWrite(h, bp, bl); n != int32(len(b)) {
			return fmt.Errorf("blob_write %q: host code %d", name, n)
		}
	}
	if rc := blobCommit(h); rc != 0 {
		return fmt.Errorf("blob_commit %q: host code %d", name, rc)
	}
	return nil
}

func (hostBlobs) get(name string) ([]byte, bool, error) {
	np, nl := ptrOf([]byte(name))
	h := blobGetOpen(np, nl)
	if h == -1 {
		return nil, false, nil
	}
	if h < 0 {
		return nil, false, fmt.Errorf("blob_get_open %q: host code %d", name, h)
	}
	var out []byte
	buf := make([]byte, 16<<10)
	for {
		bp, bc := ptrOf(buf)
		n := blobRead(h, bp, bc)
		if n < 0 {
			return nil, false, fmt.Errorf("blob_read %q: host code %d", name, n)
		}
		if n == 0 {
			return out, true, nil // the host releases the handle at the end
		}
		out = append(out, buf[:n]...)
		if len(out) > maxBlobRead {
			return nil, false, fmt.Errorf("blob %q larger than %d bytes", name, maxBlobRead)
		}
	}
}

var (
	pluginKV    kvStore = overflowKV{raw: hostStorage{}, blobs: hostBlobs{}}
	pluginLinks         = linkStore{blobs: hostBlobs{}}
)

// persistResult is false for refund and settle events: only an authorize
// answer is recorded in last_txn. curEventID is the authorize event's id.
var (
	persistResult = true
	curEventID    string
)

// sumupCall performs one SumUp API request (JSON body, Bearer auth) and
// returns the decoded response body and HTTP status. ok is false only on a
// host/transport failure (a non-2xx HTTP status still returns ok=true with
// status/body set — the host function always surfaces the real response).
func sumupCall(method, path, apiKey string, jsonBody []byte) (body []byte, status int, ok bool) {
	headers := map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Content-Type":  "application/json",
	}
	reqJSON, _ := json.Marshal(map[string]any{
		"method":   method,
		"url":      apiBase + path,
		"headers":  headers,
		"body_b64": base64.StdEncoding.EncodeToString(jsonBody),
	})
	rp, rl := ptrOf(reqJSON)
	respBuf := make([]byte, 64*1024)
	bp, bc := ptrOf(respBuf)
	code := httpRequest(rp, rl, bp, bc)
	if code < 0 || int(code) > len(respBuf) {
		return nil, 0, false
	}
	var httpResp struct {
		Status  int    `json:"status"`
		BodyB64 string `json:"body_b64"`
	}
	_ = json.Unmarshal(respBuf[:code], &httpResp)
	b, _ := base64.StdEncoding.DecodeString(httpResp.BodyB64)
	return b, httpResp.Status, true
}

const (
	approvedExit = 0
	declinedExit = 2 // non-zero exit -> the till declines the tender (basket kept)
)

func approve(amount int64, currency, authCode string) {
	approveOutcome(amount, currency, readerOutcome{authCode: authCode}, false)
}

// approveOutcome answers an approval, with the tip the customer picked on the
// reader (integer minor units; the till adds it to the payment: it cannot know
// it otherwise) and, with the capabilities preview on, the card lines for the
// receipt (receipttext.go). Both are left out when there is none, so every
// other caller's answer is unchanged.
func approveOutcome(amount int64, currency string, out readerOutcome, withReceipt bool) {
	fields := approveFields(amount, currency, out, withReceipt)
	if persistResult {
		// transaction_ref: core stores it with the sale and hands it back on a
		// refund (ut-docs#6438); auth_code keeps its meaning. The card lines are
		// not kept in the plugin's storage.
		stored := approveFields(amount, currency, out, false)
		fields["transaction_ref"], stored["transaction_ref"] = out.authCode, out.authCode
		saveAuthorizeResult(pluginKV, stored, &recentEntry{
			ID: curEventID, Ref: out.authCode, Amount: amount, Tip: out.tip, At: time.Now().Unix(),
		})
	}
	result, _ := json.Marshal(fields)
	if out.tip > 0 {
		logf("sumup: APPROVED %d %s (%s), tip %d", amount, currency, maskRef(out.authCode), out.tip)
	} else {
		logf("sumup: APPROVED %d %s (%s)", amount, currency, maskRef(out.authCode))
	}
	_, _ = os.Stdout.Write(append(result, '\n'))
	os.Exit(approvedExit)
}

func decline(amount int64, currency, reason string) {
	declineWith(amount, currency, reason, false)
}

func declineWith(amount int64, currency, reason string, notCharged bool) {
	fields := declineFieldsWith(amount, currency, reason, notCharged)
	if persistResult {
		saveAuthorizeResult(pluginKV, fields, nil)
	}
	result := declineAnswerWith(amount, currency, reason, notCharged)
	logf("sumup: DECLINED %d %s (%s)", amount, currency, scrubRefs(reason))
	_, _ = os.Stdout.Write(append(result, '\n'))
	os.Exit(declinedExit)
}

// hostSumUp and realClock wire reader.go's flow to the host.
type hostSumUp struct{ apiKey, merchantCode string }

// merchant is the shop's sumup_merchant_code, for the capability calls
// (merchant.go); the reader and refund flows keep taking it as a parameter.
func (h hostSumUp) merchant() string { return h.merchantCode }

// newHostSumUp is wiring.go's apiMaker.
func newHostSumUp(apiKey, merchantCode string) sumupAPI {
	return hostSumUp{apiKey: apiKey, merchantCode: merchantCode}
}

func (h hostSumUp) call(method, path string, body []byte) ([]byte, int, bool) {
	return sumupCall(method, path, h.apiKey, body)
}

type realClock struct{}

func (realClock) now() time.Time        { return time.Now() }
func (realClock) sleep(d time.Duration) { time.Sleep(d) }

func main() {
	start := time.Now() // reader.go's deadlines count from here (ut-docs#6304)
	raw, _ := io.ReadAll(os.Stdin)
	ev := parseEvent(raw)
	amount := ev.Payload.Amount
	curEventID = ev.ID
	ev.Payload.EventID = ev.ID
	ev.Payload.Now = start.Unix()

	// The reader setup card (setupview.go; dark unless the capabilities
	// preview is on, darkgate.go): view + actions, own answer.
	if strings.HasPrefix(ev.Type, "ui.") {
		uiMain(raw)
	}

	// Post-sale settle notification: when core already holds the reference
	// (transaction_ref) nothing is stored; otherwise link the sale to its
	// approval in a link bucket (links.go, recent.go). Never blocks the sale.
	if strings.HasSuffix(ev.Type, ".requested") {
		settleSale(pluginKV, pluginLinks, ev.Payload, time.Now())
		os.Exit(0)
	}
	persistResult = !strings.HasSuffix(ev.Type, ".refund")

	// The cashier's Cancel, or New sale on an unclear payment: the running
	// authorize call acts on it (readerwait.go), else the hook does
	// (leftover.go). Not taken = non-zero exit.
	if strings.HasSuffix(ev.Type, ".cancel") {
		if !cancelHookFromSettings(setting, newHostSumUp, pluginKV, realClock{}, ev.Payload) {
			os.Exit(declinedExit)
		}
		os.Exit(approvedExit)
	}

	// What happened to a payment (status.go): read only.
	if strings.HasSuffix(ev.Type, ".status") {
		out := statusHookFromSettings(setting, newHostSumUp, pluginKV, realClock{}, ev.Payload)
		_, _ = os.Stdout.Write(append(out, '\n'))
		os.Exit(approvedExit)
	}

	// Receipt card block (receipt.go): read-only, never part of an authorize;
	// answers not_enabled with no SumUp call while the preview is off.
	if strings.HasSuffix(ev.Type, ".receipt") {
		persistResult = false
		receiptHook(ev.Payload)
	}

	// Reader state for the till's picker (ut-docs#6566): read-only, exit 0.
	if strings.HasSuffix(ev.Type, ".readers") {
		persistResult = false
		readersHook(ev.Payload)
	}

	// Reader (ut-docs#6566): the till's per-call reader_id wins, a missing one
	// falls back to the setting. A malformed one declines, no fallback; this
	// only concerns authorize (a refund goes by transaction_ref).
	var readerID string
	if !strings.HasSuffix(ev.Type, ".refund") {
		var readerDecline string
		readerID, readerDecline = chooseReader(ev.Payload.ReaderID, setting("sumup_reader_id"))
		if readerDecline != "" {
			decline(amount, "", earlyCode(pluginKV, pluginLinks, ev, readerDecline))
		}
	} else {
		readerID = strings.TrimSpace(setting("sumup_reader_id"))
	}

	// Currency: the saved choice (default "auto" = the shop's own currency
	// via shop.context.v2), checked against the sale's currency. In test
	// mode nothing is charged, so a failed check only falls back for
	// display; with a reader (a real charge) or a real refund it declines
	// rather than charge/refund in the wrong currency.
	savedCurrency := setting("currency")
	shop := shopContext()
	currency, currencyDecline := resolveCurrency(savedCurrency, ev.Payload.Currency, shop)
	if currencyDecline != "" {
		currencyDecline = earlyCode(pluginKV, pluginLinks, ev, currencyDecline)
		if readerID != "" {
			decline(amount, declinedCurrency(savedCurrency, ev.Payload.Currency, shop), currencyDecline)
		}
		currency = fallbackCurrency
	}

	// Provider refund (blocking, pre-return): send the money back on the
	// original transaction. Handled BEFORE the demo/reader authorize
	// branching below — a refund is never a "demo amount" decision, it
	// always needs to either really refund (reader/API configured) or
	// no-op-approve (nothing real was ever charged in demo mode).
	testMode := isTestMode(setting(testModeSetting))
	apiKey := strings.TrimSpace(setting("sumup_api_key"))
	if strings.HasSuffix(ev.Type, ".refund") {
		// Whether a refund goes to SumUp depends on the reference, never on
		// the reader setting: a real reference always goes to the API, a
		// demo- one never does (ut-docs#6599).
		refundTxn(apiKey, testMode, ev.Payload, currency)
		return
	}

	// From here on this is a payment.sumup.authorize call.

	// Demo only when test mode is explicitly on; a missing reader or key
	// declines instead of approving (ut-docs#6599).
	mode, why := authorizeMode(testMode, apiKey, readerID)
	if why != "" {
		decline(amount, currency, earlyCode(pluginKV, pluginLinks, ev, why))
	}
	if mode == "demo" {
		code, declined := demoSale(pluginKV, ev.ID, amount)
		if declined != "" {
			decline(amount, currency, declined)
		}
		approve(amount, currency, code)
		return
	}

	merchantCode := strings.TrimSpace(setting("sumup_merchant_code"))
	if merchantCode == "" {
		decline(amount, currency, earlyCode(pluginKV, pluginLinks, ev, "no_merchant_code"))
	}
	affKey, appID := affiliateConfig(setting)
	// Capabilities (darkgate.go, wiring.go): with the preview off this is
	// the v1.12.0 Solo charge with no tip screen.
	solo, goc, tipInvalid := planCharge(setting, ev.Payload.ReaderKind, chargeBase{
		api: hostSumUp{apiKey: apiKey, merchantCode: merchantCode}, clk: realClock{}, kv: pluginKV,
		affiliateKey: affKey, appID: appID, merchantCode: merchantCode, currency: currency,
		readerID: readerID, requestID: ev.ID, amount: amount, start: start, sent: ev.Payload.Sent, wait: ev.Payload.wait(), tip: ev.Payload.Tip,
	})
	if goc != nil {
		if out := goc.run(); out.approved {
			approveOutcome(amount, currency, out, capsEnabled(setting))
		} else {
			declineWith(amount, currency, out.reason, out.notCharged)
		}
		return
	}
	if tipInvalid {
		logf("sumup: sumup_tip_percents is not three different whole percents from 1 to 100; the tip screen stays off")
	}
	c := solo
	if out := c.run(); out.approved {
		approveOutcome(amount, currency, out, capsEnabled(setting))
	} else {
		declineWith(amount, currency, out.reason, out.notCharged)
	}
}

// readersHook answers payment.sumup.readers and exits 0.
func readersHook(p eventPayload) {
	_, _ = os.Stdout.Write(append(readersHookAnswer(setting, newHostSumUp, p), '\n'))
	os.Exit(0)
}

// refundTxn refunds (part of) the original sale's transaction, found via
// core's original_payments, the link bucket or the legacy key (refund.go).
// Without a reference it declines: guessing a transaction would refund the
// wrong customer.
func refundTxn(apiKey string, testMode bool, p eventPayload, currency string) {
	var api sumupAPI // nil without a key: a real reference then declines no_api_key
	if apiKey != "" {
		api = refundAPIFor(setting, hostSumUp{apiKey: apiKey})
	}
	id, reason := refundSale(api, strings.TrimSpace(setting("sumup_merchant_code")), pluginKV, pluginLinks, p)
	if reason == declineUnknownOriginal && testMode {
		approve(p.Amount, currency, "demo-refund") // test mode: nothing real to send back
	}
	if reason != "" {
		decline(p.Amount, currency, reason)
	}
	approve(p.Amount, currency, id)
}

// receiptHook answers payment.sumup.receipt and exits 0: the card block SumUp
// prints on its own receipt, for the till to put on its receipt. Dark unless
// the capabilities preview is on (darkgate.go).
func receiptHook(p eventPayload) {
	_, _ = os.Stdout.Write(append(receiptHookFromSettings(setting, newHostSumUp, p.TransactionRef), '\n'))
	os.Exit(0)
}

// uiMain answers a ui.view.ask / ui.action.ask event (the setup card) and
// exits. Dark (empty document, no call) unless the preview is on.
func uiMain(raw []byte) {
	c := setupFromSettings(setting, newHostSumUp, pluginKV, time.Now)
	_, _ = os.Stdout.Write(append(c.answer(parseUIEvent(raw)), '\n'))
	os.Exit(0)
}
