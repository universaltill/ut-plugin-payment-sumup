package main

// Reader pairing and management from the till (ut-docs#8555, #8556). Sources
// (developer.sumup.com, fetched 2026-12-17):
//   POST   /v0.1/merchants/{m}/readers            {pairing_code (8-9 alnum), name (<=500), metadata?}  201 reader
//          404 no pending reader for the code; 409 reader not pending
//   GET    /v0.1/merchants/{m}/readers            {items:[reader]}
//   PATCH  /v0.1/merchants/{m}/readers/{id}       {name?, metadata?}  200 reader; 403; 404
//   DELETE /v0.1/merchants/{m}/readers/{id}       200 empty; 404
//   GET/PATCH .../readers/{id}/settings           ONLY menu_lock {enabled, passcode ^[0-9]{4}$}; 422 offline/unsupported
// reader = {id (30 chars), name, status unknown|processing|paired|expired,
//           device{identifier, model solo|virtual-solo}, created_at, updated_at}.
// The documented settings schema has NO tipping setting: tips ride on the
// checkout (tip_rates), see tips.go.
//
// Security: every id/code/name is validated before any call; SumUp's problem
// text is never read; the pairing code, the PIN and the serial number are never
// logged and the serial never leaves this file whole (last 4 characters only).

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var pairingCodeRe = regexp.MustCompile(`^[A-Za-z0-9]{8,9}$`)
var passcodeRe = regexp.MustCompile(`^[0-9]{4}$`)

const maxReaderName = 500

// listBudget bounds the readers op "list" (sequential status calls): the till
// gives the hook about 3 s in all.
const listBudget = 1500 * time.Millisecond

type pairedReader struct {
	ID         string
	Name       string
	Status     string // unknown | processing | paired | expired
	Model      string
	SerialTail string
}

func readersBase(code string) string { return "/v0.1/merchants/" + url.PathEscape(code) + "/readers" }

type rawReader struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Device struct {
		Identifier string `json:"identifier"`
		Model      string `json:"model"`
	} `json:"device"`
}

func toPaired(r rawReader) (pairedReader, bool) {
	if !validReaderID(r.ID) {
		return pairedReader{}, false
	}
	tail := ""
	if id := []rune(r.Device.Identifier); len(id) >= 4 {
		tail = string(id[len(id)-4:])
	}
	return pairedReader{ID: r.ID, Name: cleanName(r.Name), Status: cleanPrintable(r.Status, 16),
		Model: cleanPrintable(r.Device.Model, 24), SerialTail: cleanPrintable(tail, 4)}, true
}

// cleanName keeps a reader's display name printable (it is shown on screen).
func cleanName(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		if n++; n >= 64 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func validName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > maxReaderName {
		return "", false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return s, true
}

// readerAdminDecline maps a SumUp status of a reader call to a fixed code.
func readerAdminDecline(status int) string {
	switch status {
	case 400:
		return "request_rejected"
	case 401:
		return "invalid_api_key"
	case 403:
		return "not_permitted"
	case 404:
		return "reader_not_found"
	case 409:
		return "reader_not_pending"
	case 422:
		return "reader_unprocessable"
	}
	return "request_failed"
}

func adminCall(api sumupAPI, method, path string, body []byte) ([]byte, string) {
	b, status, ok := api.call(method, path, body)
	switch {
	case !ok || status >= 500:
		return b, "network_error"
	case status < 200 || status >= 300:
		return b, readerAdminDecline(status)
	}
	return b, ""
}

func needMerchant(api sumupAPI) (string, string) {
	code := merchantOf(api)
	if !validMerchantCode(code) {
		return "", "no_merchant_code"
	}
	return code, ""
}

// listReaders is at most maxStateReaders readers in any pairing state (the
// setup card).
func listReaders(api sumupAPI) ([]pairedReader, string) {
	rows, reason := allReaders(api)
	if len(rows) > maxStateReaders {
		rows = rows[:maxStateReaders]
	}
	return rows, reason
}

func allReaders(api sumupAPI) ([]pairedReader, string) {
	code, reason := needMerchant(api)
	if reason != "" {
		return nil, reason
	}
	b, reason := adminCall(api, "GET", readersBase(code), nil)
	if reason != "" {
		return nil, reason
	}
	var out struct {
		Items json.RawMessage `json:"items"`
	}
	var items []rawReader // null = none; a missing field is not an answer
	if json.Unmarshal(b, &out) != nil || out.Items == nil || json.Unmarshal(out.Items, &items) != nil {
		return nil, "request_failed"
	}
	rows := []pairedReader{}
	for _, it := range items {
		if p, ok := toPaired(it); ok {
			rows = append(rows, p)
		}
	}
	return rows, ""
}

func pairReader(api sumupAPI, pairingCode, name string) (pairedReader, string) {
	pairingCode = strings.TrimSpace(pairingCode)
	if !pairingCodeRe.MatchString(pairingCode) {
		return pairedReader{}, "pairing_code_invalid"
	}
	name, ok := validName(name)
	if !ok {
		return pairedReader{}, "invalid_name"
	}
	code, reason := needMerchant(api)
	if reason != "" {
		return pairedReader{}, reason
	}
	body, _ := json.Marshal(map[string]string{"pairing_code": pairingCode, "name": name})
	b, status, okc := api.call("POST", readersBase(code), body)
	switch {
	case !okc || status >= 500:
		return pairedReader{}, "network_error"
	case status == 404:
		return pairedReader{}, "pairing_code_not_found"
	case status < 200 || status >= 300:
		return pairedReader{}, readerAdminDecline(status)
	}
	var r rawReader
	if json.Unmarshal(b, &r) != nil {
		return pairedReader{}, "request_failed"
	}
	p, ok := toPaired(r)
	if !ok {
		return pairedReader{}, "request_failed"
	}
	logf("sumup: reader pairing started")
	return p, ""
}

func renameReader(api sumupAPI, id, name string) string {
	if !validReaderID(id) {
		return declineInvalidReader
	}
	name, ok := validName(name)
	if !ok {
		return "invalid_name"
	}
	code, reason := needMerchant(api)
	if reason != "" {
		return reason
	}
	body, _ := json.Marshal(map[string]string{"name": name})
	_, reason = adminCall(api, "PATCH", readersBase(code)+"/"+id, body)
	return reason
}

func unpairReader(api sumupAPI, id string) string {
	if !validReaderID(id) {
		return declineInvalidReader
	}
	code, reason := needMerchant(api)
	if reason != "" {
		return reason
	}
	_, reason = adminCall(api, "DELETE", readersBase(code)+"/"+id, nil)
	if reason == "" {
		logf("sumup: reader unpaired")
	}
	return reason
}

// getMenuLock reads only whether the lock is on; the passcode field, if SumUp
// returns it, is never decoded.
func getMenuLock(api sumupAPI, id string) (enabled bool, reason string) {
	if !validReaderID(id) {
		return false, declineInvalidReader
	}
	code, reason := needMerchant(api)
	if reason != "" {
		return false, reason
	}
	b, reason := adminCall(api, "GET", readersBase(code)+"/"+id+"/settings", nil)
	if reason != "" {
		return false, settingsReason(reason, b)
	}
	var out struct {
		Data struct {
			MenuLock struct {
				Enabled bool `json:"enabled"`
			} `json:"menu_lock"`
		} `json:"data"`
	}
	if json.Unmarshal(b, &out) != nil {
		return false, "request_failed"
	}
	return out.Data.MenuLock.Enabled, ""
}

// settingsReason refines a refused settings call from the machine-readable
// `type` only, never from the text.
func settingsReason(reason string, body []byte) string {
	if reason != "reader_unprocessable" && reason != "network_error" {
		return reason
	}
	_, typ := readerStartDecline(422, body)
	switch typ {
	case "READER_OFFLINE":
		return "reader_offline"
	case "UNSUPPORTED_DEVICE_MODEL":
		return "unsupported_model"
	case "UNSUPPORTED_FIRMWARE_VERSION":
		return "unsupported_firmware"
	case "READER_ACTION_FAILED":
		return "reader_action_failed"
	case "READER_ACTION_TIMEOUT":
		return "reader_action_timeout"
	}
	if reason == "network_error" {
		return reason
	}
	return "settings_unsupported"
}

// setMenuLock turns the reader's menu lock on or off and/or sets its 4-digit
// PIN. Enabling needs a PIN in the same request (SumUp: "When enabling menu
// lock on a reader without a PIN, include a four-digit passcode"); we cannot
// know whether SumUp holds one, so enabling without a PIN is refused here.
func setMenuLock(api sumupAPI, id string, enabled *bool, passcode string) string {
	if !validReaderID(id) {
		return declineInvalidReader
	}
	if enabled == nil && passcode == "" {
		return "request_rejected"
	}
	if passcode != "" && !passcodeRe.MatchString(passcode) {
		return "invalid_passcode"
	}
	if enabled != nil && *enabled && passcode == "" {
		return "invalid_passcode"
	}
	code, reason := needMerchant(api)
	if reason != "" {
		return reason
	}
	lock := map[string]any{}
	if enabled != nil {
		lock["enabled"] = *enabled
	}
	if passcode != "" {
		lock["passcode"] = passcode
	}
	body, _ := json.Marshal(map[string]any{"menu_lock": lock})
	b, reason := adminCall(api, "PATCH", readersBase(code)+"/"+id+"/settings", body)
	if reason != "" {
		return settingsReason(reason, b)
	}
	return ""
}

type listedReader struct {
	ReaderID string `json:"reader_id"`
	Label    string `json:"label"`
	State    string `json:"state"`
	Status   string `json:"status,omitempty"` // online | offline, for the till's Find readers
}

// onlineWord is a reader state in the words of the till's Find readers; ""
// when SumUp did not say.
func onlineWord(state string) string {
	switch state {
	case "ready", "busy":
		return "online"
	case "offline":
		return "offline"
	}
	return ""
}

// listError is why there is no list, in codes the till has its own text for
// (ut-docs#8943). Without one the till says that the account has no readers.
func listError(reason string) string {
	switch reason {
	case "":
		return ""
	case "no_api_key", "no_merchant_code":
		return "no_secret_key" // the till: no card account is connected yet
	case "invalid_api_key":
		return "invalid_secret_key"
	case "network_error":
		return "network_error"
	}
	return "sumup_error"
}

func listAnswerJSON(rows []listedReader, reason string) []byte {
	m := map[string]any{"readers": rows}
	if e := listError(reason); e != "" {
		m["error"] = e
	}
	b, _ := json.Marshal(m)
	return b
}

// readersListAnswer is the readers hook's op "list" (the core Card readers
// page offers each paired reader without typing an id; same op Teya answers).
// Only paired readers; the state comes from the status endpoint, anything
// unclear is "unknown" (still selectable). No serial number.
//
// Calls are sequential (1 list + up to maxStateReaders status calls), so no
// status call starts once listBudget has passed since the hook began: the
// remaining readers are offered as "unknown" instead.
//
// A test shop's till adds the only ready or busy reader by itself (core
// internal/cardreaders/autoadd.go). When one state is not known, that could be
// the wrong machine, so then every `state` is "unknown"; `status` keeps what is
// known.
//
// It offers one reader more than the till reads, so the till knows that the
// list is cut.
func readersListAnswer(api sumupAPI, now func() time.Time) []byte {
	start := now()
	rows := []listedReader{}
	paired, reason := allReaders(api)
	if reason == "" {
		code, known := merchantOf(api), true
		for _, r := range paired {
			if r.Status != "paired" {
				continue
			}
			if len(rows) > maxStateReaders {
				break
			}
			state := "unknown"
			if now().Sub(start) < listBudget {
				state = oneReaderState(api, code, r.ID).State
			}
			known = known && state != "unknown"
			rows = append(rows, listedReader{ReaderID: r.ID, Label: r.Name, State: state, Status: onlineWord(state)})
		}
		for i := range rows {
			if !known {
				rows[i].State = "unknown"
			}
		}
	}
	return listAnswerJSON(rows, reason)
}
