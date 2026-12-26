package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Op "list" of payment.sumup.readers for every shop (ut-docs#8943): the till's
// Find readers. Proven in the SumUp sandbox on 2026-12-26.

type listAPI struct {
	body   string
	status int
	down   bool
	code   string
	calls  *int
}

func (l listAPI) call(method, path string, _ []byte) ([]byte, int, bool) {
	*l.calls++
	if l.down {
		return nil, 0, false
	}
	if strings.HasSuffix(path, "/status") {
		return []byte(`{"data":{"status":"ONLINE","state":"IDLE"}}`), 200, true
	}
	return []byte(l.body), l.status, true
}
func (l listAPI) merchant() string { return l.code }

type listAnswer struct {
	Readers []struct {
		ID     string `json:"reader_id"`
		State  string `json:"state"`
		Status string `json:"status"`
	} `json:"readers"`
	Error string `json:"error"`
}

func askList(t *testing.T, key string, api listAPI) listAnswer {
	t.Helper()
	n := 0
	api.calls = &n
	out := readersHookAnswer(settingsOf(map[string]string{"sumup_api_key": key, "sumup_merchant_code": api.code}),
		func(string, string) sumupAPI { return api }, eventPayload{Op: "list"})
	var a listAnswer
	if err := json.Unmarshal(out, &a); err != nil || a.Readers == nil {
		t.Fatalf("answer %s: %v", out, err)
	}
	if key == "" && n != 0 {
		t.Fatalf("%d SumUp calls without a key", n)
	}
	return a
}

const onePaired = `{"items":[{"id":"rdr_A","name":"Counter","status":"paired"}]}`

func TestFindReadersWorksWithThePreviewOff(t *testing.T) {
	a := askList(t, "k", listAPI{body: onePaired, status: 200, code: fMerchant})
	if len(a.Readers) != 1 || a.Readers[0].ID != "rdr_A" || a.Readers[0].State != "ready" || a.Error != "" {
		t.Fatalf("%+v", a)
	}
}

// The till shows Online / Offline from `status`, the picker's word is `state`.
func TestFindReadersSaysOnlineAndOffline(t *testing.T) {
	for state, want := range map[string]string{"ready": "online", "busy": "online", "offline": "offline", "unknown": ""} {
		if got := onlineWord(state); got != want {
			t.Errorf("%s: %q, want %q", state, got, want)
		}
	}
	a := askList(t, "k", listAPI{body: onePaired, status: 200, code: fMerchant})
	if len(a.Readers) != 1 || a.Readers[0].Status != "online" {
		t.Fatalf("%+v", a)
	}
}

// An empty list without a reason means one thing only: SumUp has no paired
// reader. Codes are the till's known ones (internal/cardreaders/listinfo.go).
func TestFindReadersSaysWhyThereIsNoList(t *testing.T) {
	for name, c := range map[string]struct {
		key  string
		api  listAPI
		want string
	}{
		"none paired":      {"k", listAPI{body: `{"items":[]}`, status: 200, code: fMerchant}, ""},
		"no key":           {"", listAPI{code: fMerchant}, "no_secret_key"},
		"no merchant code": {"k", listAPI{}, "no_secret_key"},
		"bad merchant":     {"k", listAPI{code: "a/b"}, "no_secret_key"},
		"wrong key":        {"k", listAPI{body: `{}`, status: 401, code: fMerchant}, "invalid_secret_key"},
		"not allowed":      {"k", listAPI{body: `{}`, status: 403, code: fMerchant}, "sumup_error"},
		"wrong merchant":   {"k", listAPI{body: `{}`, status: 404, code: fMerchant}, "sumup_error"},
		"SumUp is down":    {"k", listAPI{body: `{}`, status: 503, code: fMerchant}, "network_error"},
		"no network":       {"k", listAPI{down: true, code: fMerchant}, "network_error"},
		"unreadable":       {"k", listAPI{body: `<html>`, status: 200, code: fMerchant}, "sumup_error"},
		"no items":         {"k", listAPI{body: `{}`, status: 200, code: fMerchant}, "sumup_error"},
	} {
		if a := askList(t, c.key, c.api); a.Error != c.want || len(a.Readers) != 0 {
			t.Errorf("%s: %+v, want error %q", name, a, c.want)
		}
	}
}

// Readers that are not paired take no place, and a 17th row tells the till
// that the list is cut (it then never adds "the only online reader").
func TestFindReadersCountsPairedReadersOnly(t *testing.T) {
	var rows []string
	for i := 0; i < 20; i++ {
		rows = append(rows, fmt.Sprintf(`{"id":"rdr_x%d","name":"old","status":"expired"}`, i))
	}
	for i := 0; i < 30; i++ {
		rows = append(rows, fmt.Sprintf(`{"id":"rdr_p%d","name":"R","status":"paired"}`, i))
	}
	a := askList(t, "k", listAPI{body: `{"items":[` + strings.Join(rows, ",") + `]}`, status: 200, code: fMerchant})
	if len(a.Readers) != maxStateReaders+1 || a.Readers[0].ID != "rdr_p0" {
		t.Fatalf("%d readers: %+v", len(a.Readers), a.Readers)
	}
}

// The till reads at most 8 KB: the longest names must fit.
func TestFindReadersAnswerFitsTheTillsLimit(t *testing.T) {
	var rows []string
	for i := 0; i < 20; i++ {
		rows = append(rows, fmt.Sprintf(`{"id":"rdr_%s%02d","name":%q,"status":"paired"}`, strings.Repeat("A", 58), i, strings.Repeat("😀", 200)))
	}
	n := 0
	out := readersListAnswer(listAPI{body: `{"items":[` + strings.Join(rows, ",") + `]}`, status: 200, code: fMerchant, calls: &n}, time.Now)
	if len(out) > 8<<10 {
		t.Fatalf("%d bytes", len(out))
	}
}

const twoPaired = `{"items":[{"id":"rdr_A","name":"A","status":"paired"},{"id":"rdr_B","name":"B","status":"paired"}]}`

// statusBAPI answers for rdr_B's state with the given HTTP code.
type statusBAPI struct {
	listAPI
	codeB int
}

func (s statusBAPI) call(method, path string, body []byte) ([]byte, int, bool) {
	if strings.HasSuffix(path, "/rdr_B/status") && s.codeB != 200 {
		return []byte(`{}`), s.codeB, true
	}
	return s.listAPI.call(method, path, body)
}

// A test shop's till adds "the only reader that is on" by itself, from
// `state`. With one reader unknown nobody knows which is the only one, so no
// row may claim it. `status` keeps what is known, for the manager.
func TestAPartlyKnownListNamesNoOnlyReader(t *testing.T) {
	for name, c := range map[string]struct {
		codeB int
		step  time.Duration
	}{"slow line": {200, 800 * time.Millisecond}, "one state fails": {500, 0}} {
		n := 0
		now := time.Unix(1_800_000_000, 0)
		clock := func() time.Time { now = now.Add(c.step); return now }
		out := readersListAnswer(statusBAPI{listAPI{body: twoPaired, status: 200, code: fMerchant, calls: &n}, c.codeB}, clock)
		var a listAnswer
		if err := json.Unmarshal(out, &a); err != nil || len(a.Readers) != 2 {
			t.Fatalf("%s: %s", name, out)
		}
		for _, r := range a.Readers {
			if r.State != "unknown" {
				t.Errorf("%s: %s is %q in a partly known list", name, r.ID, r.State)
			}
		}
		if a.Readers[0].Status != "online" || a.Readers[1].Status != "" {
			t.Errorf("%s: status %+v", name, a.Readers)
		}
	}
	a := askList(t, "k", listAPI{body: twoPaired, status: 200, code: fMerchant})
	if a.Readers[0].State != "ready" || a.Readers[1].State != "ready" {
		t.Errorf("fully known: %+v", a.Readers)
	}
}

func TestFindReadersTakesNullAsNone(t *testing.T) {
	if a := askList(t, "k", listAPI{body: `{"items":null}`, status: 200, code: fMerchant}); a.Error != "" || len(a.Readers) != 0 {
		t.Fatalf("%+v", a)
	}
}
