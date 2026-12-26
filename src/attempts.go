package main

// Attempt records for retry settlement (ut-docs#6304). They live in ONE
// bounded storage key: the host caps a plugin at 1024 keys and gives the
// guest no delete (universal-till internal/data/plugin_repo.go
// StorageMaxKeys), so a key per attempt would fill the quota. A retry comes
// seconds or minutes after its timeout, but a manager may ask about an unclear
// payment hours later (ut-docs#8857): when the list is full, payments whose
// end we know go first (dropOne).

import (
	"encoding/json"
	"slices"
)

const (
	attemptsKey = "attempts"
	maxAttempts = 64
	// maxAttemptBytes stays below the till's 64 KiB for one value: a list it
	// refuses would stop every new payment.
	maxAttemptBytes = 48 << 10
)

type attemptEntry struct {
	ID  string `json:"id"`            // the till's authorize request id
	Ref string `json:"ref"`           // provider reference (PaymentIntent / client_transaction_id)
	Seq int    `json:"seq,omitempty"` // provider-side attempt counter for this id
	At  int64  `json:"at,omitempty"`  // unix seconds the provider request started
	// For the outcome lookup (status.go) and the preview (readerwait.go):
	Checkout string `json:"co,omitempty"` // SumUp checkout_id
	Reader   string `json:"rd,omitempty"` // the reader it was started on
	// Only with the capabilities preview on:
	Ended int64 `json:"end,omitempty"` // unix seconds we first saw it over without a transaction
	// Unproven: references of earlier tries of this id that were closed only by
	// the inference "no transaction, time over, reader idle" (sale.go). Kept by
	// every later write of the id until SumUp shows each one FAILED, CANCELLED
	// or paid.
	Unproven []string `json:"up,omitempty"`
	// Paid: the payment call answered approved. Only dropOne reads it.
	Paid bool `json:"paid,omitempty"`
}

func loadAttempts(kv kvStore) []attemptEntry {
	var list []attemptEntry
	_ = json.Unmarshal([]byte(kv.get(attemptsKey)), &list)
	return list
}

func findAttempt(kv kvStore, id string) (attemptEntry, bool) {
	if id == "" {
		return attemptEntry{}, false
	}
	for _, e := range loadAttempts(kv) {
		if e.ID == id {
			return e, true
		}
	}
	return attemptEntry{}, false
}

// markPaid notes that id is paid, so that its record may go before an unclear
// one. A mark that cannot be saved costs only that.
func markPaid(kv kvStore, id string) {
	if e, found := findAttempt(kv, id); found && !e.Paid {
		e.Paid = true
		_ = putAttempt(kv, e)
	}
}

// dropOne takes one record out of a full list, never the last (it is being
// written): the oldest one that ended without a charge, else the oldest paid
// one, else the oldest unclear one. The shop then has to look that payment up
// at SumUp itself.
func dropOne(list []attemptEntry) []attemptEntry {
	drop, best := 0, 3
	for i, e := range list[:len(list)-1] {
		rank := 2
		switch {
		case e.Paid:
			rank = 1
		case e.Ref == "" && len(e.Unproven) == 0:
			rank = 0
		}
		if rank < best {
			drop, best = i, rank
		}
	}
	if best == 2 {
		logf("sumup: too many payments with an unknown result; the oldest (%s) is no longer kept: check it in SumUp", maskRef(list[drop].Ref))
	}
	return slices.Delete(list, drop, drop+1)
}

// putAttempt stores e (replacing any entry with its id), newest last, within
// maxAttempts and maxAttemptBytes. A no-op for an empty id (an older till sends none).
// No payment starts when its record cannot be saved (reader.go, gocheckout.go).
func putAttempt(kv kvStore, e attemptEntry) error {
	if e.ID == "" {
		return nil
	}
	var list []attemptEntry
	for _, old := range loadAttempts(kv) {
		switch {
		case old.ID != e.ID:
			list = append(list, old)
		case e.Unproven == nil: // nil = keep; an empty list clears it
			e.Unproven = old.Unproven
		}
	}
	list = append(list, e)
	for len(list) > maxAttempts {
		list = dropOne(list)
	}
	b, _ := json.Marshal(list)
	for len(b) > maxAttemptBytes && len(list) > 1 {
		list = dropOne(list)
		b, _ = json.Marshal(list)
	}
	if err := kv.put(attemptsKey, b); err != nil {
		logf("sumup: could not save the record of a payment (%v)", err)
		return err
	}
	return nil
}
