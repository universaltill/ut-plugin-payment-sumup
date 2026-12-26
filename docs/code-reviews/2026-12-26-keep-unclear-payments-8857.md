# Review record: an unclear payment is kept until newer clear ones are gone (v1.14.7, ut-docs#8857)

**Independent review: approved for 6c797e9 (2026-12-26). After it only the released v1.14.6 was merged in and this record changed.**

## Why

In the SumUp sandbox (2026-12-26, v1.14.6) "Ask the provider" could not answer for an unclear payment after eight more card payments. SumUp knew the end; the plugin had dropped its record (`maxAttempts = 8`).

## What changed

- The list holds up to 64 payments and at most 48 KiB (the till refuses a value over 64 KiB, and no payment starts when its record cannot be saved).
- A full list drops the oldest payment whose end is known, closed or paid, then the oldest unclear one. Never the one being written.
- Where the payment call answers approved, a short mark of that try goes into a key of its own (`paid`, the last 64). It decides only who goes first.
- At the limit (64 unclear payments) the oldest goes, with a line in the log. A new payment is not refused for it.
- Without a record, and only with the preview on, a paid Go payment is found by our own reference, for up to three tries. A Solo payment is not: its reference holds the start time and the till's question does not.

## Look at

1. `dropOne`: is anything ranked as settled that is not? A record with unproven tries counts as unclear.
2. The till can miss the answer to a paid or a refused payment. Then it is unclear there and settled here. "Oldest first" keeps it for about as many payments as the list has settled ones; before, for eight.
3. The status hook does not write the list (a payment call may be writing it), so a payment settled by "Ask the provider" or "Mark as handled" still counts as unclear here. Records from before v1.14.7 have no mark either. They are the oldest, so they go first among the unclear ones.
4. `searchGo` answers only "approved" for the exact amount. A failed try says nothing about a later one.
5. One more storage write per approved payment, never of the shared list. A lost mark only changes the order of dropping.

## Changed after the first review (f00af5645)

- Closed payments went before paid ones, whatever their age. In a list full of paid records the next payment would have dropped a refused one at once. Red first: `TestARefusedPaymentOutlivesOlderPaidOnes`.
- The paid mark rewrote the shared list and could have erased the record of another running payment. Red first: `TestPaidMarkLeavesTheListAloneAndIsForOneTry`.
- The Go search asked SumUp in shops without the preview. Red first: `TestStatusDoesNotSearchGoWithThePreviewOff`.

## Tests

`src/keepunclear_test.go`, red first except the value limit, which guards the longer list. The mutations tried were all caught.

In the SumUp sandbox (2026-12-26, code of c7b86b4, preview off): one unclear unpaid and one unclear paid payment, then ten more payments. Ask the provider: "nothing was charged" for the first, one refund for the second. Not run there: a full list.

Merging to `main` tags v1.14.7 and publishes it by itself.
