package main

// Dark gate (v1.13.0). The capabilities ported here (receipt hook
// payment.sumup.receipt, the on-reader tip screen, the SumUp Go checkout,
// the reader pairing/settings card and the readers hook's op "list") are
// proven only against a fake built from SumUp's published docs
// (sumupfake_test.go), never against real SumUp, so they ship OFF behind one
// plugin setting, untyped with default "false" (a "bool" type is refused by
// tills before v0.35.0), that the settings screen never shows (show_when on
// the plain-text sumup_app_id in ["never"]; a choice controller holding a
// value outside its options would show it). Turning it on is a setting write
// of "true" for that shop, no new release.
//
// Off means exactly the v1.12.0 behaviour: authorize ignores
// sumup_tip_percents / sumup_tip_timeout / sumup_reader_kind and the
// payload's reader_kind (Solo checkout, no tip_rates); the readers hook
// answers op "list" as v1.12.0 did; the receipt hook answers
// {"ok":false,"error":"not_enabled"} with no SumUp call; the setup card
// answers an empty document (core hides it) with no SumUp call and no
// storage write.

const capsFlagSetting = "sumup_capabilities_preview"

// capsOpts are the authorize path's capability options.
type capsOpts struct {
	readerKind string    // "solo" (v1.12.0) or "go"
	tipRates   []float64 // nil = no tip screen requested (v1.12.0)
	tipTimeout int
	tipInvalid bool // sumup_tip_percents is set but unusable: tip screen off, logged
}

// capsEnabled: the preview flag is on.
func capsEnabled(get func(string) string) bool { return truthy(get(capsFlagSetting)) }

// capsOptions reads the capability settings, or the v1.12.0 Solo charge with
// no tip screen while the preview is off.
func capsOptions(get func(string) string, payloadKind string) capsOpts {
	if !capsEnabled(get) {
		return capsOpts{readerKind: "solo"}
	}
	o := capsOpts{readerKind: chooseReaderKind(payloadKind, get("sumup_reader_kind"))}
	rates, st := parseTipRates(get("sumup_tip_percents"))
	if st == tipRatesOK {
		o.tipRates, o.tipTimeout = rates, parseTipTimeout(get("sumup_tip_timeout"))
	}
	o.tipInvalid = st == tipRatesInvalid
	return o
}

// readersListOn: the readers hook serves op "list" only with the preview on.
func readersListOn(get func(string) string, op string) bool {
	return op == "list" && capsEnabled(get)
}

// capHookDark is a capability hook's answer while the preview is off.
func capHookDark() []byte { return []byte(`{"ok":false,"error":"not_enabled"}`) }

// receiptHookAnswer is payment.sumup.receipt's stdout JSON. api is nil when
// no API key is set.
func receiptHookAnswer(enabled bool, api sumupAPI, ref string) []byte {
	if !enabled {
		return capHookDark()
	}
	if api == nil {
		return receiptAnswer(receiptCard{}, "no_api_key")
	}
	r, reason := fetchReceipt(api, ref)
	return receiptAnswer(r, reason)
}
