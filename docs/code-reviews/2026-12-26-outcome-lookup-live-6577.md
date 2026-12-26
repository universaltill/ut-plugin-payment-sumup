# Review record: the outcome lookup works for every shop (v1.14.5, ut-docs#6577)

**Independent review: pending.**

## Why

The next till version asks `payment.<key>.status` before it lets a cashier pay again on a sale whose card payment is
unclear. Without an answer the sale stays locked. This plugin declares the hook but refused it (exit 2) while the hidden
`sumup_capabilities_preview` is off, which is every shop. A customer who had paid could then not get the sale finished
there. This version must be out, and tills must be able to get it, before that till version.

## What changed

- `payment.sumup.status` answers with the preview off. It sends nothing but GET requests. `receipt_text` stays part of the preview.
- The payment's record keeps SumUp's checkout id and the reader with the preview off too. Only the lookup reads them there: the payment itself still makes the same calls (`TestDarkFlowIgnoresCancelAndGetCheckout`, `TestDarkAuthorizeSendsTheV112CheckoutBody`).
- A checkout that is over without a transaction is an end after 60 seconds, as before. With the preview off nobody noted when it was first seen over, so the lookup keeps its own note (`status_over`). It never writes the attempt record, which a running authorize may be writing.

- **No record, no payment.** The plugin ignored a failed save of the payment's record and started the payment. The lookup then answered for the try before it (`declined`) or for a closed record, about a payment nobody knew. Now nothing starts: `reader_not_ready` (the till says "The card reader could not start. Nothing was charged."), or `outcome_unknown` while an earlier try of the same sale is not settled. Solo and Go, preview on and off. A till that sends no request id has no record, as before.
- A reader that loses its connection while it waits for the card is no longer called `not_on_machine`: it had the payment. The lookup then says nothing about the place.

## What it answers

| SumUp shows | Answer |
|---|---|
| SUCCESSFUL for the asked amount (a tip on the reader on top is explained) | `approved` |
| SUCCESSFUL for another amount | `pending` |
| FAILED / CANCELLED | `declined` / `cancelled` |
| no transaction, checkout failed or cancelled for 60 s, still no transaction | `declined` / `cancelled` |
| anything else, no connection, no record, or an earlier try without proof | `pending` |

## Risks for the reviewer

1. The record keeps the last 8 payments. One that dropped out, or a record that cannot be read, is `pending`: the sale stays locked until the shop clears it, and a manager settles it.
2. A record without a reference (`the till was told the end already`) is `declined`. It is right only because no payment starts without its reference on record (`TestNoPaymentStartsWithoutItsRecord`).
3. The 60 seconds start when the till first asks, not when the checkout ended.
4. A payment started by an older plugin version has no checkout id: only its transaction can be looked up.
5. A reader that goes offline for good leaves a checkout that is only `expired`. That stays `pending`: in the sandbox such a checkout was paid afterwards. A manager settles it.
6. `status_over` holds one payment. Two open payments asked in turn restart each other's 60 seconds; that errs to `pending`.

## SumUp sandbox, 2026-12-26

Run by another agent on the commit before the last two changes (04ff716), virtual reader, preview off. Paid, refused, stopped from the till, cancelled on
the reader: the right answer each time, within about 5 seconds of SumUp showing the end; pending until then. Seven runs with Pay and Cancel within half
a second: six paid, one cancelled, no wrong answer. One paid payment kept the checkout status `cancelled` with `payment_status` `successful`,
so both fields are needed. SumUp made a FAILED transaction for every stop, so the 60-second rule was never used there.

## Tests

`src/norecord_test.go` (red on 04ff716: requests to the reader on all three paths), `src/status_test.go`, `src/readerwait_test.go`. Red on v1.14.4: `TestStatusAnswersWithThePreviewOff`,
`TestStatusFindsACheckoutThatEndedWithoutATransaction` (`step 0: <nil>, want pending`), `TestStatusProgressWithThePreviewOff`.

Merging to `main` tags v1.14.5 and publishes it by itself.
