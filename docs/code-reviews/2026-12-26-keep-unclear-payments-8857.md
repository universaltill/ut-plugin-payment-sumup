# Review record: an unclear payment is kept until newer clear ones are gone (v1.14.7, ut-docs#8857)

**Independent review: pending.**

## Why

In the SumUp sandbox (2026-12-26, v1.14.6) "Ask the provider" could not answer for an unclear payment after eight more card payments. SumUp knew the end; the plugin had dropped its record (`maxAttempts = 8`).

## What changed

- The list holds up to 64 payments and at most 48 KiB (the till refuses a value over 64 KiB, and no payment starts when its record cannot be saved).
- A full list drops the oldest payment that ended without a charge, then the oldest paid one, then the oldest unclear one. Never the one being written.
- A payment gets `paid` where the payment call answers approved. The mark decides only who goes first.
- At the limit (64 unclear payments) the oldest goes, with a line in the log. A new payment is not refused for it.
- Without a record, a paid Go payment is found by our own reference, for up to three tries. A Solo payment is not: its reference holds the start time and the till's question does not.

## Look at

1. `dropOne`: is anything ranked as settled that is not? A record with unproven tries counts as unclear.
2. Killed after `paid` was written and before the till got the answer: the till has it as unclear, the plugin as paid. It goes before other unclear ones, but only from a full list. Before, it went after eight payments.
3. The status hook does not write the list (a payment call may be writing it), so a payment settled by "Ask the provider" or "Mark as handled" still counts as unclear here. Records from before v1.14.7 have no mark either. They are the oldest, so they go first among the unclear ones.
4. `searchGo` answers only "approved" for the exact amount. A failed try says nothing about a later one.
5. One more storage write per approved payment. When it fails, only the order of dropping is affected.

## Tests

`src/keepunclear_test.go`, red first except the value limit, which guards the longer list. Seven mutations, all caught. Not run yet: the sandbox. Merging to `main` tags v1.14.7 and publishes it by itself.
