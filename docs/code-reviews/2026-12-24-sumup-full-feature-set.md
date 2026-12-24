# Review record: SumUp full feature set (v1.14.0)

Cards (epic ut-docs#8546): #8554 refund, #8553 card receipt data, #8555 pairing, #8556 reader settings,
#8557 Go checkout, #6440 reader flow. **Two independent reviews on 2026-12-24, all findings fixed; the fixes for the second one are not reviewed yet.**
Tested only against fakes made from SumUp's public docs. No real SumUp account, reader or charge.

## Changed for every shop (not behind the preview flag)

| What | Before | Now |
|---|---|---|
| Retry of a full refund whose reply was lost, resend refused (409/422) | Any refusal was reported as refunded | Refunded only if SumUp says nothing is left; else `refund_outcome_unknown`, record kept |
| Retry of a refund whose reply was lost | Partial: always unknown | Approved when the transaction shows exactly one refund event of that amount at that time, not claimable by another refund of this till |
| Refund request with no reply, 5xx, 3xx or 408 (first try, resend, each leg) | `network_error` or `refund_failed`: the till unlocked the sale and a new refund paid twice | `refund_outcome_unknown`, record kept |
| New refund id on a payment that has an open refund | Sent | The open one is settled from SumUp first (see the second review); in doubt nothing is sent, `refund_outcome_unknown` |
| Refund and sale while SumUp does not answer | `refund_failed` / `network_error` after the request | One GET before every money request (one more call per payment and refund); no answer: nothing sent, `refund_not_sent` / `network_error` |
| Reader start request without a reply | `network_error`, basket free | `outcome_unknown`, basket locked, next Pay settles it |
| Refund decline codes | SumUp's own code | `refund_denied`, `refund_not_sent`, `refund_outcome_unknown`, `refund_partial` or a fixed setup code |
| Refund records | One list of 8 in storage | One file per refund, no limit |
| Old refund endpoint | Removed in v1.11.0 | Hidden manual setting `sumup_refund_legacy_api` (default `false`); never automatic |
| `authorize_wait_seconds: 285` | - | The till may wait longer for the plugin; with the flag off the plugin still ends at 24 s |
| `payment.sumup.cancel` | - | Declared; with the flag off it exits non-zero, so the till says that Cancel was not taken |

## Behind `sumup_capabilities_preview` (default off)

The till's wait, Cancel, definite ends through Get a Reader Checkout, tip screen only when it fits, card lines on
the receipt, Go polling until final, the till's own tip sent to Go, own texts for refused reader settings, and the outcome lookup
`payment.sumup.status` (built against the PROPOSED text of ut-docs PR 8775; no released till calls it).

## Risks for the reviewer

1. **Money, live:** `settleRefund` / `provenRefund` (`src/refundproof.go`). A match needs one event, same amount,
   60 s before to 120 s after we sent it. A refund of the same amount made on the SumUp dashboard or another till
   in that window, while ours was lost AND not applied, would be taken for ours. A wrong till clock gives "unknown".
   **A new refund of the same amount as an open one that SumUp shows is recorded, not sent.** So a second, really
   wanted refund of the same amount must be started once more. The other choice would pay twice.
2. SumUp's refund events are documented, not proven: the 2026-11-17 sandbox lookup did not show a refund on the
   transaction. Then a retry says `refund_outcome_unknown` more often than before: safe, but the shop must look at SumUp.
3. **Money, dark:** a checkout that SumUp calls `cancelled` or `failed` is believed 60 s after we first saw it, if
   `payment_status` does not contradict it and no transaction shows. The 60 s are a cautious choice (one sandbox decline showed after about 40 s). If
   SumUp showed a payment later than that, the sale would be reported unpaid. The proof takes time from the customer:
   the shop's 4 minutes (till default) leave 3:15 to pay, 3 minutes leave 2:15. With 2 minutes, or an older till, the
   first answer is usually unknown and the next Pay settles it. A Cancel is confirmed after up to 70 s.
4. `payment_failed` covers a refused card too: SumUp gives no reason a program may rely on.
5. `payment_status` null or empty is never an end, so such a sale stays unknown. If SumUp always leaves it empty after a
   Cancel, the preview gives no quick answer there.
6. Card scheme and last four digits go to the receipt, not to the plugin's storage or log.
7. Personal data: none new. The affiliate key is unchanged.

8. **Money, dark:** a Go payment that shows no transaction 90 s after its start is taken for never started, and the next
   Pay sends the start again with the SAME `client_transaction_id`. SumUp documents that as the idempotency key; it is
   unproven on a real reader.
9. A refund made in SumUp's own app is not on the till's record. After it, an open part refund on that payment never ends
   by time; a refund of the whole payment, or cash, is the way out.
10. Two files per refund stay on the till for good (a few hundred bytes; the plugin's quota is 50 MiB).

**Before the preview flag goes on for a shop, prove on a real reader:** risk 8; what `payment_status` says after Cancel,
a decline and a timeout; how late a payment shows; and `goneAndIdle` (`src/readerwait.go`): when SumUp has no
checkout to ask about (404, or its id was never seen), an idle reader and no transaction after the settle time count as
"no payment".

## First independent review (2026-12-24)

| Finding | Fix | Test |
|---|---|---|
| High, live since v1.13.0: lost refund reply or 5xx was `network_error` | `sendRefund`, `refundLegs`, `settleRefund`: always `refund_outcome_unknown`; new ids refused by `openElsewhere` | `src/refundunknown_test.go` (red: 1000 given back for a lost 500) |
| Low: undated v1.13.0 record; `REFUND_PENDING` taken as final | Counts as open; is unknown and never resent | same file |
| Mutations that survived | Window edges to the second, other per-leg refunds, matched events, `REFUND_PENDING`, `transaction_events`, resend lost again: each mutation now fails a test | same file |
| High, preview: end believed after one lookup | `checkoutEnd`, `seenOver`, `settleCaps`; `payment_status` is read | `src/readerend_test.go` (red: a paid sale reported `cancelled`) |
| High, preview: Go `tip_amount` sent as an object | Integer | `src/gowait_test.go` |
| Medium, preview: a Cancel before the plugin starts was lost | Marker with its time, used up by one try | `src/readerend_test.go` |

Also changed: an open refund record is not pushed out by eight later refunds, and a retry of an open refund without
API key or merchant code is unknown, not a plain refusal.

**Not checked by the review or by us:** any real SumUp call, a real reader, the till's screens or printing, the plugin
inside a running till, pairing and reader settings in depth.

## Second independent review (2026-12-24, of 368688a)

| Finding | Fix | Test (`src/refundstore_test.go`) |
|---|---|---|
| High, new: an open refund blocked every later card refund on the payment | `src/refundsettle.go` | `TestSettledOpenRefundFreesThePayment`, `TestOpenPartEndsOnlyWithProof`, `TestPendingRefundNeverEndsByTime`, `TestOldOpenRecordCanEnd`, `TestWholeRefundPassesAnOpenPart` |
| High, old: a failed storage write, then the older list was read (1000 paid for 500) | `overflowKV` reads the newest value; a refund is sent only after its file reads back | `TestStorageFaultNeverPaysTwice`, `TestOverflowKVReadsTheNewestValue`, `TestRefundWithoutAStoredRecordIsNotSent` |
| Medium, old: two refunds at once lost a record (red: 8 of 40 left) | One file per refund | `TestRefundsAtTheSameTimeAllStayOnRecord`, `TestTwoRefundsOfOnePaymentAtTheSameTime` |
| Medium, old: a half finished split refund unlocked on `no_api_key` | `safeRefundCode` counts a finished part | `TestRefusalOnARetryOfAStartedRefundIsUnknown` |
| Low: the currency refusal came before the open refund | `earlyCode` | `TestCurrencyRefusalLooksAtTheOpenRequestFirst` |
| Preview: last lookup of `checkoutEnd` not tested; no `payment_status` counted as cancelled | Tests; null is not an end | `TestCheckoutEndAsksOnceMore`, `TestEndWithoutPaymentStatusIsUnknown` |

**Why a refund of the whole payment may pass an open part refund.** SumUp's page
https://developer.sumup.com/api/transactions/refund (read 2026-12-24) says about `amount`: "must be greater than zero and
cannot exceed the amount eligible for a refund", and shows the 422 answer "Amount exceeds the refundable amount" with
`max_refundable_amount`. It does not say how a pending refund counts, so a pending one blocks the whole refund too.

Found while fixing, older than this PR: the till may not know a tip given on the reader. A "full" refund repeated after a
lost reply was then not full for SumUp and could pay twice (red: 2500 for 1250). Whole now means SumUp's own amount
(`TestWholeForTheTillIsNotWholeForSumUp`).

The codes were checked against the source of till v0.45.0 and of universal-till PR 3128, not in a running till.
35 mutations of the new rules were tried; each one fails a test.

## Tests

- Red first: refund retries (`src/refundproof_test.go`), wait/cancel/ends (`src/readerwait_test.go`), Go polling and
  receipt (`src/gowait_test.go`), outcome lookup (`src/status_test.go`), settings answers and manifest (`src/settingstypes_test.go`).
- The refund fakes now answer 422 `max_refundable_amount: 0` when nothing is left (SumUp's documented answer; they
  said 409 before), and one Go test expects `payment_failed` instead of `failed`.
- Run once by hand in universal-till's own runtime (origin/main) with a fake SumUp behind its HTTP client: paid with
  tip and card lines, Cancel during the wait, refund, readers list, dark Cancel refused. The setup card's document was
  accepted by core's own validator. The released manifest installs in till 0.36.3; the one with the card is refused there.
  Run again on the build with the review fixes: same results; the Cancel now ends after about a minute.
  Run a third time after the second review, with the till's real file store: refund offline (`refund_not_sent`), reply lost
  (unknown), a new refund of the same amount (recorded, nothing sent), its repeat.
- Not run: any real or sandbox SumUp call, a real reader, the till's screens, printing.

## Release

Merging bumps `manifest.json` to 1.14.0, and `auto-tag-release.yml` then tags and publishes it by itself.
