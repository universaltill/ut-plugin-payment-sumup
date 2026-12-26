package main

// A payment nobody waits for any more (ut-docs#8848): the cashier pressed New
// sale on an unclear payment, or Pay again after a lost Cancel. No authorize
// call runs then, so payment.sumup.cancel stops the machine itself, with the
// preview on or off. SumUp's stop call names no payment, so it is sent only
// while SumUp says that this very checkout is still waiting.

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// runningKey holds the payment calls that run now ({request id: [start, end]},
// unix seconds). A running call is the only one that stops its machine
// (cancelHook). The till can kill a call, so a note also ends by its time.
const runningKey = "running"

func loadRunning(kv kvStore) map[string][2]int64 {
	m := map[string][2]int64{}
	_ = json.Unmarshal([]byte(kv.get(runningKey)), &m)
	return m
}

func saveRunning(kv kvStore, m map[string][2]int64) {
	b, _ := json.Marshal(m)
	if err := kv.put(runningKey, b); err != nil {
		logf("sumup: could not note the running payment: %v", err)
	}
}

// noteRunning: wait as in budgetFor (0 = the till's plain 30 s).
func noteRunning(kv kvStore, id string, start time.Time, wait time.Duration) {
	if id == "" {
		return
	}
	if wait < minDeclaredWait {
		wait = 30 * time.Second
	}
	from, m := start.Unix(), loadRunning(kv)
	for k, v := range m {
		if v[1] < from {
			delete(m, k)
		}
	}
	m[id] = [2]int64{from, from + int64(min(wait, maxDeclaredWait)/time.Second)}
	saveRunning(kv, m)
}

func forgetRunning(kv kvStore, id string) {
	if m := loadRunning(kv); m[id] != [2]int64{} {
		delete(m, id)
		saveRunning(kv, m)
	}
}

func runningNow(kv kvStore, id string, now int64) bool {
	v, found := loadRunning(kv)[id]
	return found && v[0] <= now && now <= v[1]
}

// stopKey holds the last Cancel of a payment that was open but not followed:
// "id@unix", the time the till sent it. A Pay again of the same id can be on
// its way then (ut-docs#8948). Apart from cancelKey, which is for a call that
// runs with the preview on. Older tills send the same id again also for a Pay
// that comes after the Cancel, so the two times decide (stopAsked).
const stopKey = "stop_asked"

func noteStop(kv kvStore, id string, sent int64) bool {
	err := kv.put(stopKey, []byte(fmt.Sprintf("%s@%d", id, sent)))
	if err != nil {
		logf("sumup: could not store the cancel request: %v", err)
	}
	return err == nil
}

// stopAsked: the cashier cancelled this very Pay. The till gives whole seconds;
// in the same second the Cancel wins, and one more Pay starts a new payment.
func (c *readerCharger) stopAsked() bool {
	sent := c.sent
	if sent == 0 {
		sent = c.start.Unix()
	}
	at, asked := idAt(c.kv.get(stopKey), c.requestID)
	return asked && at >= sent
}

const (
	stopReads = 3 // SumUp confirms no stop: read the checkout again this often
	stopPause = time.Second
)

// stopLeftover stops rec's machine. true = SumUp says that its checkout is
// over, so the machine no longer asks for it. It never says how it ended. One
// gap stays on a machine shared by two tills: another till can start a sale
// while SumUp still says that ours is pending, from the end of ours until
// SumUp shows it (not measured), and between our read and our stop. That sale
// would then end without a charge.
func (c *readerCharger) stopLeftover(rec attemptEntry) bool {
	if rec.Checkout == "" || rec.Reader == "" || strings.HasPrefix(rec.Ref, goPrefix) {
		return false
	}
	switch c.checkoutWord(rec) {
	case "FAILED", "CANCELLED", "SUCCESSFUL":
		return true
	case "PENDING":
	default:
		return false
	}
	if _, code, ok := c.api.call("POST", c.readerPath("terminate"), nil); !ok || code < 200 || code >= 300 {
		return false
	}
	for range stopReads {
		c.clk.sleep(stopPause)
		switch c.checkoutWord(rec) {
		case "FAILED", "CANCELLED", "SUCCESSFUL":
			return true
		}
	}
	return false
}

// checkoutWord is the checkout's status as SumUp says it, "" for no answer.
func (c *readerCharger) checkoutWord(rec attemptEntry) string {
	body, code, ok := c.api.call("GET", c.readerPath("checkout/"+url.PathEscape(rec.Checkout)), nil)
	if !ok || code < 200 || code >= 300 {
		return ""
	}
	var r struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &r)
	return strings.ToUpper(r.Data.Status)
}
