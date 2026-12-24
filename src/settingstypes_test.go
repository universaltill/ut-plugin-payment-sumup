package main

import (
	"encoding/json"
	"os/exec"
	"testing"
	"time"
)

// The documented answers of the reader settings calls (developer.sumup.com/
// api/readers/update-settings and get-settings, read 2026-12-24). The type is
// a short upper-case word or the last part of a problem URL.
func TestSettingsRefusalsHaveTheirOwnText(t *testing.T) {
	var en map[string]string
	readJSON(t, "../locales/en.json", &en)
	off := false
	for _, c := range []struct {
		status     int
		body, want string
	}{
		{422, `{"type":"READER_OFFLINE"}`, "reader_offline"},
		{422, `{"errors":{"type":"READER_OFFLINE"}}`, "reader_offline"},
		{422, `{"type":"https://developer.sumup.com/problem/reader-offline"}`, "reader_offline"},
		{422, `{"type":"UNSUPPORTED_DEVICE_MODEL"}`, "unsupported_model"},
		{422, `{"type":"https://developer.sumup.com/problem/unsupported-device-model"}`, "unsupported_model"},
		{422, `{"type":"UNSUPPORTED_FIRMWARE_VERSION"}`, "unsupported_firmware"},
		{422, `{"type":"READER_ACTION_FAILED"}`, "reader_action_failed"},
		{504, `{"type":"READER_ACTION_TIMEOUT"}`, "reader_action_timeout"},
		{422, `{"title":"x"}`, "settings_unsupported"},
		{500, ``, "network_error"},
	} {
		api := merchAPI{bareAPI{func(string, string, []byte) ([]byte, int, bool) { return []byte(c.body), c.status, true }}, fMerchant}
		id := "rdr_AAAAAAAAAAAAAAAAAAAA01TEST"
		if got := setMenuLock(api, id, &off, ""); got != c.want {
			t.Errorf("PATCH %d %s: %q want %q", c.status, c.body, got, c.want)
		}
		if _, got := getMenuLock(api, id); got != c.want {
			t.Errorf("GET %d %s: %q want %q", c.status, c.body, got, c.want)
		}
		if noticeCodeFor(c.want) != c.want || en["payment_sumup.setup.notice."+c.want] == "" {
			t.Errorf("%s has no text", c.want)
		}
	}
}

// Core gives the readers hook about 3 s in all.
func TestListBudgetFitsTheTillsThreeSeconds(t *testing.T) {
	if listBudget > 2*time.Second {
		t.Fatalf("listBudget %s", listBudget)
	}
}

// Every notice the card can show has a text.
func TestEverySetupNoticeHasAText(t *testing.T) {
	var en map[string]string
	readJSON(t, "../locales/en.json", &en)
	for _, c := range setupNotices {
		if en["payment_sumup.setup.notice."+c] == "" {
			t.Errorf("%s", c)
		}
	}
}

// The setup card lives in setup-manifest.json until every till in use accepts
// it; scripts/setup-manifest.py makes the manifest of the debug bundle.
func TestSetupManifestMergesToADeclaredCard(t *testing.T) {
	out, err := exec.Command("python3", "../scripts/setup-manifest.py", "../manifest.json", "../setup-manifest.json").Output()
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		MinPOSVersion string   `json:"min_pos_version"`
		Permissions   []string `json:"permissions"`
		Entries       []struct{ Type, Key, Label, View, Slot, Route string }
		Hooks         []struct{ Event, Action string }
		Settings      []struct {
			Key     string `json:"key"`
			Default any    `json:"default_value"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	var en map[string]string
	readJSON(t, "../locales/en.json", &en)
	page := false
	for _, e := range m.Entries {
		if e.Type == "page" {
			page = e.View == setupView && e.Slot == "payments.providers" && en[e.Label] != ""
		}
	}
	has := map[string]bool{}
	for _, h := range m.Hooks {
		has[h.Event] = true
	}
	for _, p := range m.Permissions {
		has[p] = true
	}
	if !page || !has["ui.view.ask"] || !has["ui.action.ask"] || !has["ui:page"] || !has["ui:slot:payments.providers"] || !has["payment.sumup.authorize"] || m.MinPOSVersion != "0.43.0" {
		t.Fatalf("page=%v %v min=%s", page, has, m.MinPOSVersion)
	}
	for _, s := range m.Settings {
		if s.Key == capsFlagSetting && s.Default != "true" {
			t.Errorf("the debug bundle shows the card: the preview must be on, got %v", s.Default)
		}
	}
}

func TestManifestDeclaresWaitCancelAndTheRefundSwitch(t *testing.T) {
	var m struct {
		Entries []struct {
			Type   string         `json:"type"`
			Config map[string]any `json:"config"`
		} `json:"entries"`
		Hooks    []struct{ Event, Action string } `json:"hooks"`
		Settings []struct {
			Key      string `json:"key"`
			Default  any    `json:"default_value"`
			ShowWhen struct {
				In []string `json:"in"`
			} `json:"show_when"`
		} `json:"settings"`
	}
	readJSON(t, "../manifest.json", &m)
	if m.Entries[0].Config["authorize_wait_seconds"] != 285.0 {
		t.Errorf("config %v", m.Entries[0].Config)
	}
	cancel, legacy, status := false, false, false
	for _, h := range m.Hooks {
		status = status || h.Event == "payment.sumup.status" && h.Action == "sumup.status"
		cancel = cancel || h.Event == "payment.sumup.cancel" && h.Action == "sumup.cancel"
	}
	for _, s := range m.Settings {
		if s.Key == refundLegacySetting {
			legacy = s.Default == "false" && len(s.ShowWhen.In) == 1 && s.ShowWhen.In[0] == "never"
		}
	}
	if !cancel || !legacy || !status {
		t.Errorf("cancel hook %v, hidden refund setting off %v", cancel, legacy)
	}
}
