package main

import "testing"

// A split refund that is repeated (review of PR 39): a part that was never sent
// may have been given back in SumUp's own app since the first try.

// splitRefund is 15.00: all 10.00 of A and 5.00 of B, which took 10.00 too.
func splitRefund(now int64) eventPayload {
	p := lp(1500, "e1", leg("A", 1000, 0, ra(1000)), leg("B", 1000, 0, ra(500)))
	p.Now = now
	return p
}

func splitShop() *shopSumUp {
	s := newShop()
	s.captured = map[string]int64{"A": 1000, "B": 1000}
	return s
}

// The request for A gets no answer, both payments are given back in the app, and
// the same refund is repeated. Never a second 5.00 of B.
func TestRepeatedSplitNeverPaysAgainWhatTheAppGaveBack(t *testing.T) {
	for _, arrived := range []bool{false, true} {
		for _, later := range []int64{60, 600} {
			for _, hidden := range []bool{false, true} { // SumUp does not list the refunds
				s := splitShop()
				s.hideEvents = hidden
				kv, links := legEnv()
				s.lose, s.loseUnsent = 1, !arrived
				if _, r := refundSale(s, testMerchant, kv, links, splitRefund(s.now)); r != declineRefundUnknown {
					t.Fatalf("first: %q", r)
				}
				s.now += later
				if !arrived {
					s.refunds["A"] = append(s.refunds["A"], shopRefund{1000, s.now, "REFUNDED"})
				}
				s.refunds["B"] = append(s.refunds["B"], shopRefund{500, s.now, "REFUNDED"})
				for range 2 {
					s.now += 60
					_, r := refundSale(s, testMerchant, kv, links, splitRefund(s.now))
					if r != declineRefundUnknown || s.back("A") != 1000 || s.back("B") != 500 {
						t.Errorf("arrived=%v later=%d hidden=%v: %q, A %d, B %d back, want unknown, 1000, 500", arrived, later, hidden, r, s.back("A"), s.back("B"))
					}
				}
			}
		}
	}
}

// "Nothing left" does not say who gave the money back, so it frees no part that
// was not sent, also when nothing went back on that one.
func TestNothingLeftFreesNoUnsentPart(t *testing.T) {
	s := splitShop()
	s.hideEvents, s.lose = true, 1
	kv, links := legEnv()
	refundSale(s, testMerchant, kv, links, splitRefund(s.now))
	s.now += 300
	if _, r := refundSale(s, testMerchant, kv, links, splitRefund(s.now)); r != declineRefundUnknown || s.back("B") != 0 {
		t.Errorf("%q, B %d back", r, s.back("B"))
	}
	if rec, _, _ := refundsOf(kv, links).byID("e1"); len(rec.Legs) != 2 || rec.Legs[0].State != refundSending || rec.Legs[1].State != "" {
		t.Errorf("the record must stay as it was: %+v", rec)
	}
}

// A is done and B was never sent. What SumUp says about B decides.
func TestUnsentPartIsComparedWithSumUpOnARepeat(t *testing.T) {
	older := func(state string, said bool) *refundRecord {
		return &refundRecord{ID: "e0", Ref: "B", State: state, Amount: 300, At: sentUnix - day, Said: said}
	}
	for name, c := range map[string]struct {
		world  func(s *shopSumUp)
		record *refundRecord
		booked *int64
		sent   bool
	}{
		"nothing went back":                     {sent: true},
		"given back in the app":                 {world: func(s *shopSumUp) { s.refunds["B"] = []shopRefund{{500, sentUnix, "REFUNDED"}} }},
		"another amount in the app":             {world: func(s *shopSumUp) { s.refunds["B"] = []shopRefund{{100, sentUnix, "REFUNDED"}} }},
		"in the app, only the total shows it":   {world: func(s *shopSumUp) { s.hideEvents = true; s.refunds["B"] = []shopRefund{{500, sentUnix, "REFUNDED"}} }},
		"in the app, the till has booked less":  {world: func(s *shopSumUp) { s.refunds["B"] = []shopRefund{{500, sentUnix, "REFUNDED"}} }, booked: minorPtr(499)},
		"an older refund of this till":          {world: olderB, record: older(refundDone, false), sent: true},
		"an older refund the till has booked":   {world: olderB, booked: minorPtr(300), sent: true},
		"an older refund nobody knows":          {world: olderB},
		"an older one done by a manager's word": {world: olderB, record: older(refundDone, true)},
		"an older one, and one in the app": {world: func(s *shopSumUp) {
			olderB(s)
			s.refunds["B"] = append(s.refunds["B"], shopRefund{200, sentUnix, "REFUNDED"})
		}, record: older(refundDone, false)},
		"pending, and booked":  {world: func(s *shopSumUp) { s.refunds["B"] = []shopRefund{{100, sentUnix, "REFUND_PENDING"}} }, booked: minorPtr(100)},
		"the total is null":    {world: func(s *shopSumUp) { s.refunded = "null" }},
		"the total is missing": {world: func(s *shopSumUp) { s.refunded = "-" }},
		"no history":           {world: func(s *shopSumUp) { s.noHistory = true }},
		"not readable":         {world: func(s *shopSumUp) { s.unreadable = true }},
	} {
		s := splitShop()
		if c.world != nil {
			c.world(s)
		}
		kv, links := legEnv()
		st := refundsOf(kv, links)
		st.save(refundRecord{ID: "e1", Ref: "A", State: "legs", Legs: []legRecord{{Ref: "A", Amount: 1000, State: refundDone, At: sentUnix}, {Ref: "B", Amount: 500}}})
		if c.record != nil {
			st.save(*c.record)
		}
		had := s.back("B")
		p := splitRefund(sentUnix + 300)
		p.OriginalPayments[1].RefundedAmount = c.booked
		_, r := refundSale(s, testMerchant, kv, links, p)
		if c.sent && (r != "" || s.back("B") != had+500) || !c.sent && (r != declineRefundUnknown || s.posts != 0) {
			t.Errorf("%s: %q, %d requests, B %d back", name, r, s.posts, s.back("B"))
		}
		// SumUp can be read again and nobody gave anything back: the repeat ends it.
		if s.unreadable, s.noHistory, s.refunded = false, false, ""; !c.sent && had == 0 {
			if _, r := refundSale(s, testMerchant, kv, links, p); r != "" || s.back("B") != 500 {
				t.Errorf("%s, readable again: %q, B %d back", name, r, s.back("B"))
			}
		}
	}
}

func olderB(s *shopSumUp) { s.refunds["B"] = []shopRefund{{300, sentUnix - day, "REFUNDED"}} }

// Nobody touched B: a repeat that finds A at SumUp, or sends it again, ends the
// refund with one request for B.
func TestRepeatedSplitIsFinishedWhenNobodyGaveBBack(t *testing.T) {
	for _, arrived := range []bool{false, true} {
		s := splitShop()
		kv, links := legEnv()
		s.lose, s.loseUnsent = 1, !arrived
		refundSale(s, testMerchant, kv, links, splitRefund(s.now))
		s.now += 300
		for range 2 {
			if _, r := refundSale(s, testMerchant, kv, links, splitRefund(s.now)); r != "" || s.back("A") != 1000 || s.back("B") != 500 {
				t.Errorf("arrived=%v: %q, A %d, B %d back", arrived, r, s.back("A"), s.back("B"))
			}
		}
	}
}
