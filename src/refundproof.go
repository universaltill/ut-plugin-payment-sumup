package main

// Settling a refund whose reply was lost (ut-docs#8554).
//
// SumUp's refund call has no idempotency key. Its page (developer.sumup.com/
// api/transactions/refund) says: "Retrieve the transaction afterwards to
// inspect its refunded amount and refund events." So a retry first reads the
// transaction (GET /v2.1/merchants/{m}/transactions?id=) and looks for OUR
// refund: exactly one REFUND event of exactly this amount, created around the
// moment we sent it, that no other refund of this till can claim.
//
// Found = done, nothing is sent. Not final or not clear = unknown. Not found
// proves nothing, however long ago it was: the sandbox check of 2026-11-17
// (ut-docs#6561) showed the original still SUCCESSFUL and the refund as its own
// row of the transaction history, so both places are read. An open part refund
// is therefore never sent again; it ends when SumUp shows it, or by the manager
// on the till. A full refund may be sent again (SumUp never gives back more than
// was paid), and a refusal of that resend is ours only when SumUp says that
// nothing is left to refund.

import (
	"encoding/json"
	"hash/fnv"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	refundEventBefore = 60  // seconds: the till's clock may be a little ahead
	refundEventAfter  = 120 // seconds: SumUp may record the refund a little later
)

type refundEventRow struct {
	ID        int64           `json:"id"`
	Type      string          `json:"type"`       // in events[]
	EventType string          `json:"event_type"` // in transaction_events[]
	Status    string          `json:"status"`
	Amount    json.RawMessage `json:"amount"` // major units
	Timestamp string          `json:"timestamp"`
}

func transactionPath(merchantCode, txnID string) string {
	return "/v2.1/merchants/" + url.PathEscape(merchantCode) + "/transactions?id=" + url.QueryEscape(txnID)
}

// refundSeen is one refund as SumUp shows it. A missing field is "not known":
// ev, minor and at are 0 then.
type refundSeen struct {
	ev    int64 // the event's id; for a history row a negative number made from its id
	minor int64
	at    int64 // unix seconds
	final bool  // the money is on its way back
}

func (r refundSeen) clear() bool { return r.final && r.ev != 0 && r.minor > 0 && r.at > 0 }

func seenRefund(ev int64, amount json.RawMessage, timestamp, status string) refundSeen {
	r := refundSeen{ev: ev, final: status == "REFUNDED" || status == "SUCCESSFUL"}
	if minor, ok := knownMinor(amount); ok {
		r.minor = max(minor, -minor) // a history row showed -1.00 on 2026-11-17 and 3.00 on 2026-12-26
	}
	if at, err := time.Parse(time.RFC3339Nano, timestamp); err == nil {
		r.at = at.Unix()
	}
	return r
}

// txView is what SumUp shows of one payment: its refunds but the failed ones.
// ok = it could be read.
type txView struct {
	ok      bool
	code    string
	amount  int64 // all that the payment took, tip included; 0 = not known
	refunds []refundSeen
	rows    bool // refunds come from the history, not from the events
	// back is what SumUp shows as given back: the sum of refunds, or the payment's
	// refunded_amount in the history when that is more. backKnown: that field was
	// there. A missing or null one proves nothing.
	back      int64
	backKnown bool
	unclear   bool // a refund that is not final or not complete, or the history could not be read
}

// takes: amount is the whole payment by SumUp's own figure. The till may not
// know a tip that was given on the reader, and SumUp's limit ("cannot exceed
// the amount eligible for a refund") only protects a refund of all of it.
func (t txView) takes(amount int64) bool { return t.ok && t.amount > 0 && amount >= t.amount }

func readTransaction(api sumupAPI, merchantCode, txnID string) txView {
	body, status, ok := api.call("GET", transactionPath(merchantCode, txnID), nil)
	if !ok || status < 200 || status >= 300 {
		return txView{}
	}
	var t struct {
		ID       string           `json:"id"`
		Code     string           `json:"transaction_code"`
		Amount   json.RawMessage  `json:"amount"`
		Events   []refundEventRow `json:"events"`
		Detailed []refundEventRow `json:"transaction_events"`
	}
	if json.Unmarshal(body, &t) != nil || t.ID != txnID {
		return txView{}
	}
	v := txView{ok: true, code: t.Code}
	v.amount, _ = knownMinor(t.Amount)
	pick := func(rows []refundEventRow) (out []refundSeen) {
		for _, e := range rows {
			typ := firstNonEmpty(e.Type, e.EventType)
			if typ == "REFUND" && e.Status != "FAILED" {
				out = append(out, seenRefund(e.ID, e.Amount, e.Timestamp, e.Status))
			}
			v.unclear = v.unclear || typ == ""
		}
		return out
	}
	// The two lists and the history rows describe the same refunds: never add
	// them up.
	v.refunds = pick(t.Events)
	if detailed := pick(t.Detailed); len(v.refunds) == 0 {
		v.refunds = detailed
	}
	rows, total, read := refundRows(api, merchantCode, t.Code)
	if len(v.refunds) == 0 && len(rows) > 0 {
		v.refunds, v.rows = rows, true
	}
	for _, r := range v.refunds {
		v.back += r.minor
	}
	v.back, v.backKnown = max(v.back, total), read && total >= 0
	isUnclear := func(r refundSeen) bool { return !r.clear() }
	v.unclear = v.unclear || !read || slices.ContainsFunc(v.refunds, isUnclear) || slices.ContainsFunc(rows, isUnclear)
	return v
}

const historyLimit = 100

// refundRows reads the REFUND rows of one payment from the transaction history.
// ok = the history is known: it shows the payment itself, and all of its rows.
// total is the payment's refunded_amount, -1 when SumUp does not say it.
func refundRows(api sumupAPI, merchantCode, code string) (rows []refundSeen, total int64, ok bool) {
	total = -1
	if code == "" {
		return nil, total, false
	}
	base := "/v2.1/merchants/" + url.PathEscape(merchantCode) + "/transactions/history"
	path := base + "?limit=" + strconv.Itoa(historyLimit) + "&transaction_code=" + url.QueryEscape(code)
	for page := 0; page < historyPages; page++ {
		body, status, answered := api.call("GET", path, nil)
		if !answered || status != 200 {
			return nil, -1, false
		}
		var h struct {
			Items []struct {
				ID        string          `json:"id"`
				TxnID     string          `json:"transaction_id"`
				Code      string          `json:"transaction_code"`
				Type      string          `json:"type"`
				Status    string          `json:"status"`
				Amount    json.RawMessage `json:"amount"`
				Refunded  json.RawMessage `json:"refunded_amount"` // major units, on the PAYMENT row
				Timestamp string          `json:"timestamp"`
			} `json:"items"`
			Links []struct {
				Rel  string `json:"rel"`
				Href string `json:"href"`
			} `json:"links"`
		}
		if json.Unmarshal(body, &h) != nil {
			return nil, -1, false
		}
		for _, i := range h.Items {
			switch {
			case i.Code != "" && i.Code != code:
			case i.Code == "" || i.Type == "":
				rows = append(rows, refundSeen{}) // could be a refund of this payment
			case i.Type == "PAYMENT":
				ok = true
				if minor, known := knownMinor(i.Refunded); known {
					total = max(total, minor)
				}
			case i.Type == "REFUND" && i.Status != "FAILED" && i.Status != "CANCELLED":
				rows = append(rows, seenRefund(rowID(firstNonEmpty(i.ID, i.TxnID)), i.Amount, i.Timestamp, i.Status))
			}
		}
		next := ""
		for _, l := range h.Links {
			if strings.EqualFold(l.Rel, "next") && l.Href != "" {
				next = l.Href
			}
		}
		switch {
		case next == "" && len(h.Items) >= historyLimit:
			return nil, -1, false // a full page and no link: more rows may exist
		case next == "":
			return rows, total, ok
		}
		path = nextPage(base, next)
	}
	return nil, -1, false // more pages than we read: not known
}

// historyPages: pages of the history read at most (SumUp's default page is 10,
// we ask for historyLimit; no maximum is documented).
const historyPages = 5

// nextPage turns the history's "next" link into a path. SumUp's docs show the
// link but not its form (unverified, docs/sandbox-test-plan.md): a full URL,
// a path, or only the query.
func nextPage(base, href string) string {
	if u, err := url.Parse(href); err == nil && (u.Scheme != "" || strings.HasPrefix(href, "/")) {
		return u.RequestURI()
	}
	if i := strings.Index(href, "transactions/history"); i >= 0 { // relative to the merchant
		return strings.TrimSuffix(base, "transactions/history") + href[i:]
	}
	return base + "?" + strings.TrimPrefix(href, "?")
}

// rowID is a stable negative number for the text id of a history row, so that
// it can never be an event's id. "" = 0.
func rowID(id string) int64 {
	if id == "" {
		return 0
	}
	h := fnv.New64a()
	h.Write([]byte(id))
	return -int64(h.Sum64()>>1) - 1
}

func near(at, sentAt int64) bool {
	return at >= sentAt-refundEventBefore && at <= sentAt+refundEventAfter
}

// rivals looks at every other refund this till has on record for the same
// payment and amount around the same time. claimed are the events already
// matched to one of them; open means that one of them has no event yet, so an
// event we find could be its own. So could one that was matched to a history
// row when SumUp now shows events, or the other way round.
func rivals(st refundStore, tx txView, eventID, ref string, amount, sentAt int64) (claimed map[int64]bool, open bool) {
	parts, err := st.on(ref, eventID)
	if err != nil {
		return nil, true
	}
	claimed = map[int64]bool{}
	for _, p := range parts {
		switch l := p.get(); {
		case l.State == refundVoid:
		case l.Ev != 0 && (l.Ev < 0) == tx.rows:
			claimed[l.Ev] = true
		case l.At == 0 && (l.Amount == 0 || l.Amount == amount):
			open = true // from before v1.14.0: no time kept, no amount for a whole refund
		case l.Amount == amount && near(l.At, sentAt):
			open = true
		}
	}
	return claimed, open
}

// provenRefund returns the id of the one SumUp event that is this refund.
// pending: SumUp shows one that may be ours and is not final. sentAt 0 (a
// record from before v1.14.0) is never proven.
func provenRefund(st refundStore, tx txView, eventID, ref string, amount, sentAt int64) (ev int64, ok, pending bool) {
	if sentAt == 0 {
		return 0, false, false
	}
	claimed, open := rivals(st, tx, eventID, ref, amount, sentAt)
	if open {
		return 0, false, false
	}
	var found []int64
	for _, e := range tx.refunds {
		if e.minor != 0 && e.minor != amount || e.at != 0 && !near(e.at, sentAt) || e.ev != 0 && claimed[e.ev] {
			continue
		}
		if !e.clear() {
			return 0, false, true
		}
		found = append(found, e.ev)
	}
	if len(found) != 1 {
		return 0, false, false
	}
	return found[0], true, false
}

// settleRefund answers a retry of a refund that is on record as open. full: the
// refund is all that the payment took. done false = not known. byRefusal: done
// only because SumUp says that nothing is left. That is right for this payment,
// but SumUp's own app may have given it back, so it frees no other one.
func settleRefund(api sumupAPI, merchantCode string, st refundStore, eventID, ref string, amount, sentAt int64, full bool) (ev int64, done, byRefusal bool) {
	tx := readTransaction(api, merchantCode, ref)
	if ev, ok, _ := provenRefund(st, tx, eventID, ref, amount, sentAt); ok {
		return ev, true, false
	}
	if !full || tx.unclear || !tx.takes(amount) {
		return 0, false, false
	}
	r := sendRefund(api, merchantCode, ref, amount)
	if r.done {
		st.voidBeside(ref, eventID)
		return 0, true, false
	}
	if r.nothingLeft && st.alone(eventID, ref) {
		return 0, true, true // with another refund of ours, it could be that one
	}
	// Lost again, or refused but not because the money is already back: that
	// says nothing about the first request.
	return 0, false, false
}

// maxRefundable is what SumUp says is left to refund (minor units), when it
// refused a refund because the amount is above that. Two forms: the sandbox
// answered HTTP 400 {"errors":[{"code":"max_amount","max_refundable_amount":400}]}
// (2026-12-26, ut-docs#8546), its page documents a 422 with "reason":
// "amount_too_high". Any other refusal, and one without that number: not known.
func maxRefundable(status int, body []byte) (left int64, ok bool) {
	var b struct {
		Errors []struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
			Max    *int64 `json:"max_refundable_amount"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &b) != nil {
		return 0, false
	}
	for _, e := range b.Errors {
		tooHigh := status == 400 && e.Code == "max_amount" || status == 422 && e.Reason == "amount_too_high"
		if tooHigh && e.Max != nil && *e.Max >= 0 {
			return *e.Max, true
		}
	}
	return 0, false
}

// refundLegacySetting ("true") sends refunds to the endpoint used before
// v1.11.0. It is a hidden, manual way back in case SumUp refuses the v1.0 one
// for a shop. Both worked in the sandbox (v1.0 on 2026-12-26). Never chosen automatically: a fallback after
// an unclear answer could refund twice.
const refundLegacySetting = "sumup_refund_legacy_api"

func refundAPIFor(get func(string) string, api sumupAPI) sumupAPI {
	if api == nil || !truthy(get(refundLegacySetting)) {
		return api
	}
	return legacyRefundAPI{api}
}

// legacyRefundAPI turns the v1.0 refund call into POST /v0.1/me/refund/{id}
// with a major-unit decimal; every other call passes through.
type legacyRefundAPI struct{ sumupAPI }

func (l legacyRefundAPI) call(method, path string, body []byte) ([]byte, int, bool) {
	rest, isRefund := strings.CutSuffix(path, "/refunds")
	_, id, found := strings.Cut(rest, "/payments/")
	if method != "POST" || !isRefund || !found {
		return l.sumupAPI.call(method, path, body)
	}
	var req struct {
		Amount int64 `json:"amount"`
	}
	_ = json.Unmarshal(body, &req)
	b, _ := json.Marshal(map[string]any{"amount": minorToMajor(req.Amount)})
	return l.sumupAPI.call(method, "/v0.1/me/refund/"+id, b)
}
