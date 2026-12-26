# Review record: New sale stops an unclear payment on the reader when SumUp can name it (v1.14.6, ut-docs#8848)

**Independent review: approved for 8854a02 (2026-12-26). After it only this record changed.**

## Why

In the SumUp sandbox (2026-12-26, v1.14.5) a cashier pressed New sale on an unclear payment. The till sent `payment.sumup.cancel`, but the reader went on asking for the old amount.
With the preview off the hook refused; with it on it left a mark for a payment call, and none was running. No money was lost: the payment was on the manager's list.

## What changed

- The hook knows whether a payment call runs (`running` note: request id, start, latest end). If one runs, nothing changes: mark with the preview on, refused with it off.
- If none runs, the hook reads the payment's own checkout. `pending`: stop, then up to three more reads, one second apart. Over: nothing to stop. Anything else: no stop, exit 2.
- Exit 0 now means: the running call will stop the reader, or SumUp says that this checkout is over. Exit 2 means: the reader may still ask.

## Risks for the reviewer

1. **Another sale must never be stopped.** SumUp's terminate names no payment (SumUp's OpenAPI file, read 2026-12-26), so the proof is the checkout's own `pending`. One gap stays on a reader shared by two tills: another
   till can start a sale while SumUp still says that ours is `pending`. That is the moment between that read and the stop, and also the time from the end of our payment until SumUp shows it, measured
   on the virtual reader of the sandbox (2026-12-26, five runs): under about 1.5 s after the reader is finished. A real Solo was not measured. That sale would end without a charge. The payment flow itself has had such a gap since v1.14.0 (`settleCaps`).
2. **A lost answer to the start request leaves no checkout id.** Then nothing is stopped and the cashier must cancel on the reader: ut-docs#8848 stays open for that case. SumUp has no call that lists a reader's checkouts.
3. The time: one read, one stop, three reads with a second between. The till allows 8 s. A slow connection can use that up; then the till sees no answer, which it treats like "not stopped".
4. The payment flow writes storage twice more (the note and its end). A failed write is only logged. Without a note a running payment would be stopped by the hook as well as by its own call.

5. The cancel mark has one place. It is written before the first call to SumUp and cleared only while it is still this payment's, so a Cancel of the next sale is never lost (`TestCancelOfALeftoverKeepsALaterCancel`).

## Tests

`src/leftover_test.go`, red first. Mutations: a stop without the `pending` proof, and ignoring the running call, both fail a test. The review ran
six, five were caught; the sixth (no check for an empty checkout id) is caught now, because the test counts every request.

## In the SumUp sandbox

2026-12-26, virtual Solo, plugin code of 14d2104, till universal-till#3136 at 009e17ae7. "Off" and "on" are the capabilities preview.

| Case | Off | On |
|---|---|---|
| New sale, checkout id known, not paid | one terminate (202), reader free within 0.6 s, SumUp FAILED, on the manager's list at once | the same |
| Next sale at once on that reader | not stopped, one charge | the same |
| Another till's payment waits on that reader | no terminate, it stays `pending` | the same |
| Card tapped around New sale | 400 and 100 ms before and 100 ms after: paid, listed, one refund each by Ask the provider. 400 and 900 ms after: stopped, nothing charged | 100 ms before: paid, one refund. 300 ms after: stopped, nothing charged |
| Cancel on the waiting screen | one terminate, declined, about 20 s | one terminate, declined, 1 to 2 s; once 40 s, while every call took about 10 s (cause not proven) |
| Reader offline, New sale | terminate refused (422), exit 2, listed | not run |

No payment landed on another sale. Not run with this version: a lost start answer (run with v1.14.5 only). Not tried: a real Solo.

Merging to `main` tags v1.14.6 and publishes it by itself.
