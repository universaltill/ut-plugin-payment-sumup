# Review record: SumUp's real refund answers (v1.14.4)

**Independent review: pending.** ut-docs#8546. On 2026-12-26 the owner ran the first refund test against SumUp's sandbox (Virtual Solo, one payment of 10.00 GBP). A script called SumUp's API directly; the plugin and a till were not part of it.

## What SumUp answered, and what we assumed

| | Assumed | Real | In the code |
|---|---|---|---|
| Refund above what is left | 422, `reason: amount_too_high` (SumUp's page) | **400**, `code: max_amount`, `max_refundable_amount` 400 or 0 | **fault, fixed** |
| Unit of the v1.0 refund | minor units | minor units: 300 gives 3.00 | right. `minorToMajor` is only called for the legacy endpoint |
| `refunded_amount` in the history | right after a refund, unproven | 0, 3, 6, 10, read five seconds after each refund | right. The single transaction has `null`; the code does not read it there |
| Sign of a REFUND row | negative (2026-11-17) | positive, status `REFUNDED` | right: `seenRefund` takes both. No other code reads these rows; `buildReconcile` signs by the payout type |
| Two equal refunds | different ids | different event ids | right |
| Id in the refund's answer | not used | a UUID, not the event id | right: it is not stored as one |
| PAYOUT events | ignored | in both lists, amount 9.83 | right |
| Time of a refund | -60 to +120 s around ours | about one second before or after | right |

## What was wrong for a shop on v1.14.3

1. **A lost refund of a whole payment** that SumUp's events and history do not prove stayed `refund_outcome_unknown`: the second request got "nothing is left" and the plugin did not understand it. In the normal case the event proves the refund first, and the sandbox showed it within five seconds, so this is rare: a till clock more than a minute off, or an open record of v1.13.0.
2. **A sale paid by two SumUp payments, from a till that names no amount per payment**: a refund above what is left on the first one was `refund_denied` and did not go on to the second. Tills from v0.36.2 on send `refund_amount` for such a sale (the plugin names v0.36.3 as its minimum); that path never moves on and is not concerned.

Both faults refuse. Neither pays twice.

## The change

`maxRefundable` (`src/refundproof.go`) reads what is left from the 400 `max_amount` and from the documented 422, only when `max_refundable_amount` is there, a number and not negative. "Nothing left" needs 0. A 400 is "too large" only when that number is below the amount we asked for. Every other 400 is a plain refusal, as before; 409 and 422 are unchanged. The fakes now answer as the sandbox does.

## Risks for the reviewer

1. The second payment of a sale can now be refunded after the real refusal of the first (fault 2). That was the design since v1.4.0, but on the real service it never happened. If somebody has already refunded the first payment in SumUp's own app, the till does not know it, and an older till would now give the money back from the second payment too. v1.14.3 refused by accident. A refund this till has on record, open or made, still blocks first.
2. "Nothing left" settles a lost whole refund although the money may have gone back in SumUp's app. The customer has the money once either way. Not new.
3. The transaction's `id` and `transaction_code` and those of the history rows were not written down in the test. They are made up in the fixture, so it does not prove that a REFUND row carries the payment's `transaction_code` (the history was asked by that code and returned the rows).

## Tests

`src/sandboxanswers_test.go` plays the recorded answers back through the plugin. Ids are replaced, `trace_id` is left out. Red before the change (extract):

```
sandbox, nothing is left: {done:false tooLarge:false nothingLeft:false reason:refund_denied}
4.00 left: ("","refund_denied") then ("","refund_denied"), 0 refunded
legs=false: "refund_outcome_unknown", "refund_outcome_unknown", "refund_outcome_unknown" after 3 requests
```

With the fakes changed to the real answer, six older tests were red too (`TestLegsSendingFullResend`, `TestRefundLostReplyFullRetryIsRecorded`, `TestRefundStorageFailureOnLaterCandidateNoFalseApproval`, `TestNothingLeftIsNotTheSuccessOfANewRefund`, `TestWholeRefundAloneIsSettledByNothingLeft`, `TestWholeRefundPassesAnOpenPart`): they had only passed because the fakes gave the documented answer.

## Still open

A real card or reader, a tip, Cancel, a declined card, how late a payment shows, a pending refund, `refunded_amount` after minutes and the next day, a refund made in SumUp's app, a refund by `transaction_code`, and the plugin itself on a till. The rule "ten minutes and a clear answer" (U4 in `2026-12-25-closed-refunds.md`) stays out: its condition is step 3b of the plan, and only the first reading of it was made.

Merging to `main` tags v1.14.4 and publishes it by itself.
