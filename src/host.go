package main

// Host-facing plumbing, untagged so `go test` covers it (ut-docs#6438). main.go
// (wasip1 only) wires the real host functions to these interfaces; the tests
// wire fakes that enforce the REAL host limits (1,024 storage keys, 128 B key,
// 64 KiB value; blob names, quota).

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// kvStore is plugin storage. put reports the host's refusal (for example -4
// when a NEW key would be the 1,025th): callers log it, never ignore it.
type kvStore interface {
	get(k string) string
	put(k string, v []byte) error
}

// blobStore is the blob:own file store (wasm_blob.go in universal-till).
// get reports found=false for "no such blob" and an error for anything else.
type blobStore interface {
	get(name string) (data []byte, found bool, err error)
	put(name string, b []byte) error
	del(name string) error // no error when there is no such blob
	list() ([]string, error)
}

// blobNames reads the host's blob_list answer: [{"name":...,"size":N},...].
func blobNames(raw []byte) ([]string, error) {
	var l []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, fmt.Errorf("blob_list: %v", err)
	}
	out := make([]string, len(l))
	for i, e := range l {
		out[i] = e.Name
	}
	return out, nil
}

// logHook is set by main.go to the host's log_write; tests capture it.
var logHook func(msg string)

func logf(format string, args ...any) {
	if logHook != nil {
		logHook(fmt.Sprintf(format, args...))
	}
}

// readGrow calls a host read (which fills dst and returns the FULL length of
// the value) with a 4 KiB buffer and, if the value is longer, once more with a
// buffer of exactly that length. Values reach 64 KiB (the storage cap), so a
// fixed 4 KiB buffer silently dropped any larger one (ut-docs#6438).
func readGrow(call func(dst []byte) int32) (string, int32) {
	buf := make([]byte, 4096)
	n := call(buf)
	if n < 0 {
		return "", n
	}
	if int(n) > len(buf) {
		buf = make([]byte, n)
		n = call(buf)
		if n < 0 {
			return "", n
		}
		if int(n) > len(buf) {
			return "", -1
		}
	}
	return string(buf[:n]), n
}

// overflowKV is the plugin's storage with a fallback: a till already at the
// host's 1,024-key cap cannot create ANY new key, so a write the storage
// refuses goes to the blob "kv2-<key>". That file, when it is there, is the
// newest value: it is read first and removed by the next write that storage
// takes. "kv-<key>" is the file of v1.13.0 and older, which was only read when
// storage had nothing. It only carries the few fixed keys (last_txn, attempts).
type overflowKV struct {
	raw   kvStore
	blobs blobStore
}

func (o overflowKV) file(name string) string {
	if o.blobs == nil {
		return ""
	}
	b, found, err := o.blobs.get(name)
	if err != nil || !found {
		return ""
	}
	return string(b)
}

func (o overflowKV) get(k string) string {
	return firstNonEmpty(o.file("kv2-"+k), o.raw.get(k), o.file("kv-"+k))
}

// versions: every stored value of k (v1.13.0 could leave an older one beside
// the newest).
func (o overflowKV) versions(k string) []string {
	return []string{o.file("kv2-" + k), o.raw.get(k), o.file("kv-" + k)}
}

func (o overflowKV) put(k string, v []byte) error {
	err := o.raw.put(k, v)
	if o.blobs == nil {
		return err
	}
	if err == nil {
		if o.file("kv2-"+k) == "" || o.blobs.del("kv2-"+k) == nil {
			return nil
		}
	}
	if berr := o.blobs.put("kv2-"+k, v); berr != nil {
		return fmt.Errorf("storage: %v; blob: %v", err, berr)
	}
	return nil
}

// origPayment is one leg of the original sale as core reports it on a refund
// (`original_payments`, ut-docs#6438 contract).
type origPayment struct {
	TransactionRef string `json:"transaction_ref"`
	Amount         int64  `json:"amount"`
	TipAmount      int64  `json:"tip_amount"`
	// RefundAmount is what core allocated to this leg (minor units); present
	// only when the refund spans 2+ legs of the method (ut-docs#6603).
	RefundAmount *int64 `json:"refund_amount,omitempty"`
	// RefundedAmount is what the till has booked as refunded on this payment
	// before this refund (.refund only). Absent = the till cannot say.
	RefundedAmount *int64 `json:"refunded_amount,omitempty"`
	// ReaderID is the reader the leg was paid on (ut-docs#6566): context only,
	// never used to route or validate a refund, which goes by TransactionRef.
	ReaderID string `json:"reader_id,omitempty"`
}

type eventPayload struct {
	Amount             int64          `json:"amount"`
	SaleID             string         `json:"sale_id"`
	OriginalSaleID     string         `json:"original_sale_id"`
	Currency           string         `json:"currency"`
	Reversal           bool           `json:"reversal"`
	AuthorizeRequestID string         `json:"authorize_request_id"`
	TransactionRef     string         `json:"transaction_ref"`
	ReaderID           string         `json:"reader_id"`   // ut-docs#6566: per-call reader (authorize)
	ReaderKind         string         `json:"reader_kind"` // display only
	Tip                int64          `json:"tip"`         // the till's own tip, already part of amount
	WaitSeconds        float64        `json:"authorize_wait_seconds"`
	Kind               string         `json:"kind"`    // payment.sumup.status: authorize, capture or release
	Op                 string         `json:"op"`      // payment.sumup.readers: "state"
	Readers            []string       `json:"readers"` // payment.sumup.readers: refs to check
	OriginalPayments   []origPayment  `json:"original_payments"`
	ClosedRefunds      []closedRefund `json:"closed_refunds"` // .refund: what a manager decided about earlier refunds
	EventID            string         `json:"-"`              // set from the event envelope
	Now                int64          `json:"-"`              // unix seconds at the plugin's start (refunds)
	Sent               int64          `json:"-"`              // unix seconds when the till sent the event; 0 = not known
}

// closedRefund: decision is "refunded" or "not_refunded" (ut-docs#8587).
type closedRefund struct {
	RefundID string `json:"refund_id"` // the event id of that refund
	Decision string `json:"decision"`
}

type event struct {
	ID      string       `json:"id"`
	Type    string       `json:"type"`
	Time    string       `json:"timestamp"` // when the till sent it, whole seconds
	Payload eventPayload `json:"payload"`
}

// wait is how long the till lets this authorize call run; 0 = not sent (a till
// older than v0.45.1 stops it after 30 s).
func (p eventPayload) wait() time.Duration {
	if p.WaitSeconds < 1 {
		return 0
	}
	return time.Duration(min(p.WaitSeconds, maxDeclaredWait.Seconds())) * time.Second
}

func parseEvent(raw []byte) event {
	var ev event
	_ = json.Unmarshal(raw, &ev)
	ev.Payload.TransactionRef = strings.TrimSpace(ev.Payload.TransactionRef)
	if t, err := time.Parse(time.RFC3339, ev.Time); err == nil {
		ev.Payload.Sent = t.Unix()
	}
	return ev
}

// maskRef shortens a provider reference for logs: the till log is shipped in
// diagnostics, and a full charge id has no business there (ut-docs#6438).
func maskRef(s string) string {
	if len(s) <= 6 {
		return "***"
	}
	return "..." + s[len(s)-4:]
}

// scrubRefs masks every id-like token (a provider id such as pi_..., re_...,
// a UUID or a long hex/alnum run) inside free text before it is logged, e.g. a
// provider error message that quotes the charge it refers to (ut-docs#6438).
func scrubRefs(s string) string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return !(r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	})
	for _, f := range fields {
		if len(f) >= 12 && strings.ContainsAny(f, "0123456789") {
			s = strings.ReplaceAll(s, f, maskRef(f))
		}
	}
	return s
}
