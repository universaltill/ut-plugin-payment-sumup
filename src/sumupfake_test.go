package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// loopSumUp is a loopback SumUp built from the DOCUMENTED API
// (developer.sumup.com, fetched 2026-12-17). It is not a recording. Routes:
// readers CRUD + status + settings, reader checkout (v0.1) and go-checkout
// (v0), transactions lookup (v2.1), receipts (v1.1), refunds (v1.0). Every id
// here is made up.

const fMerchant = "MTEST1234"

type fReader struct {
	ID, Name, Status, Model, Serial string
	State, Online                   string // status endpoint: IDLE/..., ONLINE/OFFLINE
	MenuLock                        bool
	Passcode                        string
}

type fTxn struct {
	ID, Code, Status, ClientID string
	Amount, Tip                int64
	Refunded                   int64
}

type fReq struct{ Method, Path, Query, Body string }

type loopSumUp struct {
	mu       sync.Mutex
	srv      *httptest.Server
	readers  map[string]*fReader
	order    []string
	pending  map[string]string // pairing code -> device serial
	txns     map[string]*fTxn  // by id
	receipts map[string]string // by txn id -> body
	reqs     []fReq
	// goReply scripts POST .../go-checkout: status and body.
	goStatus int
	goBody   string
	nextID   int
	// checkout (v0.1) capture
	lastCheckout map[string]any
	checkoutCode int
}

func newLoopSumUp(t *testing.T) *loopSumUp {
	f := &loopSumUp{readers: map[string]*fReader{}, pending: map[string]string{}, txns: map[string]*fTxn{},
		receipts: map[string]string{}, goStatus: 200, checkoutCode: 201}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *loopSumUp) api() merchAPI2 { return merchAPI2{httpSumUp{f.srv.URL}, fMerchant} }

// merchAPI2 is the host adapter's stand-in over real HTTP, with the merchant.
type merchAPI2 struct {
	httpSumUp
	code string
}

func (m merchAPI2) merchant() string { return m.code }

func (f *loopSumUp) addReader(name, status string) *fReader {
	f.nextID++
	id := "rdr_" + strings.Repeat("A", 20) + string(rune('0'+f.nextID/10)) + string(rune('0'+f.nextID%10)) + "TEST"
	r := &fReader{ID: id, Name: name, Status: status, Model: "solo", Serial: "SN-TEST-" + id[len(id)-6:], State: "IDLE", Online: "ONLINE"}
	f.readers[id] = r
	f.order = append(f.order, id)
	return r
}

func (f *loopSumUp) count(method, pathPart string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if r.Method == method && strings.Contains(r.Path, pathPart) {
			n++
		}
	}
	return n
}

func (f *loopSumUp) last() fReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1]
}

var readerRoute = regexp.MustCompile(`^/v0\.1/merchants/` + fMerchant + `/readers(?:/([A-Za-z0-9_-]+)(?:/(status|settings|checkout|terminate))?)?$`)

func (f *loopSumUp) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := io.ReadAll(r.Body)
	f.reqs = append(f.reqs, fReq{r.Method, r.URL.Path, r.URL.RawQuery, string(b)})
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	problem := func(code int, title string) {
		reply(code, map[string]any{"type": "https://x/err", "title": title, "status": code})
	}
	obj := func(rd *fReader) map[string]any {
		return map[string]any{"id": rd.ID, "name": rd.Name, "status": rd.Status,
			"device":     map[string]any{"identifier": rd.Serial, "model": rd.Model},
			"created_at": "2026-12-17T10:00:00Z", "updated_at": "2026-12-17T10:00:00Z"}
	}
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/v1.0/merchants/"+fMerchant+"/payments/") && strings.HasSuffix(p, "/refunds") && r.Method == "POST":
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/v1.0/merchants/"+fMerchant+"/payments/"), "/refunds")
		tx := f.txns[id]
		if tx == nil {
			problem(404, "Not Found")
			return
		}
		var req struct {
			Amount *int64 `json:"amount"`
		}
		_ = json.Unmarshal(b, &req)
		amt := tx.Amount - tx.Refunded
		if req.Amount != nil {
			amt = *req.Amount
		}
		if amt <= 0 {
			problem(400, "amount must be greater than zero.")
			return
		}
		if amt > tx.Amount-tx.Refunded {
			reply(422, map[string]any{"errors": []map[string]any{{"code": "INVALID_AMOUNT", "reason": "amount_too_high", "max_refundable_amount": tx.Amount - tx.Refunded}}})
			return
		}
		tx.Refunded += amt
		reply(201, map[string]any{})
	case strings.HasPrefix(p, "/v1.1/receipts/") && r.Method == "GET":
		id := strings.TrimPrefix(p, "/v1.1/receipts/")
		if r.URL.Query().Get("mid") != fMerchant {
			problem(400, "mid is required")
			return
		}
		body, ok := f.receipts[id]
		if !ok {
			reply(404, map[string]any{"message": "not found", "error_code": "NOT_FOUND"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	case p == "/v2.1/merchants/"+fMerchant+"/transactions" && r.Method == "GET":
		q := r.URL.Query()
		for _, tx := range f.txns {
			if (q.Get("id") != "" && q.Get("id") == tx.ID) || (q.Get("transaction_code") != "" && q.Get("transaction_code") == tx.Code) ||
				(q.Get("client_transaction_id") != "" && q.Get("client_transaction_id") == tx.ClientID) {
				reply(200, map[string]any{"id": tx.ID, "transaction_code": tx.Code, "status": tx.Status,
					"amount": float64(tx.Amount) / 100, "tip_amount": float64(tx.Tip) / 100, "currency": "GBP"})
				return
			}
		}
		reply(404, map[string]any{"error_code": "NOT_FOUND"})
	case strings.HasPrefix(p, "/v0/merchants/"+fMerchant+"/readers/") && strings.HasSuffix(p, "/go-checkout") && r.Method == "POST":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.goStatus)
		_, _ = w.Write([]byte(f.goBody))
	default:
		m := readerRoute.FindStringSubmatch(p)
		if m == nil {
			problem(404, "no route "+p)
			return
		}
		id, sub := m[1], m[2]
		switch {
		case id == "" && r.Method == "GET":
			items := []map[string]any{}
			for _, k := range f.order {
				if rd, ok := f.readers[k]; ok {
					items = append(items, obj(rd))
				}
			}
			reply(200, map[string]any{"items": items})
		case id == "" && r.Method == "POST":
			var req struct {
				PairingCode string `json:"pairing_code"`
				Name        string `json:"name"`
			}
			if json.Unmarshal(b, &req) != nil || len(req.PairingCode) < 8 || len(req.PairingCode) > 9 || req.Name == "" || len(req.Name) > 500 {
				problem(400, "invalid")
				return
			}
			serial, ok := f.pending[req.PairingCode]
			if !ok {
				problem(404, "There's no pending reader for the submitted pairing code.")
				return
			}
			delete(f.pending, req.PairingCode)
			rd := f.addReader(req.Name, "processing")
			rd.Serial = serial
			reply(201, obj(rd))
		default:
			rd := f.readers[id]
			if rd == nil {
				problem(404, "Requested resource couldn't be found.")
				return
			}
			switch {
			case sub == "" && r.Method == "GET":
				reply(200, obj(rd))
			case sub == "" && r.Method == "PATCH":
				var req struct {
					Name string `json:"name"`
				}
				_ = json.Unmarshal(b, &req)
				if len(req.Name) > 500 {
					problem(400, "name too long")
					return
				}
				if req.Name != "" {
					rd.Name = req.Name
				}
				reply(200, obj(rd))
			case sub == "" && r.Method == "DELETE":
				delete(f.readers, id)
				reply(200, nil)
			case sub == "status" && r.Method == "GET":
				reply(200, map[string]any{"data": map[string]any{"status": rd.Online, "state": rd.State, "firmware_version": "3.3.40.0"}})
			case sub == "settings" && r.Method == "GET":
				reply(200, map[string]any{"data": map[string]any{"menu_lock": map[string]any{"enabled": rd.MenuLock}}})
			case sub == "settings" && r.Method == "PATCH":
				var req struct {
					MenuLock *struct {
						Enabled  *bool  `json:"enabled"`
						Passcode string `json:"passcode"`
					} `json:"menu_lock"`
				}
				if json.Unmarshal(b, &req) != nil || req.MenuLock == nil || (req.MenuLock.Enabled == nil && req.MenuLock.Passcode == "") {
					problem(400, "The request body is malformed.")
					return
				}
				if rd.Online != "ONLINE" {
					reply(422, map[string]any{"type": "READER_OFFLINE", "detail": "The device is offline."})
					return
				}
				if req.MenuLock.Passcode != "" && !regexp.MustCompile(`^[0-9]{4}$`).MatchString(req.MenuLock.Passcode) {
					reply(422, map[string]any{"type": "INVALID", "detail": "passcode"})
					return
				}
				if req.MenuLock.Enabled != nil {
					if *req.MenuLock.Enabled && rd.Passcode == "" && req.MenuLock.Passcode == "" {
						reply(422, map[string]any{"type": "INVALID", "detail": "passcode needed"})
						return
					}
					rd.MenuLock = *req.MenuLock.Enabled
				}
				if req.MenuLock.Passcode != "" {
					rd.Passcode = req.MenuLock.Passcode
				}
				reply(200, map[string]any{"data": map[string]any{"menu_lock": map[string]any{"enabled": rd.MenuLock}, "status": "applied"}})
			case sub == "checkout" && r.Method == "POST":
				var req map[string]any
				_ = json.Unmarshal(b, &req)
				f.lastCheckout = req
				if f.checkoutCode != 201 {
					reply(f.checkoutCode, map[string]any{"errors": map[string]any{"type": "INVALID", "detail": "x"}})
					return
				}
				reply(201, map[string]any{"data": map[string]any{"client_transaction_id": "cl-1", "checkout_id": "co-1"}})
			default:
				problem(405, "method")
			}
		}
	}
}
