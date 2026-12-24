# Review record: SumUp refunds follow the contract, test gaps, sandbox plan (v1.14.1)

Epic ut-docs#8546, after PR 35. **Refund behaviour changes** (first section); the rest is tests and documents.
Independent review: pending.

## Behaviour change: an older refund is never the success of a new one

Contract, ut-docs PR 8775 (still a proposal): *approved* without sending only when the refund can be tied to **this** event id.

| Case | v1.14.0 | Now |
|---|---|---|
| New refund, SumUp shows an older open one of the same amount | Approved, nothing sent | `refund_not_sent`, nothing sent |
| New refund of the whole payment refused with "nothing left", an older open one exists | Approved | `refund_denied`; the older one stays open for its own retry |
| The older refund is repeated | Unknown for good | Approved (SumUp shows it); then a new one of the same amount is sent |
| Whole refund sent again after no answer, "nothing left", another refund of this till on the payment | Approved | Unknown: it can be the other one |
| v1.13.0 record without an amount, repeated with another amount than SumUp shows | - | Unknown |
| `closed_refunds`: `refunded` | Not read | That record is done and keeps its claim on SumUp's event; the new one is sent |
| `closed_refunds`: `not_refunded` | Not read | That record is closed, the new one is sent; but not if SumUp shows it as made or pending, or cannot be asked |

**Can it send twice?** A part refund is sent only if no other refund on the payment is open, or shown by SumUp with the same
amount and not told to the till. A closed id is never sent again. The one new way to send is the manager's choice, and SumUp's
record overrules a wrong "not refunded" where SumUp shows the refund. Where SumUp does not show it, the manager's word counts.

**Can the sale stay stuck?** No answer about the older refund locks the sale for the new id. The older one ends by its own
retry or by the decision. Left over: on a till without `closed_refunds`, after "Mark as handled" the older id is never
repeated, so a card refund of that amount (or, if SumUp does not show it, any part) stays `refund_not_sent`; cash works.

**Not used:** `original_payments[].refunded_amount`. `closed_refunds` decides exactly; a total cannot say which refund it was.
It would only help when a decision is older than 90 days.

**To judge:** the contract says "forget a `not_refunded` one"; we do not when SumUp shows the money went back. Asked in
ut-docs PR 8775, with a proposal for a fixed reason code that the till words itself.

Red first (`src/refundclosed_test.go`): `refund e2 of 500: "" posts=1 back=500, want "refund_not_sent"`; undated record:
`refund e1 of 500: "" ..., want "refund_outcome_unknown"`.

## Pay again and `not_charged` (till side, universal-till PR 3128; ut-docs PR 8775)

The till frees a locked sale on a verdict code. Three places closed an earlier try only by inference: `settleEarlier`
(no transaction, 90 s, reader idle, preview off), `goneAndIdle` (preview on; answered `reader_timeout`), and the Go resend
after 90 s. Now such a try goes into `attemptEntry.Unproven`, and no later try of that request id answers a verdict code or
`not_charged` until SumUp shows the try FAILED or CANCELLED (`src/sale.go`). Every Pay looks again; one found paid is
approved and nothing new starts.

`"not_charged": true` (agreed by the coordinator) is sent only on a decline where SumUp showed FAILED or CANCELLED for every
try: `proven` in the Solo flow, `verdict` in the Go flow. Never on an early refusal, an offline start or an inference.

Cost: after an inferred try, a fresh try that fails keeps the sale locked (`outcome_unknown`) until a manager clears it.
A card that pays still works. Red first (`src/notcharged_test.go`): `reason:reader_timeout ... want outcome_unknown`,
Go `reason:payment_failed`, `not_charged` missing.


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

Mutation check, in a complete copy, the unchanged code passing first:

- Refund rules: 100 mutations, 7 of them no longer apply (old `adopt`). 89 killed, 4 survive, none of them changes an
  answer. Two: a refund that was made cannot sit beside a refund of the whole payment, so `alone` and `voidBeside` never
  meet one. Two as before: a refund of all that SumUp took is safe through SumUp's own limit; a status answer without
  an amount is "pending" in both cases.
- Pay again and `not_charged`: 27 mutations, 21 killed. The 6 survivors are killed by tests added after the run
  (`TestEveryVerdictIsHeldBack`, `TestEachProvenEndSaysNotCharged`, `TestInferredEndAtTheFirstLook`); each was checked alone.

Run in the till's real plugin runtime (universal-till, scratch test): offline, reply lost (unknown), a new refund of the
same amount (`refund_not_sent`), the lost one repeated (approved), the new one (sent), a second lost one, `closed_refunds`
"refunded" (the new one is sent), its repeat (answered from the record, no call).

## Independent review of PR 36 (at 5863808): findings and fixes

The reviewer's tests are in `src/review36_test.go`; all failed before the fixes (red output kept by the builder).

| Finding | Fix |
|---|---|
| H1: after the inference only verdict codes were held back; `failed` (refused card, preview off), `reader_start_failed`, `network_error`, `no_affiliate_key`, `previous_attempt_settled` got through, and till v0.45.0 frees on all of them | With an unproven try on record every answer but approved is `outcome_unknown` (`finishSale`); `failed` in the code list; README corrected |
| M1: the status hook said declined or cancelled beside an unproven try | Pending while `Unproven` is not empty (approved stays approved) |
| M2: "not refunded" freed the payment and a second 500 went out when the history could not be read, when two equal refunds fell in the window, and with a till clock ten minutes off | Blocked when `tx.unclear`, and when SumUp shows more refunds of that amount, at any time, than the till has made (`unbooked`) |
| L1: a failed record write let a new checkout start and answer `reader_timeout` with `not_charged` | `inferred` returns false: nothing starts, `outcome_unknown` |
| L2: a paid unproven try was approved while a later checkout could still take a card | `stopLater`: terminate it first; two payments are logged |
| L4: the list and its lookups were unbounded | At most 3 (`maxUnproven`); lookups only while `canCall`/`inBudget` |
| L4: no tests for the idle-reader condition (preview on) and the Go 90 s window | `TestBusyReaderIsNoInferenceWithThePreview`, `TestGoNinetySecondWindow` |
| L4: the history asked for 100 rows and followed no next page | `refundRows` follows `next` up to 5 pages; a full page without a link stays unknown |
| L4: `minor_unit` is not in SumUp's create-checkout schema | Noted in the sandbox plan |
| Reviewer test: the same refund id run twice at once sent twice | `sendOnce` reads its own record again after the GET and sends nothing if it changed |

Checked after the fixes: build, `validate.sh`, `-race`, version-bump test. 20 mutations of the new code: 17 killed; the 3
survivors are killed by `TestUnprovenLookupsStayInsideTheGate`, `TestGoSendsNothingWithoutTheRecord` and
`TestRefundWithoutAmountIsUnbooked`, each checked alone.

Not changed: SumUp documents no way to stop a Go payment, so L2 applies to the Solo reader only.

