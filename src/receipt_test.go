package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Receipt card block (ut-docs#8553): GET /v1.1/receipts/{transaction_id}?mid=
// {merchant_code}. Documented fields used: transaction_data.card
// {last_4_digits, type}, transaction_data.entry_mode / verification_method /
// receipt_no / process_as, acquirer_data.authorization_code. emv_data has no
// documented fields ([unverified]: AID is not available). Source: developer.sumup.com/
// api/receipts/get, fetched 2026-12-17.

const receiptBody = `{
 "transaction_data":{"transaction_code":"TEENSK4W2K","transaction_id":"4ffb8dfc-7f2b-413d-a497-2ad00766585e",
   "merchant_code":"MTEST1234","amount":"12.50","tip_amount":"1.00","currency":"GBP","status":"SUCCESSFUL",
   "payment_type":"POS","entry_mode":"contactless","verification_method":"none",
   "card":{"last_4_digits":"4242","type":"VISA"},"process_as":"CREDIT","receipt_no":"S0001234",
   "card_reader":{"code":"o","type":"solo"}},
 "merchant_data":{"merchant_profile":{"business_name":"Shop","vat_id":"GB123"}},
 "emv_data":{},
 "acquirer_data":{"tid":"P0123456","authorization_code":"053201","return_code":"00","local_time":"2026-12-17T10:00:00Z"}}`

func receiptAPI(t *testing.T, status int, body string, seen *string) merchAPI {
	return merchAPI{bareAPI{func(m, p string, _ []byte) ([]byte, int, bool) {
		if seen != nil {
			*seen = m + " " + p
		}
		return []byte(body), status, true
	}}, "MTEST1234"}
}

func TestReceiptFetchesAndKeepsOnlyTheCardBlock(t *testing.T) {
	var seen string
	r, reason := fetchReceipt(receiptAPI(t, 200, receiptBody, &seen), "4ffb8dfc-7f2b-413d-a497-2ad00766585e")
	if reason != "" {
		t.Fatal(reason)
	}
	if seen != "GET /v1.1/receipts/4ffb8dfc-7f2b-413d-a497-2ad00766585e?mid=MTEST1234" {
		t.Fatalf("request %q", seen)
	}
	want := receiptCard{Last4: "4242", Scheme: "VISA", AuthCode: "053201", EntryMode: "contactless",
		Verification: "none", ReceiptNo: "S0001234", ProcessAs: "CREDIT"}
	if r != want {
		t.Fatalf("got %+v want %+v", r, want)
	}
	// Nothing else leaks into the answer: no business data, no tid, no amounts.
	out := string(receiptAnswer(r, ""))
	for _, bad := range []string{"GB123", "P0123456", "business", "12.50", "MTEST1234", "TEENSK4W2K"} {
		if strings.Contains(out, bad) {
			t.Fatalf("answer leaks %q: %s", bad, out)
		}
	}
}

func TestReceiptMissingFieldsAreEmptyNotAnError(t *testing.T) {
	r, reason := fetchReceipt(receiptAPI(t, 200, `{"transaction_data":{"card":{}},"emv_data":{}}`, nil), "t1")
	if reason != "" || r != (receiptCard{}) {
		t.Fatalf("got %+v %q", r, reason)
	}
}

func TestReceiptHostileValuesAreCleaned(t *testing.T) {
	body := `{"transaction_data":{"card":{"last_4_digits":"4242\n\u001b[2J","type":"` + strings.Repeat("V", 80) + `"}},"acquirer_data":{"authorization_code":"05\r\n3201"}}`
	r, _ := fetchReceipt(receiptAPI(t, 200, body, nil), "t1")
	if r.Last4 != "" { // not exactly four digits: dropped, never printed
		t.Fatalf("last4 %q", r.Last4)
	}
	if len(r.Scheme) > 24 || strings.ContainsAny(r.AuthCode, "\r\n") {
		t.Fatalf("scheme %q auth %q", r.Scheme, r.AuthCode)
	}
}

func TestReceiptFailures(t *testing.T) {
	for _, c := range []struct {
		status int
		want   string
	}{{404, "receipt_not_found"}, {401, "invalid_api_key"}, {400, "receipt_rejected"}, {500, "receipt_unavailable"}} {
		_, reason := fetchReceipt(receiptAPI(t, c.status, `{"message":"secret 4ffb8dfc"}`, nil), "t1")
		if reason != c.want {
			t.Errorf("%d: %q want %q", c.status, reason, c.want)
		}
	}
	if _, reason := fetchReceipt(receiptAPI(t, 200, "not json", nil), "t1"); reason != "receipt_unavailable" {
		t.Errorf("bad json: %q", reason)
	}
	net := merchAPI{bareAPI{func(string, string, []byte) ([]byte, int, bool) { return nil, 0, false }}, "MTEST1234"}
	if _, reason := fetchReceipt(net, "t1"); reason != "receipt_unavailable" {
		t.Errorf("transport: %q", reason)
	}
	if _, reason := fetchReceipt(receiptAPI(t, 200, receiptBody, nil), "demo-123"); reason != "receipt_not_found" {
		t.Errorf("a demo reference has no SumUp receipt: %q", reason)
	}
	if _, reason := fetchReceipt(receiptAPI(t, 200, receiptBody, nil), ""); reason != "receipt_not_found" {
		t.Errorf("blank ref: %q", reason)
	}
	noMerchant := merchAPI{receiptAPI(t, 200, receiptBody, nil).bareAPI, ""}
	if _, reason := fetchReceipt(noMerchant, "t1"); reason != "no_merchant_code" {
		t.Errorf("no merchant: %q", reason)
	}
}

func TestReceiptAnswerShape(t *testing.T) {
	var m map[string]any
	if err := json.Unmarshal(receiptAnswer(receiptCard{Last4: "4242", Scheme: "VISA"}, ""), &m); err != nil {
		t.Fatal(err)
	}
	card := m["card"].(map[string]any)
	if card["last4"] != "4242" || card["scheme"] != "VISA" || m["error"] != nil {
		t.Fatalf("%v", m)
	}
	if err := json.Unmarshal(receiptAnswer(receiptCard{}, "receipt_not_found"), &m); err != nil || m["error"] != "receipt_not_found" {
		t.Fatalf("%v", m)
	}
}
