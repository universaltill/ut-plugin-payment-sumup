package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The setup card (slot payments.providers: Settings > Payments > Card
// readers) draws the paired readers and offers pair / rename / unpair /
// menu lock, each behind core's manager PIN (approve:"manager"). Direct
// custody: the plugin calls SumUp itself with the shop's key (see CLAUDE.md:
// moving to relay custody needs a cloud engine for SumUp). Form shapes follow
// core's pluginview (text, select, toggle, secret fields) [unverified: not run through
// core's validator from here].

type viewDoc struct {
	Document struct {
		Version    int              `json:"version"`
		Refresh    map[string]int   `json:"refresh"`
		Components []map[string]any `json:"components"`
	} `json:"document"`
}

func setupFor(f *loopSumUp) (*setupCtx, memKV) {
	kv := memKV{}
	return &setupCtx{api: f.api(), kv: kv, now: func() time.Time { return time.Unix(1_800_000_000, 0) }, enabled: true}, kv
}

func render(t *testing.T, c *setupCtx, typ, action string, approved bool, form map[string]string) viewDoc {
	t.Helper()
	out := c.answer(uiEvent{Type: typ, View: setupView, Action: action, Approved: approved, Form: form})
	var d viewDoc
	if err := json.Unmarshal(out, &d); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return d
}

func find(d viewDoc, typ, action string) map[string]any {
	for _, c := range d.Document.Components {
		if c["type"] == typ && (action == "" || c["action"] == action) {
			return c
		}
	}
	return nil
}

func TestSetupViewIgnoresOtherViews(t *testing.T) {
	f := newLoopSumUp(t)
	c, _ := setupFor(f)
	out := c.answer(uiEvent{Type: "ui.view.ask", View: "someone.else"})
	if string(out) != `{"document":{"components":[],"version":1}}` {
		t.Fatalf("%s", out)
	}
}

func TestSetupViewNotConfiguredShowsOnlyANotice(t *testing.T) {
	c := &setupCtx{api: nil, kv: memKV{}, now: time.Now, enabled: true}
	d := render(t, c, "ui.view.ask", "", false, nil)
	if find(d, "notice", "") == nil || find(d, "form", "pair") != nil {
		t.Fatalf("%+v", d)
	}
}

func TestSetupViewListsReadersAndOffersTheForms(t *testing.T) {
	f := newLoopSumUp(t)
	a := f.addReader("Front", "paired")
	c, _ := setupFor(f)
	d := render(t, c, "ui.view.ask", "", false, nil)
	tbl := find(d, "table", "")
	if tbl == nil {
		t.Fatalf("no table: %+v", d)
	}
	rows := tbl["rows"].([]any)
	if len(rows) != 1 || rows[0].([]any)[0] != "Front" {
		t.Fatalf("%v", rows)
	}
	if strings.Contains(mustJSON(d), "SN-TEST") || strings.Contains(mustJSON(d), a.Serial) {
		t.Fatalf("serial in the document")
	}
	for _, act := range []string{"pair", "rename", "unpair", "menu_lock"} {
		fm := find(d, "form", act)
		if fm == nil {
			t.Fatalf("no %s form", act)
		}
		if fm["approve"] != "manager" || fm["approve_summary"] == nil {
			t.Fatalf("%s must carry the manager approval: %v", act, fm)
		}
	}
	if d.Document.Refresh != nil {
		t.Fatalf("nothing is pending: no refresh, got %v", d.Document.Refresh)
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestSetupViewWithoutReadersOffersOnlyPairing(t *testing.T) {
	f := newLoopSumUp(t)
	c, _ := setupFor(f)
	d := render(t, c, "ui.view.ask", "", false, nil)
	if find(d, "form", "pair") == nil || find(d, "form", "rename") != nil || find(d, "form", "unpair") != nil {
		t.Fatalf("%+v", d)
	}
}

func TestSetupViewRefreshesWhileAReaderConfirms(t *testing.T) {
	f := newLoopSumUp(t)
	f.addReader("New", "processing")
	c, _ := setupFor(f)
	d := render(t, c, "ui.view.ask", "", false, nil)
	if d.Document.Refresh["every_s"] != 3 {
		t.Fatalf("%v", d.Document.Refresh)
	}
}

func TestSetupPairNeedsApprovalAndWorks(t *testing.T) {
	f := newLoopSumUp(t)
	f.pending["ABCD2345"] = "SN-9"
	c, kv := setupFor(f)
	form := map[string]string{"pairing_code": "ABCD2345", "name": "Counter"}
	d := render(t, c, "ui.action.ask", "pair", false, form)
	if len(f.readers) != 0 || f.count("POST", "/readers") != 0 {
		t.Fatal("paired without the manager PIN")
	}
	if !strings.Contains(mustJSON(d), "notice.not_approved") {
		t.Fatalf("%s", mustJSON(d))
	}
	render(t, c, "ui.action.ask", "pair", true, form)
	if len(f.readers) != 1 {
		t.Fatal("not paired")
	}
	if strings.Contains(strings.Join(kvValues(kv), " "), "ABCD2345") {
		t.Fatalf("the pairing code must not be stored: %v", kv)
	}
}

func kvValues(kv memKV) []string {
	var v []string
	for _, x := range kv {
		v = append(v, x)
	}
	return v
}

func TestSetupPairFailureShowsAFixedNotice(t *testing.T) {
	f := newLoopSumUp(t)
	c, _ := setupFor(f)
	d := render(t, c, "ui.action.ask", "pair", true, map[string]string{"pairing_code": "ZZZZ9999", "name": "x"})
	if !strings.Contains(mustJSON(d), "notice.pairing_code_not_found") {
		t.Fatalf("%s", mustJSON(d))
	}
	d = render(t, c, "ui.action.ask", "pair", true, map[string]string{"pairing_code": "bad", "name": "x"})
	if !strings.Contains(mustJSON(d), "notice.pairing_code_invalid") {
		t.Fatalf("%s", mustJSON(d))
	}
}

func TestSetupRenameUnpairMenuLock(t *testing.T) {
	f := newLoopSumUp(t)
	r := f.addReader("Front", "paired")
	c, _ := setupFor(f)
	render(t, c, "ui.action.ask", "rename", true, map[string]string{"reader": r.ID, "name": "Bar"})
	if f.readers[r.ID].Name != "Bar" {
		t.Fatal("not renamed")
	}
	render(t, c, "ui.action.ask", "menu_lock", true, map[string]string{"reader": r.ID, "enabled": "on", "passcode": "4821"})
	if !f.readers[r.ID].MenuLock {
		t.Fatal("menu lock not set")
	}
	// A reader id that the list does not contain is never sent to SumUp.
	n := len(f.reqs)
	render(t, c, "ui.action.ask", "unpair", true, map[string]string{"reader": "rdr_NOTMINE"})
	for _, rq := range f.reqs[n:] {
		if rq.Method == "DELETE" {
			t.Fatalf("deleted a reader that is not in the merchant's list: %+v", rq)
		}
	}
	render(t, c, "ui.action.ask", "unpair", true, map[string]string{"reader": r.ID})
	if f.readers[r.ID] != nil {
		t.Fatal("not unpaired")
	}
}

func TestSetupNoticeExpiresAndPasscodeIsNeverEchoed(t *testing.T) {
	f := newLoopSumUp(t)
	r := f.addReader("Front", "paired")
	c, _ := setupFor(f)
	d := render(t, c, "ui.action.ask", "menu_lock", true, map[string]string{"reader": r.ID, "enabled": "on", "passcode": "abcd"})
	if strings.Contains(mustJSON(d), "abcd") || !strings.Contains(mustJSON(d), "notice.invalid_passcode") {
		t.Fatalf("%s", mustJSON(d))
	}
	later := &setupCtx{api: c.api, kv: c.kv, now: func() time.Time { return time.Unix(1_800_000_000+120, 0) }, enabled: true}
	d = render(t, later, "ui.view.ask", "", false, nil)
	if strings.Contains(mustJSON(d), "notice.") {
		t.Fatalf("a notice must fade: %s", mustJSON(d))
	}
}

// Reader states are the plugin's locale keys, never hard-coded English (a
// table cell is plain text, so each state gets its own captioned table).
func TestSetupViewStatesAreLocaleKeys(t *testing.T) {
	f := newLoopSumUp(t)
	f.addReader("Front", "paired")
	f.addReader("New", "processing")
	c, _ := setupFor(f)
	d := render(t, c, "ui.view.ask", "", false, nil)
	raw, _ := json.Marshal(d)
	for _, en := range []string{"Paired", "Confirm on the reader", "Expired", "Unknown"} {
		if strings.Contains(string(raw), `"`+en+`"`) {
			t.Errorf("hard-coded state %q in %s", en, raw)
		}
	}
	for _, k := range []string{"payment_sumup.setup.state.paired", "payment_sumup.setup.state.processing"} {
		if !strings.Contains(string(raw), k) {
			t.Errorf("state key %s missing", k)
		}
	}
	var en map[string]string
	readJSON(t, "../locales/en.json", &en)
	for _, st := range []string{"paired", "processing", "expired", "unknown"} {
		if en["payment_sumup.setup.state."+st] == "" {
			t.Errorf("locales/en.json lacks payment_sumup.setup.state.%s", st)
		}
	}
}
