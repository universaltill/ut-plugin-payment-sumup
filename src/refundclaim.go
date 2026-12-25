package main

// One claim file per refund call (review of PR 36): the same refund id can run
// twice at once, for example a repeat while the first call still waits on
// SumUp. Before a refund request goes out the call writes its own claim, lists
// the claims of that id, and only then reads its record again. Another live
// claim means another call of the same id runs: nothing is sent, unknown.
// Whoever came first is seen by the one after it: a call that started later
// finds the claim; one that ended earlier left its record.

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// claimLease: a claim older than this belongs to a call that died (the till
// stops a plugin call long before). Such a call sent nothing after its claim
// unless it wrote "sending" first, and then its record answers, not the claim.
// A claim dated more than claimLease ahead is dead too: a clock set back must
// not hold up a repeat for as long as it was wrong. Dead claims of the id are
// deleted when seen.
const claimLease = 2 * time.Minute

func claimPrefix(id string) string { return "rc-" + shortHash(id, 20) + "-" }

// claim writes this call's claim. reason "": it is the only live one, and
// release deletes it. refund_not_sent: it could not be written or the claims
// not listed, so nothing goes out. refund_outcome_unknown: another call of the
// same id holds one and may send. No file store (an older till): no claim.
func (st refundStore) claim(id string, now int64) (release func(), reason string) {
	if st.blobs == nil || id == "" {
		return func() {}, ""
	}
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	prefix := claimPrefix(id)
	name := prefix + strconv.FormatInt(now, 10) + "-" + hex.EncodeToString(nonce[:])
	if err := st.putChecked(name, []byte("{}")); err != nil { // read back: a lost claim reopens the window
		return nil, declineRefundNotSent
	}
	release = func() { _ = st.blobs.del(name) }
	names, err := st.blobs.list()
	if err != nil {
		release()
		return nil, declineRefundNotSent
	}
	for _, n := range names {
		rest, mine := strings.CutPrefix(n, prefix)
		if !mine || n == name {
			continue
		}
		at, err := strconv.ParseInt(strings.SplitN(rest, "-", 2)[0], 10, 64)
		lease := int64(claimLease.Seconds())
		switch {
		case err != nil:
			continue // not ours to read
		case at < now-lease || at > now+lease:
			_ = st.blobs.del(n) // a call that died, or a clock that was wrong
			continue
		}
		logf("sumup: the same refund runs in another call; nothing is sent")
		release()
		return nil, declineRefundUnknown
	}
	return release, ""
}
