package main

import "testing"

// The manifest declares what core calls. v1.13.0 adds the receipt hook (dark
// behind sumup_capabilities_preview, darkgate.go).
//
// The reader setup card (setupview.go) is NOT declared yet: a page entry with
// slot payments.providers and the permission ui:slot:payments.providers are
// refused by the manifest validator of every till older than 0.43.0 (the slot
// joined core's closed list there), and tills do not enforce min_pos_version
// today, so declaring them would make this update fail to install on those
// tills. The card is wired and tested in code (dark: empty document) and is
// declared in a later release, once the preview is proven on real SumUp.
func TestManifestDeclaresHooksAndKeepsOlderTillsInstallable(t *testing.T) {
	var m struct {
		Countries     []string `json:"countries"`
		Markets       []string `json:"markets"`
		Permissions   []string `json:"permissions"`
		MinPOSVersion string   `json:"min_pos_version"`
		Entries       []struct {
			Type, Key, View, Slot, Route string
		} `json:"entries"`
		Hooks []struct{ Event, Action string } `json:"hooks"`
	}
	readJSON(t, "../manifest.json", &m)
	hooks := map[string]string{}
	for _, h := range m.Hooks {
		hooks[h.Event] = h.Action
	}
	for ev, act := range map[string]string{
		"payment.sumup.authorize": "sumup.authorize", "payment.sumup.refund": "sumup.refund",
		"payment.sumup.readers": "sumup.readers", "payment.sumup.receipt": "sumup.receipt",
	} {
		if hooks[ev] != act {
			t.Errorf("hook %s = %q, want %q", ev, hooks[ev], act)
		}
	}
	for _, ev := range []string{"ui.view.ask", "ui.action.ask"} {
		if _, ok := hooks[ev]; ok {
			t.Errorf("hook %s declared: the setup card is not declared until the preview is proven", ev)
		}
	}
	for _, e := range m.Entries {
		if e.Slot != "" {
			t.Errorf("entry %q declares slot %q: tills older than 0.43.0 refuse the manifest", e.Key, e.Slot)
		}
	}
	for _, p := range m.Permissions {
		if p == "ui:slot:payments.providers" || p == "ui:page" {
			t.Errorf("permission %s declared: not needed while the setup card is undeclared", p)
		}
	}
	if m.MinPOSVersion != "0.36.3" {
		t.Errorf("min_pos_version = %q: the dark release needs nothing newer than v1.12.0's 0.36.3", m.MinPOSVersion)
	}
	// SumUp already serves shops outside GB: no country limit.
	if len(m.Countries) != 0 || len(m.Markets) != 0 {
		t.Errorf("countries %v markets %v: SumUp must stay unrestricted", m.Countries, m.Markets)
	}
}

// Tills before v0.35.0 accept only untyped, choice and secret settings
// (isValidSettingType); v1.12.0 installs there and min_pos_version is not
// enforced, so a newer type would break the update on those tills.
func TestEverySettingTypeInstallsOnOlderTills(t *testing.T) {
	var m struct {
		Settings []struct {
			Key  string `json:"key"`
			Type string `json:"type"`
		} `json:"settings"`
	}
	readJSON(t, "../manifest.json", &m)
	for _, s := range m.Settings {
		switch s.Type {
		case "", "choice", "secret":
		default:
			t.Errorf("setting %s has type %q: tills before v0.35.0 refuse it", s.Key, s.Type)
		}
	}
}
