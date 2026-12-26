# SumUp Card Payments — Universal Till plugin

Take card payments through **SumUp**, on the authorize-before-tender seam: the
till asks SumUp to charge the amount **before** completing the sale, and only
finishes if SumUp approves (a decline leaves the basket intact).

## Design note: SumUp has no direct equivalent to Stripe's online-charge fallback

`ut-plugin-payment-stripe` (the template this plugin follows) has two modes:
a real card-present flow via a paired Stripe Terminal reader, and a real
online/card-not-present fallback that can be **synchronously confirmed** in
one blocking API call even with no reader. SumUp's public REST API has no
equivalent second path: its Checkouts API produces a hosted payment page the
*customer* completes asynchronously, which cannot be confirmed within a
till's single blocking `payment.sumup.authorize` call without either polling
indefinitely past a reasonable checkout timeout or risking approving a sale
before the money is actually confirmed. SumUp's real product, in any case,
*is* the physical reader — that's what an in-person SumUp merchant actually
uses.

So this plugin has exactly one real production path (**with a reader
configured**) and one **demo-only** fallback (no reader configured), not two
real ones:

- **With a reader** (added on the till's Card readers page, Settings -> Payments -> Card readers; or the legacy hidden `sumup_reader_id` setting): drives a paired SumUp Solo reader
  via SumUp's Cloud API — starts a checkout on the reader, then polls the
  Transactions API for a terminal result (same shape as the Stripe plugin's
  Terminal-reader polling loop). The till waits 30 seconds for a card
  payment, so the customer has about 18 seconds to tap; then the plugin asks
  SumUp to terminate the reader checkout. SumUp does not confirm a terminate,
  so unless SumUp reports the checkout failed, the till shows the card as
  declined (`outcome_unknown`) and the plugin keeps the checkout on record.
  Tap **Pay** again on the **same basket**: if the earlier payment went
  through, it is approved without a second charge; if it failed, a new
  checkout starts. If SumUp still shows nothing, the plugin declines again
  without starting a new checkout until about 90 seconds after the first one
  started and the reader is idle, then starts fresh. If you change the basket
  instead, check the reader or the SumUp dashboard before charging again
  (ut-docs#6304).
- **With Test mode switched on** (`sumup_test_mode`, default off; v1.6.0): deterministic demo outcomes, no network
  call — same contract as `ut-plugin-payment-demo` (amount ending **.13**
  declines, **.99** times out, anything else approves). Useful for staff
  training/E2E tests, **not a real payment path**.

## Configure (plugin settings)

- **API key** (`sumup_api_key`) — the merchant's own SumUp API key (created in the SumUp
  developer portal, one key per merchant — nothing hardcoded).
- **Merchant code** (`sumup_merchant_code`) — the merchant's SumUp merchant code.
- **No affiliate key setting (since v1.9.0, ut-docs#6659).** Universal Till's
  own integrator/affiliate key (**not** merchant-specific) is built into the
  plugin source (`src/affiliate.go`, a hard-coded constant since v1.9.1: it is
  not a secret, it only attributes transactions to the affiliate account).
- **Affiliate app ID** (`sumup_app_id`) — the application identifier (App ID / Bundle ID) the
  built-in affiliate key was created for. Default `com.universaltill.pos`. Not a
  secret; SumUp wants it sent together with the key. Change it only if told
  to by Universal Till.
- **Card payment currency** (`currency`) — a picker (symbol + code + name; labels in EN/DE/TR). Default
  **Automatic**: the shop's own currency, read from the till through the core
  read view `shop.context.v2` (`view:shop` permission; the manifest asks for
  till 0.31.9+, the first release known to carry both the picker and the
  view). An explicit pick wins, but it must equal the sale's currency (see
  "Currencies"). Installs that saved the old free-text default `eur` keep
  that value: in a non-EUR shop they are now declined with
  `currency_mismatch` instead of silently charged in euros (switch the
  setting to Automatic) - but only while the view is readable; if the
  operator denies `view:shop` the old explicit `eur` is used as before.
- **Card reader ID** (`sumup_reader_id`) — no longer shown (v1.12.0, ut-docs#8253). Add readers on the till's Card readers page (Settings -> Payments -> Card readers, Universal Till 0.36.3 or later). The setting stays declared but hidden so a till set up earlier keeps its saved id. On a till older than 0.36.3 with no saved reader ID there is no way to add a new reader after this version: update the till first. Card payments need a reader: with no reader id and Test mode off
  (`sumup_test_mode`) a payment is declined `no_reader`; demo behaviour needs
  Test mode switched on.

## Currencies

- Offered: AUD, BRL, CAD, CHF, CZK, DKK, EUR, GBP, MXN, NOK, PEN, PLN, RON,
  SEK, USD — the currencies of SumUp's merchant markets per
  developer.sumup.com "Countries and Currencies" (checked 2026-10-25). SumUp
  publishes no separate list for the Reader/Tap to Pay API; its Reader
  Checkout docs accept any ISO 4217 code with an explicit `minor_unit`.
- **Zero-decimal currencies (CLP, COP, HUF) are deliberately excluded**, and a
  shop whose till currency is one of them (or any currency not 2-decimal) is
  declined (`unsupported_currency` / `unsupported_decimals`). SumUp documents
  `minor_unit` 0 for those three; supporting them needs a currency-aware
  divisor in `minorToMajor` (used for the tip), the reader request and
  the tip parser, plus agreement with the till's own decimals for them, none
  of which can be verified without a live SumUp sandbox. Money-critical, so
  not guessed; a later card can add them with tests.
- **Mismatch guard:** the charge currency must equal the sale's own currency.
  The till's `payment.sumup.authorize` event carries **no currency today**
  (only method, amount, reference; the refund event does carry one), so on a
  charge the sale currency is the shop's currency from `shop.context.v2`;
  when the host starts sending `currency` it takes precedence automatically.
  A mismatch is declined with `currency_mismatch` - amounts are minor units
  of the sale currency, so charging another would bill the wrong money.
  Applies to reader charges and reader-sale refunds; test mode charges
  nothing.
- **Fail closed:** with Automatic selected and neither the event nor the
  view telling the plugin the currency (`view:shop` not granted, view
  unavailable), a reader charge is declined with `currency_unknown` rather
  than guessed as euros. Test mode (no reader) only displays `eur`.
- Refunds: SumUp refunds in the original transaction's currency by amount;
  a sale charged in euros by the old default can only be refunded after the
  setting is switched to Automatic (the check needs the setting to match the
  sale's currency).
- AUD, CAD, MXN and PEN are offered on SumUp's merchant-market evidence only:
  SumUp's online Checkouts enum lacks them (it lists BRL CHF CLP COP CZK DKK
  EUR GBP HRK HUF NOK PLN RON SEK USD) and the Reader API publishes no list,
  so they fall under this README's "needs live sandbox verification" caveat.
- Decline codes: `currency_mismatch`, `currency_unknown`,
  `unsupported_currency`, `unsupported_decimals`.

## Refunds

Refunding a SumUp sale on the till refunds the original transaction
automatically (`POST /v1.0/merchants/{code}/payments/{id}/refunds`, body `{"amount": <integer minor units>}`, v1.11.0), looked up by the
transaction id of the original sale (see "Finding the original transaction"
below). It needs the `sumup_merchant_code` setting: without it a real refund
declines `no_merchant_code` (nothing is sent, and the old path is never used
as an automatic fallback). A refund whose reference is
not a `demo-` one always goes to SumUp, whatever the reader setting; a `demo-`
reference (a test-mode sale) is approved with nothing to send back. SumUp's
refund call has no idempotency key, so each refund has its own file on the till,
written and read back before SumUp is asked (v1.14.0; before, a list of the last
8, still read). A repeat of a finished refund is answered from it. If the file
cannot be written, nothing is sent: `refund_not_sent`.

**What the till is told (v1.14.0, ut-docs#8554).** SumUp's own code only goes to
the plugin's log.

| Code | Meaning |
|---|---|
| `refund_denied` | SumUp refused it (a definite 4xx). More than what is left on the payment: HTTP 400 `max_amount` in the sandbox, with `max_refundable_amount`; SumUp's page documents 422 `amount_too_high`. The plugin knows both (v1.14.4) |
| `refund_not_sent` | Certain: no refund request left the till. The plugin first reads the payment; without an answer (offline) it sends nothing. Also: another refund on this payment is still open, see below |
| `refund_outcome_unknown` | Every doubt: no reply, 5xx, 3xx, 408, or an earlier try of this refund that is still open |
| `refund_partial` | A split refund: one part went back, a later one did not |

**A refund without an answer.** The next try reads the payment at SumUp first: its
refund events and its rows in the transaction history (the sandbox showed both, and
the new `refunded_amount`, when they were read five seconds after a refund).

- The same refund again: one refund of this amount at that moment means that it
  went through. A refund of the whole payment is sent again, because SumUp refuses
  more than what is left; "nothing is left" then means that the first request went
  through (if this till has no other refund on that payment). A part refund is **never** sent again, however long ago
  it was: SumUp not showing it proves nothing. It stays `refund_outcome_unknown`.
- A new refund on the same payment, or on another card of the same sale (v1.14.3),
  while the first one is not settled:
  - SumUp shows the first one, or a pending refund: nothing is sent, whatever the
    amount (`refund_not_sent`).
  - SumUp shows nothing: nothing is sent either, however long ago the first one was
    (`refund_not_sent`). Only a refund of the whole payment may still be tried on the
    same card when nothing is pending, because SumUp refuses more than what is left.

  After `refund_not_sent` the sale stays usable and cash is possible, but **look at
  SumUp before you pay cash**: the first refund may have gone through.

**"Refunded" is only said for the refund that was made.** The plugin never reports an
older refund as the success of a new one (v1.14.0 did). The older one is settled by
repeating it, by the manager's decision, or once the till has booked everything SumUp
shows (`refunded_amount`). Until then **no** other refund of that payment is sent,
whatever its amount (v1.14.3; before, another amount was sent beside it). After that a
second refund is a real one and is sent.

**The manager's decision** (`closed_refunds`, from a till with universal-till PR 3139;
older tills do not send it). It comes with the next refund of the sale and counts
only for the refund it names:

- *Refunded*: that refund is done. The new one is sent.
- *Not refunded*: the plugin asks SumUp, on every refund that carries the decision.
  The new one is sent only when SumUp shows that the first one was not made. Nothing
  is sent, whatever the new amount, when SumUp cannot be read completely or leaves out
  the refunded total, shows a pending refund, shows any money given back that the till
  has not booked, or when the first request is less than two minutes old. SumUp's
  record counts more than the choice.

**A payment stays blocked** while SumUp shows the first refund and the till has not said
that it counted it, or while SumUp does not show it and nobody decided. The other cards of
the same sale are blocked with it. The way out:

| Till | How |
|---|---|
| v0.45.1 and older | Not after "Mark as handled": these tills send neither the decision nor what they booked. Refund the rest in SumUp's own app or dashboard. This also holds for a first refund that was already settled as "made" by v1.14.2: before the update another amount still went out, now nothing does. If the first refund was **not** made: a refund of the **whole** payment on that card works on the till, and it frees the other cards of the sale too. For a part, look at SumUp first, then make the refund there or give cash. |
| a till that sends `closed_refunds` (universal-till PR 3139 and its follow-up, in no release on 2026-12-25) | The manager chooses *Refunded* for the first one, or *Not refunded* when SumUp does not show it. |
| a till that sends `refunded_amount` (same) | Also without a decision, once everything SumUp shows is booked. |

**Repeating a refund at once.** If the same refund is still running in another
call, the repeat sends nothing and answers "outcome unknown". After two minutes
repeating the same refund works again.

**The way out for the shop, till v0.45.0.** While a refund is unknown the sale
takes no other refund, cash neither.

1. Open the refund screen of the sale and repeat the same refund (online).
2. Still unknown: look at the payment in the SumUp app or dashboard.
3. Restart the till. The refund is then listed under Settings > Payments >
   Payments needing attention. A manager chooses "Mark as handled" (PIN).
   Do this only when repeating did not help: a refund marked as handled cannot be
   repeated, and the till does not record that the money went back.
4. The money did not go back: refund it in cash. A card refund of a part stays
   blocked on this sale; one of the whole payment may still work. Refund the whole
   payment on the first card before you refund another card.
   The money did go back: do not pay again. Every other card refund of this sale is
   refused with `refund_not_sent`; make it in SumUp's own app or dashboard.

**Do not refund in SumUp's own app while the refund can still be repeated on the till.**
Only when this plugin keeps refusing (table above), refund there and write it down: the
till does not know that refund.

**A split refund that is repeated (v1.14.4).** A refund over two or more SumUp payments was
interrupted, and a part was never sent. On the repeat the plugin first compares that payment's
`refunded_amount` at SumUp with what this till has recorded. It sends the part only when SumUp shows
no money back that the till does not know. Otherwise, or when SumUp cannot be read, has a refund pending or leaves the
total out, nothing is sent and the answer is `refund_outcome_unknown`. The same when the first part is
settled only by "nothing is left": SumUp's app may have given back all parts.

- The shop sees: "The payment provider did not confirm this refund, so it may already have been sent to
  the customer", and the sale takes no other refund.
- SumUp could not be read: repeat the same refund later. It then finishes by itself.
- Somebody refunded in SumUp's app: repeating does not help. Look at **every** SumUp payment of the
  sale in SumUp's app and refund there only what is still missing. Then a manager closes the refund under
  Payments needing attention: "Mark as handled" up to v0.45.1 (restart the till first; the till does not record that
  the money went back), *Refunded* on a till that has that choice. Do not refund that sale on the till again.

**Do not go back to an older plugin version while a refund is open.** v1.13.0 and older
do not read the new record and could send the refund a second time.

A till with universal-till PR 3128 lists an unknown refund at once, without a restart.

**A sale while the shop is offline.** The plugin asks for the reader's status before
it starts a payment. No answer: nothing was sent, `network_error`, the basket is
free and cash works (on Pay again after an unknown payment it is
`outcome_unknown`, see below). If the connection drops with the start request itself, the
card may have been charged: `outcome_unknown`, the basket is locked, and Pay again
once online settles it. Until the earlier payment is found, Pay again stays
`outcome_unknown` whatever else is wrong (reader, key, currency, connection, test
mode switched on). If it never settles, check SumUp and clear the basket.

**Pay again after a payment that was never found (v1.14.1).** Sometimes SumUp
never shows the first try at all: no payment, no failure. After 90 seconds with
an idle reader the plugin starts a new payment on Pay again, so the customer
can still pay by card. But nothing proves that the first try took no money.
So while SumUp does not show that try as failed or cancelled:

- a card that pays on the new try is approved as usual;
- every other answer of the new try shows as **outcome unknown**: a refused
  card, a time-out, no connection, a refused start, a missing key. The basket
  stays locked. The till's payment check (outcome lookup) says "pending". Before you take cash, check the payment in the SumUp
  app or dashboard. A manager then clears it under Payments needing attention.
- if the first try shows up as paid later, the next Pay approves that payment,
  stops a later try that may still wait on the reader, and starts nothing new.
- after three tries without proof no new one starts on that sale.

**`not_charged` (v1.14.1).** A declined payment carries `"not_charged": true` only
when SumUp showed every try of that payment as failed or cancelled. A till that
knows the field can then tell the cashier that no money was taken. Older tills
ignore it, and the cashier sees the same decline as before.

**Reader start refusals (v1.10.0, ut-docs#6961).** When SumUp refuses to start a
reader checkout, the sale declines with a specific code the till shows in
plain words: `reader_busy` (another payment is pending on the reader; it clears
within about 60 seconds), `reader_offline`, `no_reader`, `auth_failed`
(credentials or merchant settings refused), otherwise `reader_start_failed`.
Nothing is charged on any of them.
Only a 4xx counts as a refusal; any other non-2xx start reply (e.g. a 3xx) is treated like a lost reply: the reader is stopped and the sale looked up (v1.10.1, ut-docs#6987).

**Split-tender refunds (v1.7.0, ut-docs#6603).** When the original sale used
two or more SumUp payments, the till sends each one's own `refund_amount`
(minor units). The plugin then refunds exactly that on each transaction, in
order, and never chooses a transaction itself. Nothing is sent unless the whole
allocation is valid: a missing or non-positive amount, an amount above the
leg's amount plus tip, a total that differs from the refund, or a missing
reference declines `invalid_refund_amount` / `unknown_original_payment`; more
than 16 legs declines `too_many_original_payments`. If a later leg is refused after
an earlier one was refunded, the answer is `refund_partial` (money has already
moved; nothing is rolled back). Repeating the same refund finishes only the
legs not yet done, from the same record (it holds the state of each leg). A leg
whose reply was lost follows the rules above. After one leg went through, a
repeat that stops early (no key, no merchant code) is `refund_outcome_unknown`. Without `refund_amount` the single-transaction
behaviour above is unchanged, and records written by v1.6.0 are still read.
Downgrading to v1.6.0 after a split refund is not supported. Until the till
shows these codes, it shows its generic "declined" text for them. Tested
against fakes only, not a live SumUp account.

### Finding the original transaction (v1.4.0, ut-docs#6438)

The plugin finds the transaction in this order: the reference the till itself
stored with the sale (`transaction_ref`, `original_payments`, newer till
versions), then the plugin's own link file, then the per-sale keys written by
v1.3.0 and older (still read, never written again). Until the till stores the
reference itself, the plugin links each sale to its transaction in 256 fixed
files in its own blob store (`blob:own`, at most 8 MiB, oldest first out). A
sale that could not be linked safely (for example two card sales of the same
amount settling at the same moment) is **not** linked; refunding it declines
with `unknown_original_payment` and must be done in the SumUp dashboard. The
plugin never guesses a transaction. Before v1.4.0 a till stopped linking new
sales after about 1,000 card sales (the host allows a plugin 1,024 storage
keys); update the plugin by hand on each till, plugins do not auto-update.

## Reader per call and reader state (v1.8.0, ut-docs#6566)

A till with a reader registry names the reader for each card sale (`reader_id`
in the authorize payload). The plugin uses it instead of the hidden `sumup_reader_id`;
with no `reader_id` (an older till, or a single-reader till) it uses the
hidden setting exactly as before, so v1.x stays backward compatible, and with no id
anywhere the decisions are unchanged (`no_reader`, or demo in test mode). The
id must be 1 to 64 letters, digits, `_` or `-` (ids seen are `rdr_...`; the
prefix is not enforced because it is unverified against the live API). A
payload id that does not match is declined with `invalid_reader` before any
SumUp call, and the setting is **not** used instead (that would charge a
different physical reader). The id goes into a SumUp URL path, which is why it
is checked.

The plugin also answers the read-only hook `payment.sumup.readers`
(`{"op":"state","readers":["rdr_..."]}`, at most 16 per call) from
`GET /v0.1/merchants/{code}/readers/{id}/status`: ONLINE and IDLE is `ready`,
ONLINE in any other state is `busy`, OFFLINE is `offline`, a 404 is `offline`
with `reader_unreachable`, and anything unclear (or a rejected key) is
`unknown`. Nothing is changed on the reader. The status shape is the one the
plugin already relies on for its retry check; it is not verified against a
physical reader.

Refunds still go by the original transaction (`transaction_ref`). A `reader_id`
on `original_payments[]` is accepted and ignored: a removed or offline reader
never blocks a refund. Amounts to the reader checkout stay integer minor
units; reader ids are logged masked at most.

## Outcome lookup (v1.14.5)

Hook `payment.sumup.status`: what SumUp knows about a payment whose outcome the
till does not know (ut-docs#6577). It works for every shop; up to v1.14.4 it was
part of the preview below, and a till that asks would have kept the sale locked.
It only reads. `approved` needs the amount the till asked for, `declined` and
`cancelled` need SumUp's own FAILED or CANCELLED, and everything else is
`pending`. A checkout that is over but has no transaction is believed after 60
seconds, counted from the first time the till asked. The card lines for the
receipt are sent only with the preview on.

A payment is started only when the plugin could save its record of it. If it
cannot, nothing is sent and the till says that the card reader could not start
(`reader_not_ready`).

### How long a payment can be looked up (v1.14.7)

The plugin keeps its records of up to 64 payments. When the list is full, a
the oldest payment whose end is known goes first, paid or not. So an unclear
payment can still be looked up after any number of clear ones (ut-docs#8857;
before, eight later payments pushed it out).

Only when all 64 are unclear does the oldest one go. The till then answers "the
provider cannot say yet" for it: it stays on the till's list for a manager, who
must look it up in SumUp. The plugin's log says when that happens.

Without a record, only a paid SumUp Go payment can still be found (Go is part of
the preview below), by the reference the plugin gave it. For a Solo payment that is not possible: its
reference contains the start time, which the till does not send.

## Stop after New sale (v1.14.6)

When a payment is unclear and the cashier presses **New sale**, the till calls
the hook `payment.sumup.cancel` (ut-docs#8848). No payment call runs any more, so
the hook stops the Solo reader itself. This works for every shop.

SumUp's stop call does not name a payment: it stops whatever the reader shows.
So the plugin sends it only while SumUp says that this payment's own checkout is
still `pending`, and then reads the checkout again, for up to 3 seconds, to see
that it is over. In every other case it stops nothing and says so to the till:
the reader **may still ask for the old amount and must be cancelled there**.
That is so when SumUp's answer to the start of the payment was lost (then there
is no checkout to ask about), when the reader or the internet is off, for an
`expired` checkout, and for SumUp Go.

A stop is no proof that nothing was paid. The payment stays on the till's list
for a manager until SumUp shows how it ended.

**Cancel right after Pay again (v1.14.9, ut-docs#8948).** Tills v0.44.0 to
v0.46.1 send an unclear payment to the plugin again when the cashier taps Pay
again, and the plugin starts a new checkout when the earlier one is over. A
Cancel that came after that Pay, but before the plugin had started on it, now
stops the new checkout too: the answer is `cancelled`. A Cancel from before the
Pay does not. The plugin compares the times at which the till sent the two.

## Find readers (v1.14.8)

On the till's Card readers page, Find readers lists the readers that are paired
with the shop's SumUp account (at most 16) and whether they are online. If
there is no list, the till says why: no key or merchant code, a refused key, no
connection, or an error at SumUp. "No readers found" means that SumUp has no
paired reader. Before v1.14.8 it always said that.

## Capabilities preview (off by default, UNVERIFIED)

Built and tested only against a fake SumUp made from SumUp's published API
docs, never against a real SumUp account, so all of it is switched off. The
hidden setting `sumup_capabilities_preview` (default `false`; set to `true`)
turns it on for one shop. While it is off, a card payment runs as in v1.12.0.

With it on (v1.14.0):

- **Time to pay**: the plugin follows the payment as long as the till allows
  (`authorize_wait_seconds`, Universal Till 0.45.1 or later, 2 to 4 minutes by
  the shop's own setting). An older till allows 30 seconds: the customer then
  has about 18 seconds, as before.
  Of the till's longer waits the customer gets at least 2 minutes; the last
  70 seconds go to finding out how a stopped payment ended.
- **Cancel on the till** (hook `payment.sumup.cancel`) stops the Solo reader,
  also when it is pressed before the plugin has started.
  The sale ends `cancelled` only when SumUp confirms it; a customer who had
  already paid is still approved.
- **A definite end**: the plugin reads "Get a Reader Checkout", so a payment
  nobody finished is `reader_timeout` and a failed one `payment_failed`. SumUp
  can show a transaction 40 seconds late (sandbox, 2026-11-17), so an end
  without one is believed only after 60 seconds, counted across taps on Pay.
  Without that proof it stays `outcome_unknown`, and the next tap on Pay
  settles it first and never starts a second payment by itself. If SumUp has
  no checkout to ask about and the reader has been idle for a minute, that try
  ends `outcome_unknown` too (v1.14.1; before, `reader_timeout`): see "Pay again
  after a payment that was never found".
- **Tip screen**: `sumup_tip_percents` (three percentages) and
  `sumup_tip_timeout` (30 to 120 seconds). It is left out when the till does
  not wait long enough for it.
- **Card lines on the receipt**: scheme, last four digits, how the card was
  read, authorisation code and SumUp's transaction code, sent as
  `receipt_text` (printed by Universal Till 0.45.0 or later). SumUp's API
  gives no AID. The hook `payment.sumup.receipt` stays available.
- **SumUp Go**: `sumup_reader_kind` = go. SumUp only accepts the request at
  first, so the plugin looks at the transaction every 2 seconds until it is
  final. SumUp documents no way to stop a Go payment: no Cancel, and an
  unfinished one is `outcome_unknown`.
- **Reader setup card** (pair, rename, unpair, menu lock, each behind the
  manager PIN). The card is not in the
  released manifest: tills older than 0.43.0 would refuse the whole update.
  `scripts/dev-bundle.sh` builds a debug bundle with it
  (`setup-manifest.json`).

## What's still manual

The SumUp affiliate key is generated in the SumUp developer portal
(Affiliate Keys) for the application identifier `com.universaltill.pos` and
is a hard-coded constant in `src/affiliate.go` (owner decision 2026-11-19,
ut-docs#6659; not a secret). A new key means a new constant and a new release.
Each merchant separately creates their own
`sumup_api_key` + `sumup_merchant_code` and pairs their own reader, added on the till's Card readers page.

## Localization (ut-docs#1883, scoping note)

Since v1.5.3 every setting also has a `label` and `help` key
(`payment_sumup.<name>.label` / `.help`) in `locales/en.json`, so the settings
page shows names instead of raw keys (hover shows the key). These new keys are
English only: other languages come later through Weblate (ADR-0160 §2), and
German/Turkish tills show English for them meanwhile (the till falls back to
`en.json`). `scripts/guard-plugin-i18n.sh` only notes such missing keys.

As of v1.2.0 the plugin ships `locales/{en,de,tr}.json` for the currency
setting's label, help and option labels (the settings page resolves them).
The payment entry's own label ("Card (SumUp)") is still not translated, for
the reason below.

History (ut-docs#1883 note, before v1.2.0): this plugin shipped **no
`locales/*.json`**. Investigated and found genuinely blocked, not skipped: the plugin's only
UI-facing string is its `payment` entry's `label` ("Card (SumUp)"), and core
copies that verbatim into the `payment_methods.name` DB column at
install/sync time (`SyncPluginPaymentMethods`) — the Pay-tab tender buttons
(`web/ui/pages/index.html`) then render `.Name` raw, with no call to `T`
anywhere in that path. Unlike the `export`-entry picker in
`ut-plugin-tax-de` (ut-docs#1883's other half, fixed with a small template
change), there is no render-time `T` call here to hook a locale-key
convention into — the string is baked into a DB row at sync time, once, for
every payment plugin in the ecosystem, not just this one. Shipping a
`locales/de.json` mapping a key this plugin's manifest doesn't use would be
inert: nothing would ever look it up. Fixing this needs a cross-cutting
core change (resolve the payment method's display name through the
translator at render time, or re-sync it whenever the locale changes) that
affects every payment plugin, not a per-plugin locale file — tracked as its
own follow-up rather than attempted piecemeal here. `scripts/guard-plugin-i18n.sh`
is still wired into this repo's CI (ut-docs#1882) and passes cleanly with no
`locales/` directory. `scripts/package.sh` was also updated in this same
change (ut-docs#1883 review, F1 — found in `ut-plugin-tax-de`'s sibling
change: its `package.sh` shipped a real German-pilot regression by omitting
`locales/` from the release artifact) to include `locales/` in the packaged
archive whenever the directory exists, so this repo is ready to adopt the
convention the moment core's render path exists, with no packaging gap
waiting to bite on day one.

## Tips

With a reader configured, **and tipping already enabled in the merchant's
own SumUp device/profile settings**, a tip the customer picks on the
reader itself syncs back to the till automatically — no manual re-entry by
staff. The plugin reads the transaction's `tip_amount` back on the same
poll used for the approve/decline outcome and reports it on the approve
response; the till's `completeTender` applies it to the payment even
though the original tender request carried no tip (there's no other way
for the till to learn it before the customer interacts with the reader).
Demo mode (no reader) never reports a tip — there's no real reader
interaction to read one from.

**Not done**: this plugin's reader-checkout request sends no tipping
configuration of its own — it relies entirely on tipping already being on
in the merchant's SumUp profile. If it isn't, the reader simply never
prompts for a tip and this feature silently does nothing (not an error,
just a no-op). SumUp's published Cloud API docs had no documented
per-checkout field to enable tipping at write time; revisit if one turns
up.

**Seen in the sandbox only**: `tip_amount`'s presence/type on the
Transactions API response wasn't confirmed against a live merchant account
— assumed to be a decimal major-unit number (the sandbox showed `0.0` for a payment
without a tip and `0.8` for a tip of 0.80 on 2026-12-26), converted to minor units. This is decoded independently
from the transaction's own id/status (`parseTipAmountMinor`,
`src/convert.go`) specifically so a wrong guess about `tip_amount`'s shape
can only ever cost a missed tip — it cannot turn a card the customer
already successfully tapped into a false decline, and a wrong *type*
guess (e.g. if the real field turns out to be integer minor units already,
not a major-unit decimal) would silently apply a tip 100x too large rather
than failing loudly. Verify both the presence and the units against a real
merchant account before relying on this in production; until then, treat
any live tip amount on a receipt as unconfirmed.

## Endpoints used (confirmed against developer.sumup.com, 2026-07-27)

- `POST /v0.1/merchants/{merchant_code}/readers/{reader_id}/checkout` —
  start a reader payment. The body carries `total_amount` and an
  `affiliate` object `{app_id, key, foreign_transaction_id}`; `foreign_transaction_id`
  is `ut-<till request id>-<start time>`. **Verified 2026-11-17 in the SumUp
  sandbox** (Virtual Solo only, no physical reader tested): this body is
  accepted with HTTP 201. It follows SumUp's create-checkout reference
  (developer.sumup.com/api/readers/create-checkout, `app_id` and `key` both
  required once `affiliate` is sent), which is authoritative: SumUp's
  affiliate-keys doc page still shows an outdated `{checkout:{amount}}`
  wrapper. The sandbox affiliate key is separate from the live one. A second
  checkout while one is pending answers 422 `READER_BUSY`.
  If the reply to this call is lost, the reader is terminated and the sale is
  looked up with `GET /v2.1/merchants/{code}/transactions?foreign_transaction_id=…`;
  a payment found that way is approved, otherwise a re-tap of Pay settles it.
  Verified in the sandbox: that lookup answers 404 `NOT_FOUND` while the
  checkout is pending, then 200 with the status. A declined card (11.00 GBP)
  and a terminate (HTTP 202) both end `FAILED` with no reason, so they cannot
  be told apart.
- `GET /v2.1/merchants/{merchant_code}/transactions?client_transaction_id=…`
  — poll for the reader payment's outcome (`SUCCESSFUL`/`FAILED`/
  `CANCELLED`) and tip (`tip_amount`, see "Tips" above). **Needs sandbox
  verification**: the list response envelope (bare array vs. an `items`
  wrapper) wasn't confirmed; the plugin handles both defensively.
- `POST /v1.0/merchants/{code}/payments/{id}/refunds` — refund (v1.11.0,
  ut-docs#6695), body `{"amount": <integer minor units>}` (`1250` = 12.50),
  any 2xx (201) is success. **Verified in the sandbox on 2026-12-26** with direct API
  calls, see "Verification status": `300` gives back 3.00, and `{id}` is the
  transaction `id`, our stored `transaction_ref`. A 404 declines `refund_denied`; the plugin
  never retries on the legacy path (it could refund twice). Earlier versions
  sent `POST /v0.1/me/refund/{txn_id}`, which the hidden setting
  `sumup_refund_legacy_api` = `true` still chooses by hand, with a major-unit decimal (answered 204
  in the sandbox 2026-11-17, full refund only); SumUp dropped it from its spec
  in April 2026. A refund shows as a separate history entry; the original keeps
  `SUCCESSFUL`, also when all of it went back, so refund state is read from the events and the history. `src/refund_units_test.go`
  pins 12.50, a partial leg, a reversal and a penny.

## Test mode (setting `sumup_test_mode`, default off)

Without test mode, no reader id declines `no_reader` (API key set) or
`no_api_key`; it is never a silent demo approve (ut-docs#6599).

Deterministic outcomes, like a demo terminal — no real money, no network
call:
- amount minor units ending in **13** → declined
- amount minor units ending in **99** → timeout (declined)
- anything else → approved

Verified end-to-end against the real wazero host runtime (not just "the Go
code compiles") — every branch above, plus the settle-then-refund path,
run through `universal-till`'s actual `WasmRuntime.HandleEvent`.

## Build

```sh
bash scripts/build.sh   # -> bin/plugin.wasm (GOOS=wasip1 GOARCH=wasm)
```

The affiliate key is the constant in `src/affiliate.go`; the build has no key
injection. For sandbox checks edit the constant locally and never commit it;
the sandbox key is separate from the live one.

## Verification status (2026-12-26)

Verified in the SumUp **sandbox only**; no physical reader has been tested.
Sandbox readers are Virtual Solo (virtual-solo.sumup.com), which is not a
substitute for a physical Solo. It came online only in a clean browser window
(a normal session got a 403 on its WebSocket) and only for a short while, so
pair and run all tests right after getting the pairing code. Still unverified: a tip on a real
reader, the `client_transaction_id` poll's response envelope, and the live affiliate key
on a live reader.

**Refunds, sandbox, 2026-12-26** (one payment of 10.00 GBP; SumUp's API called directly by
a script, the answers are in `src/testdata/`). Proven:

- the amount is in minor units, and part refunds work: 3.00, 3.00 and 4.00 went back;
- SumUp refuses more than what is left: HTTP 400 `max_amount` with `max_refundable_amount`
  400, and 0 when nothing is left;
- the payment's row in the history says `refunded_amount` 0, 3, 6, 10, five seconds after each
  refund. The transaction itself has `null` there;
- a refund is an event and a history row, status `REFUNDED`, with a **positive** amount. Two
  equal refunds have two event ids. The id in the refund's own answer is another one;
- payouts are in the same event lists and change nothing;
- a payment of 8.00 with a tip of 10 % chosen on the reader: `amount` 8.8, `tip_amount` 0.8. A refund of
  880 gave all of it back; its history row has the payment's `transaction_code`, and the transaction
  still says `SUCCESSFUL`.

**Payments, sandbox, the same day** (Virtual Solo, API only): a declined card is `FAILED` about three
seconds after the start, and the checkout says `failed` with `payment_status` `failed`. After a terminate the
transaction was `FAILED` at once. Pay and terminate at the same moment: once the checkout said `cancelled` with
`payment_status` null while the transaction was `PENDING`, then both failed; once the terminate was answered
202 **and the payment went through**. So a 202, or `cancelled` without a `payment_status`, is no end, as the
plugin has it. A start on an offline reader is refused with 422 `READER_OFFLINE`.

Not proven: this plugin on a till against SumUp, a real card or reader, how late a payment can show at worst, a refund that is still pending, the history a day later, a refund
in SumUp's own app, and the hidden old refund call with a part refund.

## Settlement parsing for reconcile (ut-docs#6579)

`src/reconcile.go` holds the pure functions behind a future
`payment.sumup.reconcile` event (ADR-0201): `parsePayouts` (`GET
/v1.0/merchants/{code}/payouts`, scope `payouts.read`), `parseHistoryPage`
(`GET /v2.1/merchants/{code}/transactions/history`, with its `next` link) and
`buildReconcile`, which joins them on `transaction_code` and returns
`{lines, payouts, cannot_match}`. Money is parsed from the decimal text into
signed integer minor units (never float64; a sub-penny amount is refused, not
rounded); `12.50` with fee `0.19` is gross 1250, fee 19, net 1231. A line's
`transaction_ref` is the history `id`, which is what `.authorize` returns.
Refund, charge-back and other deduction records become `refund`, `chargeback`
and `adjustment` lines, always negative. A payout record with no matching
history, or an amount that is not exact, goes to `cannot_match`, never dropped.
A 403 is `scope_missing` (the key needs `payouts.read`), never an empty result.
No event route, storage or HTTP calls yet: the host side is universal-till#6578.
Fixtures are from SumUp's published schema, not yet a sandbox merchant.
