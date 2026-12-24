# Review record: SumUp test gaps and sandbox plan (v1.14.1)

Epic ut-docs#8546, after PR 35. **No behaviour change**: tests and documents only. Independent review: pending.

## What was wrong

The record of PR 35 said that every mutation of the new refund rules fails a test. The check ran in a copy without
`scripts/` and `setup-manifest.json`; there one unrelated test always fails, so every mutation looked killed. Repeated in a
complete copy, with the unchanged code passing first: 81 mutations, 55 killed, 25 survived, 1 did not compile.

## What was added

- `TestRefundStartedBetweenLookAndRecordIsSeen` (`src/refundstore_test.go`): a second refund starts between the look for open
  refunds and the own record. Without the call of `openBeside` in `sendOnce` it fails: 1000 paid instead of 500.
- `src/refundgaps_test.go`: what makes a payment unclear, a missing amount, undated v1.13.0 records, a refused refund of the
  whole payment beside an open one, a record that reads back old, unreadable records. All passed on the released code:
  the rules were right, only not held by a test.
- `docs/sandbox-test-plan.md`. Its shell code was run against a local stand-in, not against SumUp.

Result now: 81 mutations, 78 killed. The other three change no answer: an unreadable payment is never "whole"; a refund of
all that SumUp took is safe through SumUp's own limit; a status answer without an amount is "pending" in both cases.

## Open: the contract changed after PR 35 was approved (ut-docs PR 8775, still a proposal)

1. **`adopt` does not follow the new text.** It says: answer *approved* without sending only when that refund can be tied to **this**
   event id, otherwise unknown and a manager decides. We approve a new refund from an older open one of the same amount.
   With `original_payments[].refunded_amount` (no released till sends it) this can be decided properly.
2. `closed_refunds` (the manager's decision) is not read yet; it ends the block described in risk 10 of PR 35's record.
3. No text is sent yet. The proposal has `receipt_text` on a refused refund, but it is a slip printed under "no money was sent
   back", worded by the plugin, and our texts would be English only. For an adopted refund there is no field at all.
   Needed: a fixed reason code that the till words itself, on `.refund` answers, approved ones included.
