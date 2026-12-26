# Review record: a Cancel right after Pay again also stops the new payment (v1.14.9, ut-docs#8948)

**Independent review: approved for f0e79d6 (2026-12-26), two low findings. After it only tests and this record changed.**

## Why

A Solo payment was unclear and its checkout still open. The cashier taps Pay again, then Cancel, and the plugin handles the Cancel first. v1.14.8 stopped the old checkout, answered yes and kept no note.
Pay again then found the old checkout over and started a new one. Found by reading, proven in the SumUp sandbox on 2026-12-26: Cancel taken, then 3.00 charged.

## Who is affected

- Preview off (the default), Solo. With the preview on, and for SumUp Go, a repeat that settles an earlier payment never starts another one in the same call.
- Tills v0.44.0 to v0.46.1: they have the Cancel and send the same request id again. From v0.46.2 the till asks `payment.sumup.status` first and does not start a payment that is still open or over (read in `authorizeLeg`).

## What changed

- The hook notes the Cancel with the time the till sent it (`stop_asked`). Pay again reads the note after it settled the old checkout and before it starts a new one.
- A Cancel sent in the same second as the Pay, or later: `cancelled`, `not_charged` (`outcome_unknown` when an earlier try has no proof, `finishSale`). An earlier Cancel: a new payment, as before.
- The till's own times are compared (`timestamp` of the event, in every till since v0.36.3), not the plugin's start.
- A note that cannot be stored: the hook answers no.

## Compared with the Stripe plugin (v1.16.6)

Stripe compares the Cancel with the start of the authorize call, so a Cancel handled before that start is not followed there. Stripe can use the same event time.

## Risks for the reviewer

1. **A wanted Pay must not be stopped.** Same second = the Cancel wins: the cashier sees "cancelled, nothing was charged" and taps Pay once more. The same after the till's clock was set back.
2. **Two calls side by side.** The hook writes its note and then looks at `running`; Pay again writes `running` and then reads the note. One of them sees the other. If both do, the till hears no from the hook and `cancelled` from the payment.
3. One place for the note: a Cancel of another payment replaces it. The till has one open sale at a time.
4. Still open: a Cancel during a running call is refused with the preview off, as before, and also when no earlier checkout is on record.
5. Left over: the till marks the payment active just before it makes the Pay event. If it stalls there for a second, a Cancel can carry an earlier time than the Pay and is not followed. The card can then be charged; the sale is recorded as paid.

## Tests

`src/cancelnext_test.go`, red first (2 checkouts, 1 charged). Mutations, each fails a test: `>=` to `>`; any earlier Cancel followed; another payment's Cancel followed; no check in `try()`; the hook says yes without a stored note; look before write; the send time not passed on (`planCharge`; for `main.go`, which no test can run, a test reads the source line); the Cancel's handling time instead of its send time. The last two were added after the review.

## In the SumUp sandbox

Virtual Solo, 3.00 each, the plugin's Go code against SumUp's real API (`cancelHookFromSettings`, then `readerCharger.run`), no till in between.

| Case | v1.14.8 | v1.14.9 |
|---|---|---|
| Pay again sent, then Cancel, then the call starts | Cancel taken, new checkout, 3.00 charged | Cancel taken, no new checkout, `cancelled`, not charged |
| Cancel, a second later Pay again | paid once | paid once |

The 1.14.9 package on a till v0.46.2: a 3.00 sale was paid once. Before it, a first try on that till was stopped after about 2 s because the plugin had just been allowed (a till fault, fixed in universal-till PR 3180).

Not run: this order of events on a till (the moment is too short to hit), a real Solo.
