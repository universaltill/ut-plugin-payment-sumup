package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Dark gate (v1.13.0): the capabilities (receipt hook, on-reader tip screen,
// SumUp Go checkout, reader pairing/settings card, readers op "list") are
// proven only against a fake built from SumUp's published docs, never against
// real SumUp, so they ship OFF behind one bool plugin setting a shop never
// sees on the settings screen. Off must be exactly v1.12.0.

func settingsOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// countingAPI fails the test's expectations by recording every call.
type countingAPI struct{ calls *int }

func (c countingAPI) call(string, string, []byte) ([]byte, int, bool) {
	*c.calls++
	return []byte(`{}`), 200, true
}
func (countingAPI) merchant() string { return fMerchant }

func TestCapsOptionsAreLegacyWhileThePreviewIsOff(t *testing.T) {
	caps := map[string]string{
		"sumup_tip_percents": "10,15,20",
		"sumup_tip_timeout":  "90",
		"sumup_reader_kind":  "go",
	}
	for _, flag := range []string{"", "false", "0", "off"} {
		m := map[string]string{capsFlagSetting: flag}
		for k, v := range caps {
			m[k] = v
		}
		got := capsOptions(settingsOf(m), "go")
		if got.readerKind != "solo" || got.tipRates != nil || got.tipTimeout != 0 || got.tipInvalid {
			t.Errorf("flag %q: options %+v, want the v1.12.0 Solo charge with no tip screen", flag, got)
		}
		if capsEnabled(settingsOf(m)) {
			t.Errorf("flag %q: capabilities must be off", flag)
		}
		if readersListOn(settingsOf(m), "list") {
			t.Errorf("flag %q: readers op list must stay v1.12.0 (not served)", flag)
		}
	}
}

func TestCapsOptionsFollowTheSettingsOnceThePreviewIsOn(t *testing.T) {
	m := map[string]string{capsFlagSetting: "true", "sumup_tip_percents": "20,10,15", "sumup_tip_timeout": "90", "sumup_reader_kind": "go"}
	got := capsOptions(settingsOf(m), "")
	if got.readerKind != "go" || len(got.tipRates) != 3 || got.tipRates[0] != 0.10 || got.tipTimeout != 90 || got.tipInvalid {
		t.Fatalf("options %+v", got)
	}
	if got := capsOptions(settingsOf(m), "solo"); got.readerKind != "solo" {
		t.Fatalf("the till's per-call reader_kind wins: %+v", got)
	}
	bad := capsOptions(settingsOf(map[string]string{capsFlagSetting: "true", "sumup_tip_percents": "10,10"}), "")
	if bad.tipRates != nil || !bad.tipInvalid {
		t.Fatalf("an invalid tip setting turns the tip screen off and says so: %+v", bad)
	}
	if !readersListOn(settingsOf(m), "list") || readersListOn(settingsOf(m), "state") {
		t.Fatal("op list is served only with the preview on, op state never by the list path")
	}
}

func TestReceiptHookAnswersNotEnabledWhileDark(t *testing.T) {
	calls := 0
	out := receiptHookAnswer(false, countingAPI{&calls}, "txn-1")
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if m["ok"] != false || m["error"] != "not_enabled" || calls != 0 {
		t.Fatalf("dark answer %s, %d SumUp calls", out, calls)
	}
	if out := receiptHookAnswer(true, countingAPI{&calls}, "txn-1"); calls != 1 || string(out) == string(capHookDark()) {
		t.Fatalf("with the preview on the receipt is fetched: %s, %d calls", out, calls)
	}
}

func TestSetupCardIsHiddenAndInertWhileDark(t *testing.T) {
	calls := 0
	kv := memKV{}
	c := &setupCtx{api: countingAPI{&calls}, kv: kv, now: func() time.Time { return time.Unix(1_800_000_000, 0) }, enabled: false}
	for _, ev := range []uiEvent{
		{Type: "ui.view.ask", View: setupView},
		{Type: "ui.action.ask", View: setupView, Action: "pair", Approved: true, Form: map[string]string{"pairing_code": "ABCD1234", "name": "Front"}},
		{Type: "ui.action.ask", View: setupView, Action: "unpair", Approved: true, Form: map[string]string{"reader": "rdr_X"}},
		{Type: "ui.action.ask", View: setupView, Action: "pair", Approved: false},
	} {
		out := c.answer(ev)
		if string(out) != `{"document":{"components":[],"version":1}}` {
			t.Errorf("%s/%s: dark card drew %s (an empty document hides it)", ev.Type, ev.Action, out)
		}
	}
	if calls != 0 {
		t.Fatalf("dark card called SumUp %d times", calls)
	}
	if len(kv) != 0 {
		t.Fatalf("dark card wrote storage: %v", kv)
	}
}

func TestManifestDeclaresTheDarkFlagOffAndHidden(t *testing.T) {
	var m struct {
		Settings []struct {
			Key      string `json:"key"`
			Type     string `json:"type"`
			Default  any    `json:"default_value"`
			ShowWhen *struct {
				Key string   `json:"key"`
				In  []string `json:"in"`
			} `json:"show_when"`
		} `json:"settings"`
	}
	readJSON(t, "../manifest.json", &m)
	byKey := map[string]int{}
	for i, s := range m.Settings {
		byKey[s.Key] = i
	}
	i, ok := byKey[capsFlagSetting]
	if !ok {
		t.Fatalf("%s not declared", capsFlagSetting)
	}
	s := m.Settings[i]
	// Untyped with "false": `"type": "bool"` is refused by tills before
	// v0.35.0 (isValidSettingType), where v1.12.0 still installs.
	if s.Type != "" || s.Default != "false" {
		t.Errorf("%s must be untyped with default \"false\": %+v", capsFlagSetting, s)
	}
	// Controller is a plain-text setting: a choice controller holding a value
	// outside its options (an old free-text currency) shows the field (core
	// showWhenHidden), a text controller never does.
	if s.ShowWhen == nil || s.ShowWhen.Key != "sumup_app_id" || len(s.ShowWhen.In) != 1 || s.ShowWhen.In[0] != "never" {
		t.Errorf("%s must never show on the settings screen: %+v", capsFlagSetting, s.ShowWhen)
	}
	for _, key := range []string{"sumup_tip_percents", "sumup_tip_timeout", "sumup_reader_kind"} {
		i, ok := byKey[key]
		if !ok {
			t.Errorf("%s not declared", key)
			continue
		}
		w := m.Settings[i].ShowWhen
		if w == nil || w.Key != capsFlagSetting || len(w.In) != 1 || w.In[0] != "true" {
			t.Errorf("%s must show only when %s is on: %+v", key, capsFlagSetting, w)
		}
	}
}

func TestDarkFlagControllerIsPlainText(t *testing.T) {
	var m struct {
		Settings []struct {
			Key  string `json:"key"`
			Type string `json:"type"`
		} `json:"settings"`
	}
	readJSON(t, "../manifest.json", &m)
	for _, s := range m.Settings {
		if s.Key == "sumup_app_id" {
			if s.Type != "" && s.Type != "text" {
				t.Fatalf("sumup_app_id controls the hidden flag and must stay plain text, got %q", s.Type)
			}
			return
		}
	}
	t.Fatal("sumup_app_id not declared")
}

// apiMakerCounting records every API the wiring builds.
func apiMakerCounting(made *int, calls *int) apiMaker {
	return func(apiKey, merchantCode string) sumupAPI {
		*made++
		return countingAPI{calls}
	}
}

var capsOnTheSide = map[string]string{
	"sumup_api_key": "k", "sumup_merchant_code": fMerchant,
	"sumup_tip_percents": "10,15,20", "sumup_tip_timeout": "90", "sumup_reader_kind": "go",
}

func withFlag(flag string) func(string) string {
	m := map[string]string{capsFlagSetting: flag}
	for k, v := range capsOnTheSide {
		m[k] = v
	}
	return settingsOf(m)
}

// v1.12.0's checkout body for this charge, byte for byte.
const v112CheckoutBody = `{"affiliate":{"app_id":"com.universaltill.pos","foreign_transaction_id":"ut-req-g-1700000000","key":"aff"},"total_amount":{"currency":"GBP","minor_unit":2,"value":1250}}`

func TestDarkAuthorizeSendsTheV112CheckoutBody(t *testing.T) {
	clk, f, kv := newWorld()
	base := chargeBase{api: f, clk: clk, kv: kv, affiliateKey: "aff", merchantCode: "M1", currency: "gbp",
		readerID: "rdr_1", requestID: "req-g", amount: 1250, start: clk.t}
	solo, goc, _ := planCharge(withFlag("false"), "go", base)
	if goc != nil || solo == nil {
		t.Fatalf("dark: Go checkout chosen (solo=%v go=%v)", solo != nil, goc != nil)
	}
	f.tapAt = time.Second
	runReader(t, solo, clk)
	if len(f.checkoutBodies) == 0 || string(f.checkoutBodies[0]) != v112CheckoutBody {
		t.Fatalf("dark checkout body:\n%s\nwant v1.12.0:\n%s", f.checkoutBodies, v112CheckoutBody)
	}
	// With the preview on, the same settings choose Go (and Solo would carry tips).
	if _, goc, _ := planCharge(withFlag("true"), "", base); goc == nil {
		t.Fatal("preview on: sumup_reader_kind=go must choose the Go checkout")
	}
	solo, _, _ = planCharge(withFlag("true"), "solo", base)
	if solo == nil || len(solo.tipRates) != 3 || solo.tipTimeout != 90 {
		t.Fatalf("preview on: tip screen missing: %+v", solo)
	}
}

func TestReadersHookDarkListIsV112(t *testing.T) {
	made, calls := 0, 0
	for _, flag := range []string{"", "false"} {
		out := readersHookAnswer(withFlag(flag), apiMakerCounting(&made, &calls), eventPayload{Op: "list"})
		if string(out) != `{"readers":[]}` || calls != 0 {
			t.Fatalf("flag %q: op list answered %s with %d SumUp calls, want v1.12.0's empty list", flag, out, calls)
		}
	}
	out := readersHookAnswer(settingsOf(map[string]string{capsFlagSetting: "true"}), apiMakerCounting(&made, &calls), eventPayload{Op: "state", Readers: []string{"rdr_1"}})
	if !strings.Contains(string(out), "no_api_key") || calls != 0 {
		t.Fatalf("no key: %s", out)
	}
}

func TestReceiptHookFromSettingsDarkBuildsNoAPI(t *testing.T) {
	made, calls := 0, 0
	out := receiptHookFromSettings(withFlag("false"), apiMakerCounting(&made, &calls), "txn-1")
	if string(out) != string(capHookDark()) || made != 0 || calls != 0 {
		t.Fatalf("dark receipt: %s, %d apis built, %d calls", out, made, calls)
	}
	receiptHookFromSettings(withFlag("true"), apiMakerCounting(&made, &calls), "txn-1")
	if made != 1 || calls != 1 {
		t.Fatalf("preview on: %d apis, %d calls", made, calls)
	}
}

func TestSetupFromSettingsDarkBuildsNoAPI(t *testing.T) {
	made, calls := 0, 0
	c := setupFromSettings(withFlag("false"), apiMakerCounting(&made, &calls), memKV{}, time.Now)
	if c.enabled || c.api != nil || made != 0 {
		t.Fatalf("dark setup card: enabled=%v api=%v made=%d", c.enabled, c.api != nil, made)
	}
	c = setupFromSettings(withFlag("true"), apiMakerCounting(&made, &calls), memKV{}, time.Now)
	if !c.enabled || c.api == nil {
		t.Fatal("preview on: the card must be live")
	}
}

// Every hook answers failures in the same {"ok":false,"error":...} shape.
func TestReceiptAnswerUsesTheSameShapeAsTheDarkAnswer(t *testing.T) {
	var m map[string]any
	_ = json.Unmarshal(receiptAnswer(receiptCard{}, "receipt_not_found"), &m)
	if m["ok"] != false || m["error"] != "receipt_not_found" {
		t.Fatalf("failure shape %v", m)
	}
	m = nil
	_ = json.Unmarshal(receiptAnswer(receiptCard{Last4: "4242"}, ""), &m)
	if m["ok"] != true || m["card"] == nil {
		t.Fatalf("success shape %v", m)
	}
}
