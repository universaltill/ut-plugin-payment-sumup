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
2. A record without a reference (`the till was told the end already`) is `declined`. If the record of a later try could not be saved, that answer would be wrong. The rule is older than this change, but now it counts in every shop.
3. The 60 seconds start when the till first asks, not when the checkout ended.
4. A payment started by an older plugin version has no checkout id: only its transaction can be looked up.
5. Not run against SumUp here. The sandbox check is done by someone else before the release.

## Tests

`src/status_test.go`, `src/readerwait_test.go`. Red on v1.14.4: `TestStatusAnswersWithThePreviewOff`,
`TestStatusFindsACheckoutThatEndedWithoutATransaction` (`step 0: <nil>, want pending`), `TestStatusProgressWithThePreviewOff`.

Merging to `main` tags v1.14.5 and publishes it by itself.
