# Review record: New sale stops an unclear payment on the reader (v1.14.6, ut-docs#8848)

**Independent review: pending.**

## Why

In the SumUp sandbox (2026-12-26, v1.14.5) a cashier pressed New sale on an unclear payment. The till sent `payment.sumup.cancel`, but the reader went on asking for the old amount.
With the preview off the hook refused; with it on it left a mark for a payment call, and none was running. No money was lost: the payment was on the manager's list.

## What changed

- The hook knows whether a payment call runs (`running` note: request id, start, latest end). If one runs, nothing changes: mark with the preview on, refused with it off.
- If none runs, the hook reads the payment's own checkout. `pending`: stop, then up to three more reads, one second apart. Over: nothing to stop. Anything else: no stop, exit 2.
- Exit 0 now means: the running call will stop the reader, or SumUp says that this checkout is over. Exit 2 means: the reader may still ask.

## Risks for the reviewer

1. **Another sale must never be stopped.** SumUp's terminate names no payment (SumUp's OpenAPI file, read 2026-12-26), so the proof is the checkout's own `pending`. One gap stays: between that read and the stop the payment can end and another till can
   start a sale on the same reader. That sale would end without a charge. The payment flow itself has had the same gap since v1.14.0 (`settleCaps`).
2. **A lost answer to the start request leaves no checkout id.** Then nothing is stopped and the cashier must cancel on the reader. SumUp has no call that lists a reader's checkouts.
3. The time: one read, one stop, three reads with a second between. The till allows 8 s. A slow connection can use that up; then the till sees no answer, which it treats like "not stopped".
4. The payment flow writes storage twice more (the note and its end). A failed write is only logged. Without a note a running payment would be stopped by the hook as well as by its own call.

## Tests

`src/leftover_test.go`, red first. Mutations: a stop without the `pending` proof, and ignoring the running call, both fail a test. Not run yet: the sandbox.

Merging to `main` tags v1.14.6 and publishes it by itself.
