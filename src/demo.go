// No //go:build tag, for the same reason as convert.go: the no-reader
// decision has no host-function dependency, so it is unit-testable under a
// plain `go test` as well as the wasip1 build (ut-docs#3057).
package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// demoAuthorize is the authorize outcome when no reader id is available (no per-call `reader_id`, and the legacy hidden
// `sumup_reader_id` setting is empty).
// SumUp has no synchronous online charge a till can confirm inside one
// blocking call (README "Design note"), so the no-reader path is a test
// mode, never a real payment: no network call, and the same deterministic
// contract as ut-plugin-payment-demo — minor units ending 13 decline, 99
// time out (decline), anything else approves. manifest.json's description
// must say the same; demo_test.go pins both.
func demoAuthorize(amount int64) (approved bool, code string) {
	switch amount % 100 {
	case 13:
		return false, "demo_declined"
	case 99:
		return false, "demo_timeout"
	default:
		return true, fmt.Sprintf("demo-%d", amount)
	}
}

// testModeSetting is the explicit switch for demo behaviour (ut-docs#6599):
// no reader or key alone never turns a real till into a demo one.
const testModeSetting = "sumup_test_mode"

func isTestMode(v string) bool { return strings.EqualFold(strings.TrimSpace(v), "on") }

// demoRefPrefix marks a reference the demo path made: nothing real behind it.
const demoRefPrefix = "demo-"

// authorizeMode decides how an authorize runs: "demo" only when test mode is
// explicitly on; otherwise a reader and an API key are required and a missing
// one is a decline (never a silent approve).
func authorizeMode(test bool, apiKey, readerID string) (mode, decline string) {
	switch {
	case test:
		return "demo", ""
	case apiKey == "":
		return "", "no_api_key"
	case readerID == "":
		return "", "no_reader"
	}
	return "reader", ""
}

// declineAnswer is the stdout JSON of a declined authorize. The till reads
// decline_code from it on the non-zero exit (outcome_unknown must reach it).
func declineAnswer(amount int64, currency, reason string) []byte {
	b, _ := json.Marshal(declineFields(amount, currency, reason))
	return b
}

// declineAnswerWith adds not_charged: true when SumUp proved that no try of
// this request took money.
func declineAnswerWith(amount int64, currency, reason string, notCharged bool) []byte {
	b, _ := json.Marshal(declineFieldsWith(amount, currency, reason, notCharged))
	return b
}

func declineFieldsWith(amount int64, currency, reason string, notCharged bool) map[string]any {
	m := declineFields(amount, currency, reason)
	if notCharged {
		m["not_charged"] = true // a real boolean; an older till ignores it
	}
	return m
}

func declineFields(amount int64, currency, reason string) map[string]any {
	return map[string]any{
		"provider": "sumup", "amount": amount, "currency": currency,
		"outcome": "declined", "decline_code": reason,
	}
}

// demoSale answers an authorize in test mode. A real payment of this sale that
// is still open stays open: test mode may have been switched on after it.
func demoSale(kv kvStore, requestID string, amount int64) (authCode, declined string) {
	if earlySaleCode(kv, requestID, "") != "" {
		return "", "outcome_unknown"
	}
	ok, code := demoAuthorize(amount)
	if ok {
		return code, ""
	}
	return "", code
}
