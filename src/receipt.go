package main

// Receipt card block (ut-docs#8553). After an approval the till may ask the
// plugin (hook payment.sumup.receipt, payload transaction_ref) for the card
// details SumUp prints on its own receipt: scheme, last four digits,
// authorisation code, entry mode, verification method, receipt number. Read
// only, never part of the blocking authorize call, never stored.
//
// GET /v1.1/receipts/{transaction_id}?mid={merchant_code}. Fields used (all
// documented): transaction_data.card.{last_4_digits,type}, .entry_mode,
// .verification_method, .receipt_no, .process_as and
// acquirer_data.authorization_code. emv_data has no documented fields, so an
// AID cannot be offered ([unverified]). Only a whitelist is read, each value is
// cleaned (printable ASCII, capped): it ends up on paper.

import (
	"encoding/json"
	"net/url"
	"strings"
)

type receiptCard struct {
	Last4        string `json:"last4,omitempty"`
	Scheme       string `json:"scheme,omitempty"`
	AuthCode     string `json:"auth_code,omitempty"`
	EntryMode    string `json:"entry_mode,omitempty"`
	Verification string `json:"verification,omitempty"`
	ReceiptNo    string `json:"receipt_no,omitempty"`
	ProcessAs    string `json:"process_as,omitempty"`
}

// cleanPrintable keeps printable ASCII only and caps the length; anything
// else (control codes, escape sequences) is dropped, not escaped.
func cleanPrintable(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r < 0x7f {
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > max {
		out = out[:max]
	}
	return out
}

// onlyIfClean returns the value only when it was already clean: a code with a
// control character in it is dropped, never printed in a mangled form.
func onlyIfClean(raw string, max int) string {
	if c := cleanPrintable(raw, max); c == strings.TrimSpace(raw) {
		return c
	}
	return ""
}

func isFourDigits(s string) bool {
	if len(s) != 4 {
		return false
	}
	for i := 0; i < 4; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func fetchReceipt(api sumupAPI, txnID string) (receiptCard, string) {
	txnID = strings.TrimSpace(txnID)
	if txnID == "" || len(txnID) > 64 || strings.HasPrefix(txnID, demoRefPrefix) {
		return receiptCard{}, "receipt_not_found"
	}
	code := merchantOf(api)
	if !validMerchantCode(code) {
		return receiptCard{}, "no_merchant_code"
	}
	body, status, ok := api.call("GET", "/v1.1/receipts/"+url.PathEscape(txnID)+"?mid="+url.QueryEscape(code), nil)
	switch {
	case !ok || status >= 500:
		return receiptCard{}, "receipt_unavailable"
	case status == 404:
		return receiptCard{}, "receipt_not_found"
	case status == 401:
		return receiptCard{}, "invalid_api_key"
	case status < 200 || status >= 300:
		return receiptCard{}, "receipt_rejected"
	}
	var r struct {
		TransactionData struct {
			EntryMode    string `json:"entry_mode"`
			Verification string `json:"verification_method"`
			ReceiptNo    string `json:"receipt_no"`
			ProcessAs    string `json:"process_as"`
			Card         struct {
				Last4 string `json:"last_4_digits"`
				Type  string `json:"type"`
			} `json:"card"`
		} `json:"transaction_data"`
		Acquirer struct {
			Auth string `json:"authorization_code"`
		} `json:"acquirer_data"`
	}
	if json.Unmarshal(body, &r) != nil {
		return receiptCard{}, "receipt_unavailable"
	}
	td := r.TransactionData
	out := receiptCard{
		Scheme:       cleanPrintable(td.Card.Type, 24),
		AuthCode:     onlyIfClean(r.Acquirer.Auth, 16),
		EntryMode:    cleanPrintable(td.EntryMode, 24),
		Verification: cleanPrintable(td.Verification, 24),
		ReceiptNo:    cleanPrintable(td.ReceiptNo, 24),
		ProcessAs:    cleanPrintable(td.ProcessAs, 12),
	}
	if isFourDigits(td.Card.Last4) {
		out.Last4 = td.Card.Last4
	}
	return out, ""
}

// receiptAnswer is the hook's stdout JSON, in the same {"ok","error"}
// shape as the dark answer (darkgate.go capHookDark).
func receiptAnswer(r receiptCard, reason string) []byte {
	if reason != "" {
		b, _ := json.Marshal(map[string]any{"ok": false, "error": reason})
		return b
	}
	b, _ := json.Marshal(map[string]any{"ok": true, "card": r})
	return b
}
