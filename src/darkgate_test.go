package main

import (
	"encoding/json"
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
	if s.Type != "bool" || s.Default != false {
		t.Errorf("%s must be a bool defaulting to false: %+v", capsFlagSetting, s)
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
