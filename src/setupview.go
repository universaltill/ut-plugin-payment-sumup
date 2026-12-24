package main

// The SumUp setup card for slot payments.providers (Settings > Payments > Card
// readers; manager gate, main/standalone till only: core enforces both). The
// plugin answers ui.view.ask / ui.action.ask with a view document (version 1).
// Every change (pair, rename, unpair, menu lock) is a form carrying
// approve:"manager": core asks the manager PIN first and only then asks us, with
// payload.approved set. We still refuse an action that arrives without it.
//
// Custody: DIRECT. The shop's SumUp API key is a plugin secret on the till (as
// it has been since v1.0); this card calls SumUp with it. Keeping no secret on
// the till would need relay custody (as the Teya/Dojo plugins use), which
// needs a SumUp engine in ut-cloud that does not exist yet. Every call goes
// through the sumupAPI seam, so a relay adapter could replace hostSumUp
// without touching this file.
//
// What is drawn: per reader state, a caption (locale key) and a table of
// those readers (name, model + last four characters of the serial), then the
// forms. No pairing code, PIN or
// serial is stored or logged; a notice (one fixed code) fades after a minute.

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	setupView      = "com.universaltill.payment-sumup.setup"
	setupNoticeKey = "setup_notice" // ONE bounded storage key
	noticeTTL      = int64(60)
	pairRefreshS   = 3
	idleRefreshS   = 10 // after a failed look: try again
)

// setupNotices: each has payment_sumup.setup.notice.<code>.
var setupNotices = []string{"not_approved", "not_configured", "no_merchant_code", "invalid_api_key", "pairing_code_invalid",
	"pairing_code_not_found", "reader_not_pending", "invalid_name", "invalid_reader", "reader_not_found", "reader_offline",
	"settings_unsupported", "unsupported_model", "unsupported_firmware", "reader_action_failed", "reader_action_timeout", "invalid_passcode", "network_error", "not_permitted", "request_rejected", "failed",
	"paired", "renamed", "unpaired", "menu_lock_saved"}

type uiEvent struct {
	Type     string
	View     string
	Action   string
	Approved bool
	Form     map[string]string
}

func parseUIEvent(raw []byte) uiEvent {
	var e struct {
		Type    string `json:"type"`
		Payload struct {
			View     string         `json:"view"`
			Action   string         `json:"action"`
			Form     map[string]any `json:"form"`
			Approved *struct {
				By string `json:"by"`
			} `json:"approved"`
		} `json:"payload"`
	}
	_ = json.Unmarshal(raw, &e)
	form := map[string]string{}
	for k, v := range e.Payload.Form {
		switch x := v.(type) {
		case string:
			form[k] = x
		case bool:
			form[k] = fmt.Sprint(x)
		case float64:
			form[k] = fmt.Sprint(x)
		}
	}
	return uiEvent{Type: e.Type, View: e.Payload.View, Action: e.Payload.Action, Form: form,
		Approved: e.Payload.Approved != nil && e.Payload.Approved.By != ""}
}

type setupCtx struct {
	api     sumupAPI // nil = no key configured
	kv      kvStore
	now     func() time.Time
	enabled bool // the capabilities preview (darkgate.go)
}

type setupNotice struct {
	Code string `json:"code"`
	At   int64  `json:"at"`
}

type component = map[string]any

func tKey(k string) map[string]string { return map[string]string{"key": "payment_sumup.setup." + k} }
func tLit(s string) map[string]string { return map[string]string{"literal": s} }

func docJSON(comps []component, refresh int) []byte {
	if comps == nil {
		comps = []component{}
	}
	d := map[string]any{"version": 1, "components": comps}
	if refresh > 0 && len(comps) > 0 {
		d["refresh"] = map[string]int{"every_s": refresh}
	}
	b, _ := json.Marshal(map[string]any{"document": d})
	return b
}

func (c *setupCtx) loadNotice() (code string) {
	var n setupNotice
	_ = json.Unmarshal([]byte(c.kv.get(setupNoticeKey)), &n)
	if n.Code == "" || c.now().Unix()-n.At > noticeTTL {
		return ""
	}
	return n.Code
}

func (c *setupCtx) say(code string) {
	known := false
	for _, k := range setupNotices {
		if k == code {
			known = true
		}
	}
	if !known {
		code = "failed"
	}
	b, _ := json.Marshal(setupNotice{Code: code, At: c.now().Unix()})
	if err := c.kv.put(setupNoticeKey, b); err != nil {
		logf("sumup setup: could not keep the notice: %v", err)
	}
}

func approval(f component, summaryKey string) component {
	f["approve"] = "manager"
	f["approve_summary"] = tKey(summaryKey)
	return f
}

func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

func (c *setupCtx) answer(ev uiEvent) []byte {
	// Dark (darkgate.go): an empty document hides the card; nothing is asked
	// of SumUp and nothing is stored.
	if !c.enabled || ev.View != setupView {
		return docJSON(nil, 0)
	}
	if ev.Type == "ui.action.ask" {
		c.act(ev)
	}
	return c.render()
}

// act runs one form. Reader ids must be in the merchant's own list: an id the
// list does not contain is never sent to SumUp.
func (c *setupCtx) act(ev uiEvent) {
	if !ev.Approved {
		c.say("not_approved")
		return
	}
	if c.api == nil {
		c.say("not_configured")
		return
	}
	known := func(id string) bool {
		rows, reason := listReaders(c.api)
		if reason != "" {
			c.say(reason)
			return false
		}
		for _, r := range rows {
			if r.ID == id {
				return true
			}
		}
		c.say("reader_not_found")
		return false
	}
	done := func(reason, ok string) {
		if reason != "" {
			c.say(reason)
			return
		}
		c.say(ok)
	}
	f := ev.Form
	switch ev.Action {
	case "pair":
		_, reason := pairReader(c.api, f["pairing_code"], f["name"])
		done(reason, "paired")
	case "rename":
		if known(f["reader"]) {
			done(renameReader(c.api, f["reader"], f["name"]), "renamed")
		}
	case "unpair":
		if known(f["reader"]) {
			done(unpairReader(c.api, f["reader"]), "unpaired")
		}
	case "menu_lock":
		if known(f["reader"]) {
			on := truthy(f["enabled"])
			done(setMenuLock(c.api, f["reader"], &on, strings.TrimSpace(f["passcode"])), "menu_lock_saved")
		}
	default:
		c.say("failed")
	}
}

func (c *setupCtx) render() []byte {
	var comps []component
	if code := c.loadNotice(); code != "" {
		level := "error"
		if code == "paired" || code == "renamed" || code == "unpaired" || code == "menu_lock_saved" {
			level = "info"
		}
		comps = append(comps, component{"type": "notice", "level": level, "text": tKey("notice." + code)})
	}
	if c.api == nil {
		comps = append(comps, component{"type": "notice", "level": "error", "text": tKey("notice.not_configured")})
		return docJSON(comps, 0)
	}
	rows, reason := listReaders(c.api)
	if reason != "" {
		comps = append(comps, component{"type": "notice", "level": "error", "text": tKey("notice." + noticeCodeFor(reason))})
		return docJSON(comps, idleRefreshS)
	}
	pending := false
	byState := map[string][][]any{}
	var opts []map[string]any
	for _, r := range rows {
		if r.Status == "processing" {
			pending = true
		}
		who := r.Model
		if r.SerialTail != "" {
			who += " …" + r.SerialTail
		}
		st := stateKey(r.Status)
		byState[st] = append(byState[st], []any{r.Name, who})
		if r.Status == "paired" {
			opts = append(opts, map[string]any{"value": r.ID, "label": tLit(r.Name)})
		}
	}
	// A table cell is plain text, so the state is a caption above its own
	// table (a locale key), never an English word in a cell.
	for _, st := range setupStates {
		if len(byState[st]) == 0 {
			continue
		}
		comps = append(comps, component{"type": "text", "text": tKey("state." + st)},
			component{"type": "table",
				"columns": []map[string]any{{"label": tKey("col.name"), "kind": "text"}, {"label": tKey("col.reader"), "kind": "text"}},
				"rows":    byState[st]})
	}
	if len(rows) == 0 {
		comps = append(comps, component{"type": "text", "text": tKey("no_readers")})
	}
	comps = append(comps, component{"type": "text", "text": tKey("pair_help")},
		approval(component{"type": "form", "action": "pair", "submit": tKey("pair.submit"), "fields": []component{
			{"name": "pairing_code", "label": tKey("pair.code"), "kind": "text", "required": true},
			{"name": "name", "label": tKey("pair.name"), "kind": "text", "required": true},
		}}, "approve_pair"))
	if len(opts) > 0 {
		sel := func() component {
			return component{"name": "reader", "label": tKey("field.reader"), "kind": "select", "required": true, "options": opts}
		}
		comps = append(comps,
			approval(component{"type": "form", "action": "rename", "submit": tKey("rename.submit"), "fields": []component{
				sel(), {"name": "name", "label": tKey("pair.name"), "kind": "text", "required": true}}}, "approve_rename"),
			approval(component{"type": "form", "action": "menu_lock", "submit": tKey("menu_lock.submit"), "fields": []component{
				sel(), {"name": "enabled", "label": tKey("menu_lock.enabled"), "kind": "toggle"},
				{"name": "passcode", "label": tKey("menu_lock.passcode"), "kind": "secret"}}}, "approve_menu_lock"),
			component{"type": "text", "text": tKey("unpair_help")},
			approval(component{"type": "form", "action": "unpair", "submit": tKey("unpair.submit"), "fields": []component{sel()}}, "approve_unpair"))
	}
	refresh := 0
	if pending {
		refresh = pairRefreshS
	}
	return docJSON(comps, refresh)
}

// setupStates are the captions, in drawing order; each has
// payment_sumup.setup.state.<state>.
var setupStates = []string{"paired", "processing", "expired", "unknown"}

// stateKey maps SumUp's reader status to one of setupStates.
func stateKey(s string) string {
	switch s {
	case "paired", "processing", "expired":
		return s
	}
	return "unknown"
}

func noticeCodeFor(reason string) string {
	for _, k := range setupNotices {
		if k == reason {
			return reason
		}
	}
	return "failed"
}
