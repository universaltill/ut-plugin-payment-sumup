package main

import (
	"fmt"
	"strings"
	"testing"
)

// faultyBlobs refuses the record writes whose content contains match, from the
// (after+1)th such write on.
type faultyBlobs struct {
	*fakeBlobs
	match string
	after int
}

func (f *faultyBlobs) put(name string, b []byte) error {
	if f.match != "" && strings.HasPrefix(name, "rf-") && strings.Contains(string(b), f.match) {
		if f.after--; f.after < 0 {
			return fmt.Errorf("blob: -3")
		}
	}
	return f.fakeBlobs.put(name, b)
}

// A refund whose "sending" record cannot be stored must not be sent: a lost
// reply would then be retried as a brand-new refund (double refund).
func TestRefundStorageFailureWholeNotSent(t *testing.T) {
	api := newLegFake(map[string]int64{"txn-A": 3000})
	kv := newCapKV()
	links := linkStore{blobs: &faultyBlobs{fakeBlobs: newFakeBlobs(), match: "sending"}}
	p := eventPayload{Amount: 3000, OriginalSaleID: "s", EventID: "e1",
		OriginalPayments: []origPayment{leg("txn-A", 3000, 0, nil)}}
	id, dec := refundSale(api, testMerchant, kv, links, p)
	if id != "" || dec != declineRefundNotSent || len(api.calls) != 0 {
		t.Fatalf("id=%q dec=%q calls=%v", id, dec, api.calls)
	}
}

func TestRefundStorageFailureLegsNotSent(t *testing.T) {
	api := newLegFake(map[string]int64{"txn-A": 3000, "txn-B": 2000})
	kv := newCapKV()
	links := linkStore{blobs: &faultyBlobs{fakeBlobs: newFakeBlobs(), match: "sending"}}
	p := lp(5000, "e1", leg("txn-A", 3000, 0, ra(3000)), leg("txn-B", 2000, 0, ra(2000)))
	id, dec := refundSale(api, testMerchant, kv, links, p)
	if id != "" || dec != declineRefundNotSent || len(api.calls) != 0 {
		t.Fatalf("id=%q dec=%q calls=%v", id, dec, api.calls)
	}
}

func TestRefundStorageFailureAfterFirstLegIsPartial(t *testing.T) {
	api := newLegFake(map[string]int64{"txn-A": 3000, "txn-B": 2000})
	kv := newCapKV()
	links := linkStore{blobs: &faultyBlobs{fakeBlobs: newFakeBlobs(), match: "sending", after: 1}}
	p := lp(5000, "e1", leg("txn-A", 3000, 0, ra(3000)), leg("txn-B", 2000, 0, ra(2000)))
	id, dec := refundSale(api, testMerchant, kv, links, p)
	if id != "" || dec != declineRefundPartial || len(api.calls) != 1 || api.calls[0] != "txn-A" {
		t.Fatalf("id=%q dec=%q calls=%v", id, dec, api.calls)
	}
}

// Whole-amount mode tries candidates in turn. After a definite "too large" on
// txn-A, a failed "sending" save for txn-B must not leave txn-A's stale
// "sending" record behind: a retry would resend to txn-A, read "nothing left"
// as its own refund and approve with no money moved (review F1).
func TestRefundStorageFailureOnLaterCandidateNoFalseApproval(t *testing.T) {
	api := newLegFake(map[string]int64{"txn-A": 3000, "txn-B": 3000})
	api.refunded["txn-A"] = 1000 // refunded earlier elsewhere: 2000 left
	api.conflict = true
	kv := newCapKV()
	blobs := &faultyBlobs{fakeBlobs: newFakeBlobs(), match: `"ref":"txn-B","state":"sending"`}
	links := linkStore{blobs: blobs}
	p := eventPayload{Amount: 3000, OriginalSaleID: "s", EventID: "e1",
		OriginalPayments: []origPayment{leg("txn-A", 3000, 0, nil), leg("txn-B", 3000, 0, nil)}}
	if id, dec := refundSale(api, testMerchant, kv, links, p); id != "" || dec != declineRefundNotSent || len(api.calls) != 1 {
		t.Fatalf("first try: id=%q dec=%q calls=%v", id, dec, api.calls)
	}
	blobs.match = "" // storage back
	id, dec := refundSale(api, testMerchant, kv, links, p)
	if dec == "" && api.refunded["txn-B"] != 3000 {
		t.Fatalf("approved %q with no money moved: refunded=%v calls=%v", id, api.refunded, api.calls)
	}
	if dec != "" || id != "txn-B" || api.refunded["txn-B"] != 3000 {
		t.Fatalf("retry: id=%q dec=%q refunded=%v calls=%v", id, dec, api.refunded, api.calls)
	}
}
