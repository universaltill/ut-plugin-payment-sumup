package main

// The card lines of a SumUp payment for the till's receipt (ut-docs#8553),
// sent as receipt_text in the approve answer (till v0.45.0 and later print it
// under the tender; older tills ignore it). Built from the transaction the
// flow has just read, so it costs no call and can never change the verdict.
//
// Fields (developer.sumup.com/api/transactions/get, read 2026-12-24):
// card.type, card.last_4_digits, entry_mode, verification_method, auth_code,
// transaction_code. SumUp's API documents no AID and no other EMV data. The
// lines hold SumUp's own words and codes, no sentence of ours: there is
// nothing to translate and the plugin does not know the receipt's language.

import (
	"encoding/json"
	"strings"
)

func rawString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func receiptText(t *transactionPollEntry) string {
	if t == nil {
		return ""
	}
	var card struct {
		Last4 json.RawMessage `json:"last_4_digits"`
		Type  json.RawMessage `json:"type"`
	}
	_ = json.Unmarshal(t.Card, &card)
	var lines []string
	head := strings.ReplaceAll(cleanPrintable(rawString(card.Type), 24), "_", " ")
	if l4 := rawString(card.Last4); isFourDigits(l4) {
		head = strings.TrimSpace(head + " **** " + l4)
	}
	if head != "" {
		lines = append(lines, head)
	}
	var how []string
	for _, raw := range []json.RawMessage{t.EntryMode, t.Verification} {
		v := strings.ToUpper(cleanPrintable(rawString(raw), 32))
		if v != "" && v != "NONE" && v != "NA" {
			how = append(how, v)
		}
	}
	if len(how) > 0 {
		lines = append(lines, strings.Join(how, " / "))
	}
	if a := onlyIfClean(rawString(t.CardAuth), 16); a != "" {
		lines = append(lines, "AUTH "+a)
	}
	if len(lines) == 0 {
		return ""
	}
	if code := onlyIfClean(rawString(t.Code), 24); code != "" {
		lines = append(lines, "SumUp "+code)
	}
	return strings.Join(lines, "\n")
}

// approveFields is the approve answer. withReceipt: the capabilities preview
// is on. tip_amount is left out when there is none.
func approveFields(amount int64, currency string, out readerOutcome, withReceipt bool) map[string]any {
	f := map[string]any{
		"provider": "sumup", "amount": amount, "currency": currency,
		"outcome": "approved", "auth_code": out.authCode,
	}
	if out.tip > 0 {
		f["tip_amount"] = out.tip
	}
	if withReceipt && out.receipt != "" {
		f["receipt_text"] = out.receipt
	}
	return f
}
