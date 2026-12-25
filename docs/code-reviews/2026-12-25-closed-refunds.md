# Review record: no refund beside an older one that was made (v1.14.3)

**Independent review: pending.** Findings H1 and M1 of the review of ut-docs PR 8818. Contract: ut-docs `reference/payment-provider-contract.md` at `39506191c`. Tested only against the in-repo fakes; no SumUp account was used.

## The fault

v1.14.2 blocked a new refund beside an older one that SumUp shows as made only when both had the same amount. 5.00 made with its answer lost, closed as "not refunded" or only marked as handled, then a new refund of 3.00: 8.00 paid. Also sent: when SumUp showed only the changed total and no refund entry, or left the total out.

## What changed

- `src/refundnotmade.go` (new): "not refunded" is asked at SumUp on every call that carries it, on all payments of the old refund (or of the sale, without a record).
- `src/refundsettle.go`: an older refund that SumUp shows and the till was never told of blocks every amount. `refunded_amount` equal to what SumUp shows frees it.
- `src/refundproof.go`: the payment's `refunded_amount` in the history is read.

| Older refund of 5.00 | New one | v1.14.2 | v1.14.3 |
|---|---|---|---|
| made, "not refunded" | 5.00 | not sent | not sent |
| made, "not refunded" | 3.00 / 7.00 | **8.00 / 12.00 paid** | not sent |
| made, "not refunded", on another payment of the sale | 3.00 | **sent** | not sent |
| only the total changed, or no total | 3.00 | **sent** | not sent |
| made, no decision | 3.00 | **8.00 paid** | not sent |
| made, booked on the till (`refunded_amount` 5.00) | 5.00 | not sent | sent |
| made, "refunded" | 5.00 | sent | sent |
| not made, "not refunded", less than 2 minutes old | any | sent | not sent |
| not made, "not refunded" | any | sent | sent |

## Risks for the reviewer

1. **Till v0.45.1 cannot free such a payment** after "Mark as handled" (README has the way out). Before, another amount went out, which was right when it was meant as a second refund.
2. **If the real SumUp leaves `refunded_amount` out of the history**, "not refunded" never frees a payment. The documentation names the field; the sandbox check of 2026-11-17 did not record it. Step 3 of `docs/sandbox-test-plan.md` shows it.
3. A refund made in SumUp's dashboard and not booked blocks after "not refunded", as the contract says.
4. An open older refund that SumUp does not show, with no decision, still blocks (unchanged).
5. The old rule in the tests "another amount is another refund" is gone: five older tests were changed.

## Tests

Red before the change (extract; 5.00 = 500):

```
made, not refunded, smaller, e2: told "" with 800 paid, want "refund_not_sent" with 500
made, not refunded, larger, e2: told "" with 1200 paid, want "refund_not_sent" with 500
made, no decision, another amount, e2: told "" with 800 paid, want "refund_not_sent" with 500
only the total changed: told "", 800 paid
no refund shown, total missing: told "", 800 paid
no record: ""
another payment: "", 300
```

Mutations: 28 of the new lines that compile; three survive and change nothing that is sent (more payments asked than needed; a record that cannot be ended is blocked again by the next step; the order of two decisions).

Not run: real SumUp, a till with `closed_refunds`. This repository has no test on the built module.

Merging to `main` tags v1.14.3 and publishes it by itself.
