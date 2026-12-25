# Review record: no refund beside an older one that was made (v1.14.3)

**Independent review: approved at `11f4aa4` with findings U1 to U4 (below). U1 to U3 are closed in this PR, U4 is left as it was on purpose; approved at `6502c744c` with U5 and U6 (below), which are closed after it and not reviewed yet.** Findings H1 and M1 of the review of ut-docs PR 8818. Contract: ut-docs `reference/payment-provider-contract.md` at `39506191c`. Tested only against the in-repo fakes; no SumUp account was used.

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

## Findings of the review

| | Before | Now |
|---|---|---|
| U1: 5.00 made on card 1, no decision, then 5.00 to card 2 of the same sale | sent, 10.00 paid | not sent; a record keeps its sale (`rs-` index) |
| U2: the clock was 121 s or more ahead at the first refund, then put right | sent at once, both could be paid | the time becomes now, then the normal wait. The test that pinned the fault is changed |
| U3: a refund that v1.14.2 settled as "made" | another amount was sent | every amount is refused, on v0.45.1 without a way out but SumUp's dashboard (wanted; README) |
| U4: never made, "Mark as handled", a part refund | refused without end | **unchanged: refused.** README and the text below say what helps |

- U1 has a price on v0.45.1: a refund that was never made, with no decision, now blocks the other cards of its sale too. A refund of the whole first card frees them (tested).
- A damaged file of a refund from the old list (v1.13.0) stopped every refund of the shop. It counts as open on its own payment only.
- A record from before v1.14.3 names no sale. It counts on its own payment, made or not; for another card it is taken for another sale's, which must not be stopped. Repeating it writes the sale down.
- A refund with nothing older open makes the same two calls as before. A test counts them.

Red before the change (extract):

```
0 s later: "", 500 paid                                          (U1)
121 ahead "not_refunded" made=true at once: ""                   (U2)
another payment: "refund_not_sent"                               (damaged old file)
```

The order of two decisions has a test now. Mutations of the new lines: 25; two survive and change nothing that is sent.

**U5** (as Dojo's D3): a first refund that was never made but closed as *Refunded*, a second one made and closed as *Not refunded*, no booked amount from the till: the third went out. A refund that is done only by a manager's word (`said` in its record) explains no money at SumUp any more. The rule is not "has a SumUp refund id": SumUp's answer to a refund carries none, so our own confirmed refunds would then block every later one. Red: `legs=false: "", 600 paid`.

**U6:** the README said both "refund in SumUp's app" and "do not". It now says when.

**U4: why it stays, and the idea for later.** A rule was built and taken out again before release (it is in commit `5a551be`, `neverMade`): ten minutes after the first request, a new refund goes out when SumUp clearly shows that nothing went back, i.e. every row could be read, nothing is pending or incomplete, `refunded_amount` is there and all of it is explained. Nobody has proven that the real `refunded_amount` is right after a refund. A wrong refusal costs a visit to SumUp's app, a wrong refund costs money. The rule may come in a later version only after step 3b of `docs/sandbox-test-plan.md` has shown it, with the stop rule written there.

What helps on v0.45.1 until then:

- the first refund was made: refund the rest in SumUp's app or dashboard;
- it was not made: refund the whole payment on the till, or a part in SumUp's app or in cash, after a look at SumUp.

## Risks for the reviewer

1. **Till v0.45.1 cannot free such a payment** after "Mark as handled" (README has the way out). Before, another amount went out, which was right when it was meant as a second refund.
2. **If the real SumUp leaves `refunded_amount` out of the history**, "not refunded" never frees a payment; if it stays 0 after a refund was made, "not refunded" pays twice after two minutes. The documentation names the field; the sandbox check of 2026-11-17 did not record it. Step 3 of `docs/sandbox-test-plan.md` shows it.
3. A refund made in SumUp's dashboard and not booked blocks after "not refunded", as the contract says.
4. An open older refund that SumUp does not show, with no decision, still blocks (U4, unchanged).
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

Mutations: 28 of the new lines that compile; two survive and change nothing that is sent (more payments asked than needed; a record that cannot be ended is blocked again by the next step).

Not run: real SumUp, a till with `closed_refunds`. This repository has no test on the built module.

Merging to `main` tags v1.14.3 and publishes it by itself.
