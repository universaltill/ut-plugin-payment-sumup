package main

import (
	"strings"
	"testing"
	"time"
)

// Reader pairing and management (ut-docs#8555, #8556) against the loopback
// SumUp built from the documented API. Pair = POST /readers {pairing_code,
// name}; list = GET /readers {items}; rename = PATCH; unpair = DELETE (200);
// settings = menu_lock only (the documented schema has no tipping setting).

func TestPairReaderHappyPath(t *testing.T) {
	f := newLoopSumUp(t)
	f.pending["ABCD2345"] = "SN-1"
	r, reason := pairReader(f.api(), "ABCD2345", "Counter reader")
	if reason != "" {
		t.Fatal(reason)
	}
	if r.Name != "Counter reader" || r.Status != "processing" || !strings.HasPrefix(r.ID, "rdr_") {
		t.Fatalf("%+v", r)
	}
	if got := f.last(); got.Method != "POST" || got.Path != "/v0.1/merchants/"+fMerchant+"/readers" ||
		got.Body != `{"name":"Counter reader","pairing_code":"ABCD2345"}` {
		t.Fatalf("request %+v", got)
	}
	// A 9-character code is valid too.
	f.pending["ABCD23456"] = "SN-2"
	if _, reason := pairReader(f.api(), "ABCD23456", "Second"); reason != "" {
		t.Fatal(reason)
	}
}

func TestPairReaderValidatesBeforeAnyCall(t *testing.T) {
	f := newLoopSumUp(t)
	for _, c := range []struct{ code, name, want string }{
		{"short", "x", "pairing_code_invalid"},
		{"ABCD23456789", "x", "pairing_code_invalid"},
		{"ABCD 234", "x", "pairing_code_invalid"},
		{"ABCD2345", "", "invalid_name"},
		{"ABCD2345", "   ", "invalid_name"},
		{"ABCD2345", strings.Repeat("n", 501), "invalid_name"},
	} {
		if _, reason := pairReader(f.api(), c.code, c.name); reason != c.want {
			t.Errorf("%q/%q: %q want %q", c.code, c.name, reason, c.want)
		}
	}
	if len(f.reqs) != 0 {
		t.Fatalf("no request may go out for invalid input: %+v", f.reqs)
	}
}

func TestPairReaderSumUpAnswers(t *testing.T) {
	f := newLoopSumUp(t)
	if _, reason := pairReader(f.api(), "ZZZZ9999", "x"); reason != "pairing_code_not_found" {
		t.Fatalf("404: %q", reason)
	}
	// 409: the reader is not pending any more.
	conflict := merchAPI{bareAPI{func(string, string, []byte) ([]byte, int, bool) { return []byte(`{"title":"x"}`), 409, true }}, fMerchant}
	if _, reason := pairReader(conflict, "ABCD2345", "x"); reason != "reader_not_pending" {
		t.Fatalf("409: %q", reason)
	}
	down := merchAPI{bareAPI{func(string, string, []byte) ([]byte, int, bool) { return nil, 0, false }}, fMerchant}
	if _, reason := pairReader(down, "ABCD2345", "x"); reason != "network_error" {
		t.Fatalf("transport: %q", reason)
	}
}

func TestListReaders(t *testing.T) {
	f := newLoopSumUp(t)
	a := f.addReader("Front", "paired")
	f.addReader("New one", "processing")
	f.addReader("Old", "expired")
	rows, reason := listReaders(f.api())
	if reason != "" || len(rows) != 3 {
		t.Fatalf("%v %q", rows, reason)
	}
	if rows[0].ID != a.ID || rows[0].Name != "Front" || rows[0].Status != "paired" || rows[0].Model != "solo" {
		t.Fatalf("%+v", rows[0])
	}
	// The serial number never leaves the plugin whole: only a short tail.
	if strings.Contains(rows[0].SerialTail, "SN-TEST") || len(rows[0].SerialTail) > 4 {
		t.Fatalf("serial tail %q", rows[0].SerialTail)
	}
}

func TestListReadersIgnoresUnusableRowsAndCaps(t *testing.T) {
	api := merchAPI{bareAPI{func(string, string, []byte) ([]byte, int, bool) {
		items := []string{`{"id":"bad/id","name":"x","status":"paired","device":{"model":"solo"}}`}
		for i := 0; i < 40; i++ {
			items = append(items, `{"id":"rdr_`+strings.Repeat("A", 20)+string(rune('A'+i%26))+string(rune('a'+i/26))+`","name":"n","status":"paired","device":{"model":"solo"}}`)
		}
		return []byte(`{"items":[` + strings.Join(items, ",") + `]}`), 200, true
	}}, fMerchant}
	rows, _ := listReaders(api)
	if len(rows) != maxStateReaders {
		t.Fatalf("%d rows, want cap %d and the malformed id dropped", len(rows), maxStateReaders)
	}
	for _, r := range rows {
		if !validReaderID(r.ID) {
			t.Fatalf("bad id kept: %q", r.ID)
		}
	}
}

func TestRenameAndUnpair(t *testing.T) {
	f := newLoopSumUp(t)
	r := f.addReader("Front", "paired")
	if reason := renameReader(f.api(), r.ID, "Back bar"); reason != "" || f.readers[r.ID].Name != "Back bar" {
		t.Fatalf("rename: %q", reason)
	}
	if got := f.last(); got.Method != "PATCH" || got.Body != `{"name":"Back bar"}` {
		t.Fatalf("%+v", got)
	}
	if reason := renameReader(f.api(), r.ID, ""); reason != "invalid_name" {
		t.Fatalf("blank: %q", reason)
	}
	if reason := renameReader(f.api(), "rdr_NOPE", "x"); reason != "reader_not_found" {
		t.Fatalf("404: %q", reason)
	}
	if reason := renameReader(f.api(), "../x", "x"); reason != "invalid_reader" {
		t.Fatalf("bad id: %q", reason)
	}
	if reason := unpairReader(f.api(), r.ID); reason != "" || f.readers[r.ID] != nil {
		t.Fatalf("unpair: %q", reason)
	}
	if reason := unpairReader(f.api(), r.ID); reason != "reader_not_found" {
		t.Fatalf("second unpair: %q", reason)
	}
	if got := f.last(); got.Method != "DELETE" {
		t.Fatalf("%+v", got)
	}
}

func TestMenuLock(t *testing.T) {
	f := newLoopSumUp(t)
	r := f.addReader("Front", "paired")
	on := true
	if reason := setMenuLock(f.api(), r.ID, &on, ""); reason != "invalid_passcode" {
		t.Fatalf("enabling without a PIN must be refused locally when SumUp holds none: %q", reason)
	}
	if reason := setMenuLock(f.api(), r.ID, &on, "12ab"); reason != "invalid_passcode" {
		t.Fatalf("%q", reason)
	}
	if f.count("PATCH", "/settings") != 0 {
		t.Fatal("an invalid PIN must not reach SumUp")
	}
	if reason := setMenuLock(f.api(), r.ID, &on, "4821"); reason != "" || !f.readers[r.ID].MenuLock {
		t.Fatalf("enable: %q", reason)
	}
	if got := f.last(); got.Body != `{"menu_lock":{"enabled":true,"passcode":"4821"}}` {
		t.Fatalf("body %s", got.Body)
	}
	enabled, reason := getMenuLock(f.api(), r.ID)
	if reason != "" || !enabled {
		t.Fatalf("get: %v %q", enabled, reason)
	}
	off := false
	if reason := setMenuLock(f.api(), r.ID, &off, ""); reason != "" || f.readers[r.ID].MenuLock {
		t.Fatalf("disable: %q", reason)
	}
	f.readers[r.ID].Online = "OFFLINE"
	if reason := setMenuLock(f.api(), r.ID, &off, ""); reason != "reader_offline" {
		t.Fatalf("offline: %q", reason)
	}
	// 422 for another reason (model/firmware): a fixed code, SumUp's text unread.
	bad := merchAPI{bareAPI{func(string, string, []byte) ([]byte, int, bool) {
		return []byte(`{"type":"UNSUPPORTED","detail":"firmware 1.2 rdr_SECRETSECRETSECRET"}`), 422, true
	}}, fMerchant}
	if reason := setMenuLock(bad, r.ID, &off, ""); reason != "settings_unsupported" {
		t.Fatalf("%q", reason)
	}
}

func TestMenuLockPasscodeNeverReturnedOrLogged(t *testing.T) {
	logs := captureLog(t)
	f := newLoopSumUp(t)
	r := f.addReader("Front", "paired")
	on := true
	setMenuLock(f.api(), r.ID, &on, "4821")
	getMenuLock(f.api(), r.ID)
	for _, l := range *logs {
		if strings.Contains(l, "4821") || strings.Contains(l, r.ID) {
			t.Fatalf("log leaks: %q", l)
		}
	}
}

func TestReadersHookListOp(t *testing.T) {
	f := newLoopSumUp(t)
	a := f.addReader("Front", "paired")
	f.addReader("Pending", "processing")
	b := f.addReader("Back", "paired")
	f.readers[b.ID].State = "WAITING_FOR_CARD"
	out := string(readersListAnswer(f.api(), time.Now))
	if !strings.Contains(out, `"reader_id":"`+a.ID+`"`) || !strings.Contains(out, `"label":"Front"`) || !strings.Contains(out, `"state":"ready"`) {
		t.Fatalf("%s", out)
	}
	if strings.Contains(out, "Pending") {
		t.Fatalf("an unpaired reader must not be offered: %s", out)
	}
	if !strings.Contains(out, `"state":"busy"`) {
		t.Fatalf("%s", out)
	}
	if strings.Contains(out, "SN-") || strings.Contains(out, "serial") {
		t.Fatalf("serial leaks: %s", out)
	}
}

// The list makes one status call per paired reader; past listBudget the rest
// are offered as "unknown" (still selectable) with no further call.
func TestReadersListStopsStatusCallsAtTheBudget(t *testing.T) {
	f := newLoopSumUp(t)
	for i := 0; i < 5; i++ {
		f.addReader("R", "paired")
	}
	now := time.Unix(1_800_000_000, 0)
	clock := func() time.Time { now = now.Add(listBudget / 2); return now }
	out := string(readersListAnswer(f.api(), clock))
	if n := f.count("GET", "/status"); n >= 5 {
		t.Fatalf("%d status calls past the budget", n)
	}
	if strings.Count(out, `"reader_id"`) != 5 || !strings.Contains(out, `"state":"unknown"`) {
		t.Fatalf("every paired reader is still offered: %s", out)
	}
}
