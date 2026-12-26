# Review record: SumUp's real answers (v1.14.4)

**First independent review: not approved at `c945c2f` (H1, M1, L1 to L3 below, all closed in this PR). Second review: pending.** ut-docs#8546. On 2026-12-26 SumUp's sandbox was tested for the first time (Virtual Solo, GBP), with direct calls to its API. The plugin and a till were not part of it.

## What SumUp answered, and what we assumed

| | Assumed | Real | In the code |
|---|---|---|---|
| Refund above what is left | 422, `reason: amount_too_high` (SumUp's page) | **400**, `code: max_amount`, `max_refundable_amount` 400 or 0 | **fault, fixed** |
| Unit of the v1.0 refund | minor units | minor units: 300 gives 3.00 | right. `minorToMajor` is only called for the legacy endpoint |
| `refunded_amount` in the history | right after a refund, unproven | 0, 3, 6, 10, read five seconds after each refund; 8.8 after a full refund with a tip | right. The single transaction has `null`; the code does not read it there |
| Sign of a REFUND row | negative (2026-11-17) | positive, status `REFUNDED`, same `transaction_code` as the payment | right: `seenRefund` takes both. No other code reads these rows; `buildReconcile` signs by the payout type |
| Two equal refunds | different ids | different event ids | right |
| Id in the refund's answer | not used | a UUID, not the event id | right: it is not stored as one |
| PAYOUT events | ignored | in both lists, amount 9.83 | right |
| Tip | `amount` with the tip, `tip_amount` a decimal | 8.8 and 0.8 | right |
| Declined card | `FAILED`, late | `FAILED` after about 3 s, checkout `failed` / `failed` | right: `failed`, with the preview `payment_failed` |
| Terminate | 202 proves nothing | `FAILED` at once; or 202 **and paid** | right |
| Checkout `cancelled`, `payment_status` null | not an end | seen while the transaction was `PENDING` | right |
| Start on an offline reader | 422, `errors` an object | the same, `READER_OFFLINE` | right: `reader_offline`, no open try |

## The faults

1. **A lost refund of a whole payment** that SumUp's events and history do not prove stayed `refund_outcome_unknown`: the second request got "nothing is left" and the plugin did not understand it. Rare: the event normally proves it first. It refused, it paid nothing.
2. **In v1.14.3 and before: a repeated split refund could pay a part twice.** Refund of 15.00: 10.00 of A, 5.00 of B (10.00 paid each). A was made, its answer got lost, B was not sent. Somebody gave B back in SumUp's app. The repeat proved A and sent B again: 10.00 of B back for 5.00.

## The change

- `maxRefundable` (`src/refundproof.go`) reads what is left from the 400 `max_amount` and from the documented 422, only when `max_refundable_amount` is there, a number and not negative. It is used for "nothing left" (0) alone.
- A part settled only by "nothing left" does not free a part that was never sent: unknown, the record stays.
- On a repeat, a part that was never sent goes out only when SumUp's `refunded_amount` of that payment can be read, nothing is pending, and all of it is booked on the till or made by a refund on record (`nothingUnknownBack`). All such parts are checked before the first is sent.
- The fakes answer as the sandbox does.

| Repeat of 10.00 (A) + 5.00 (B), B given back in the app | v1.14.3 | `c945c2f` | now |
|---|---|---|---|
| A never arrived, given back in the app after more than 2 min | unknown, B 5.00 | **B 10.00** | unknown, B 5.00 |
| A never arrived, given back in the app within 2 min | **B 10.00** | **B 10.00** | unknown, B 5.00 |
| A arrived | **B 10.00** | **B 10.00** | unknown, B 5.00 |

What the shop sees and how it gets out: README, "A split refund that is repeated".

## Findings of the first review

- **H1** (new in `c945c2f`): "nothing left" on A released B. Closed by the second and third point above.
- **M1**: the 400 let a refund without an amount per payment go on to the second payment. Taken back: `sumupTooLarge` is 409 or 422 only. This record had said that tills before v0.36.2 send such a refund. That was wrong: up to v0.36.1 they send no list of payments, and v0.36.2, the first with the list, already names the amounts. No released till reaches that path.
- **L1**: a 422 with another reason and a maximum of 0 has a test row.
- **L2**: README said that a refund's time can be a second off our clock. The recorded answers hold no clock of ours; removed.
- **L3**: this record had said "Neither pays twice". Wrong for a split refund; see above.

## Risks for the reviewer

1. A repeat of a split refund now stops when SumUp shows money back that this till has no record of, also when that was an older refund (made before v1.6.0, or by another till without a shared record) and the till sends no `refunded_amount` (no release does yet). The shop finishes it in SumUp's app. A wrong refusal costs a visit there, a wrong refund costs money.
2. A refund made in SumUp's app in the last seconds may not be in `refunded_amount` yet. It was right after five seconds; earlier was not read.
3. Only a **repeat** is compared. The first try of a refund, also a new one after "Mark as handled", still goes out without a look at refunds made in SumUp's app; SumUp only refuses more than what is left. Not changed here.
4. "Nothing left" settles a lost whole refund of one payment although the money may have gone back in SumUp's app. The customer has it once either way.
5. The refund fixture has made-up `id` and `transaction_code` values: that run did not write them down. A later run showed that a REFUND row carries the payment's `transaction_code`.
6. The reader and tip answers in `src/sandboxreader_test.go` are typed from the notes of the test, with times rounded to seconds.

## Tests

`src/sandboxanswers_test.go`, `src/sandboxreader_test.go`, `src/refundrepeat_test.go`. Red before the change (extract):

```
arrived=false later=600 hidden=false: "", A 1000, B 1000 back, want unknown, 1000, 500
given back in the app: "", 1 requests, B 1000 back
pending, and booked: "", 1 requests, B 600 back
the total is null: "", 1 requests, B 500 back
4.00 left: ("txn-2",""), 500 refunded
sandbox, nothing is left: {done:false tooLarge:false nothingLeft:false reason:refund_denied}   (v1.14.3)
```

The reader and tip tests were green at once: the code was right there.

## Still open

A real card or reader, how late a paid card shows, a pending refund, `refunded_amount` after minutes and the next day, a refund made in SumUp's app, a refund by `transaction_code`, the receipt call, and the plugin itself on a till. The rule "ten minutes and a clear answer" (U4 in `2026-12-25-closed-refunds.md`) stays out: its condition is step 3b of the plan, and only the first reading of it was made.

Merging to `main` tags v1.14.4 and publishes it by itself.
