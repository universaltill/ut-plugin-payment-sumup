# ut-plugin-payment-sumup — notes

A WASM (`GOOS=wasip1 GOARCH=wasm`) **payment** plugin, built from
`ut-plugin-payment-stripe`'s template (its `CLAUDE.md` says as much: "Template
for other API-based gateways ... swap the endpoint, auth, and request/response
shaping"). Hooks `payment.sumup.authorize` (blocking, pre-tender): exit 0 =
approved, non-zero = declined.

Unlike Stripe, SumUp has no synchronous online-charge API a till can confirm
within one blocking call — see README's "Design note" for why. So there are
two branches, not two *real* payment paths: reader-driven (real, needs a reader id: per-call `reader_id`, or the hidden legacy `sumup_reader_id`) and demo (no reader, deterministic, same contract as
`ut-plugin-payment-demo`).

Reader flow: `POST /v0.1/merchants/{code}/readers/{id}/checkout` with
`total_amount{currency,minor_unit,value}` (minor units — no conversion needed,
the till's event payload amount is already minor units) + a top-level
`affiliate{key}` object, then polls `GET
/v2.1/merchants/{code}/transactions?client_transaction_id=…` once a second for
a terminal status inside the till's 30 s gate (see the 2026-11-16 note below). Refund (v1.11.0, ut-docs#6695): `POST /v1.0/merchants/{code}/payments/{id}/refunds` with
`{"amount": <integer minor units>}`, same units as the reader endpoint; needs
`sumup_merchant_code` (missing = decline `no_merchant_code`, no automatic legacy fallback;
unit-tested in `src/refund_units_test.go`). The retired `POST /v0.1/me/refund/{txn}`
(major-unit float) is used only with the hidden switch `sumup_refund_legacy_api`. `{id}` is the transaction
`id`; part refunds and the unit were verified in the sandbox on 2026-12-26 (API only,
README "Verification status"). Refund success is any 2xx, 201 (checked via the host's
`status` field on the `http_request` response envelope — see
`internal/plugins/wasm_hostfns.go` in `universal-till`, NOT an empty-body
heuristic).

**Verified 2026-07-27** against the real host runtime (`universal-till`'s
`WasmRuntime.HandleEvent`, wazero, not just a Go build): demo-mode
approve/decline/timeout, settle-then-refund storage round-trip, and — the one
real bug this verification pass caught before shipping — a `.refund` event
with no reader configured used to fall into the demo authorize-decision
switch (checking `amount % 100` as if it were a fresh charge) instead of
being treated as "nothing real to refund, no-op approve"; fixed by handling
`.refund` before the demo/reader branching, not inside it.

**Sandbox status:** the reader checkout (affiliate placement), lookup and terminate
were verified in the SumUp sandbox on 2026-11-17 (Virtual Solo only, see below and
README); the v1.0 refund on 2026-12-26 (API only); the tip field the same day; the transactions-list envelope is
still unverified (flagged in code comments and the README). Verify them against
a real merchant account before a live reader ships.

**2026-08-01 — tip auto-sync (v1.1.0, ut-docs#43):** the reader flow now
reports a tip back on the approve response's `tip_amount` field (integer
minor units) — `universal-till`'s `completeTender` reads this and applies it
to the payment even though the tender request itself carried no tip (the
customer only picks a tip on the reader, after the till already sent the
charge amount). Depended on `universal-till`'s core `payments.tip_amount`
field (already shipped 2026-07-28) and a new response-carrying path on the
plugin event bus (`EventBus.PublishAuthorize`, added alongside this). The
transaction's `tip_amount` field/units are a **NEW unverified assumption**,
same caveat class as the two above — see `pollTransaction`'s doc comment.
Pure conversion/parsing logic (`minorToMajor`/`majorToMinor`,
`parseTipAmountMinor`/`parseTransactionPoll`) now lives in `src/convert.go`
(no `wasip1` build tag) specifically so it has real `go test` coverage —
as does the no-reader test-mode decision, `demoAuthorize` in `src/demo.go`
(ut-docs#3057; `demo_test.go` also keeps manifest.json's description honest
about it). CI runs `go test ./...` since then. Everything else in `src/`
still has none (see below); this repo's
"verified against the real host runtime" claims above describe `universal-
till`-side verification this repo itself has no test file for, which is
worth closing with an actual harness here, not just relying on the host
repo's suite — see the follow-up note in this change's review record.

**Independent review caught a real bug before this shipped**: the first
draft decoded `tip_amount` as a fixed `*float64` on the SAME struct used
to detect the transaction's own id/status — since `tip_amount`'s shape is
an unverified guess, a wrong guess (this file's own `total_amount` field a
few lines up is an *object*, not a bare decimal — an equally plausible
shape for `tip_amount`) would have failed the whole parse, silently
discarding a real `SUCCESSFUL` transaction and declining a card the
customer had already been charged on. Fixed by decoupling tip parsing
from outcome detection (`json.RawMessage` + a separate, always-degrading
`parseTipAmountMinor`) — full record:
`docs/code-reviews/2026-08-01-reader-tip-authorize-response.md`.

**2026-10-25 — selectable currency (v1.2.0, ut-docs#5029):** `currency` is a
`choice` setting (default `auto`); `src/currency.go` (untagged, tested)
resolves saved choice > sale currency > `shop.context.v2` shop currency,
and declines `currency_mismatch` / `currency_unknown` / `unsupported_*` rather
than charge a guessed or wrong currency (the authorize event carries no
currency today). 0-decimal CLP/COP/HUF excluded on purpose (README
"Currencies"). Needs `view:shop` + `views_used`, `min_pos_version` 0.31.9 (now 0.36.3, #8253).

Build: `scripts/build.sh`.

**2026-11-16 — reader timeout (v1.3.0, ut-docs#6304):** the reader flow lives
in `src/reader.go` (untagged, `go test`-covered by `reader_test.go`, whose fake
follows SumUp's docs: transactions lookup 404 when none, terminate always 202,
async, no transaction left behind). The till kills an authorize call at 30 s
(`paymentGateTimeout`), so the flow polls 18 s, then `POST
/v0.1/merchants/{code}/readers/{id}/terminate` and re-checks until 24 s (no call
starts after that): SUCCESSFUL -> approve (with tip); FAILED/CANCELLED ->
`reader_timeout`; anything else -> `outcome_unknown` (a 202 proves nothing).
Checkouts are kept in ONE bounded storage key (`attempts`, at most 64 and
48 KiB, see `dropOne`; host cap is 1024 keys, no delete) under the till's request id, which the till re-sends on a
re-tap of Pay for the same basket (ut-docs#1762). A retry settles the old
checkout first: paid -> approve; failed -> fresh; no transaction -> fresh only
once 90 s have passed since it started and `GET .../readers/{id}/status` says
ONLINE + IDLE, else decline again without starting anything. A lost
checkout-start reply also terminates the reader. Never move the poll past the
host gate, treat a terminate 202 as "not charged", or drop a payment that
succeeded late.

**Refund links (ut-docs#6438, v1.4.0):** never one storage key per sale or
event (host cap 1,024 keys, no guest delete). `src/links.go` keeps sale ->
transaction in 256 fixed `blob:own` buckets (32 KiB each, FIFO);
`src/recent.go` keeps the last 8 approvals in `last_txn` (`recent`) and links a
sale only on a unique match (amount/window) or exactly by `authorize_request_id`,
never by the bare last approval. Core's `transaction_ref` / `original_payments`
are used first and need no plugin storage. Refund order and the decline
`unknown_original_payment` live in `src/refund.go`. All of it is untagged and
tested against fakes that enforce the real host caps (`refundlink_test.go`).

**Affiliate app_id + lost start (ut-docs#6561/#6440, v1.5.0; sandbox-verified, docs in 1.5.1):** the checkout
body's `affiliate` is `{app_id, key, foreign_transaction_id}` (setting
`sumup_app_id`, default `com.universaltill.pos`; empty key still refuses
`no_affiliate_key`). The Affiliate Keys docs page shows a `{affiliate, checkout}`
wrapper, the create-checkout reference (authoritative) is flat with
`total_amount` — we follow the reference. `foreign_transaction_id` =
`ut-<request id>-<start unix>`; a lost start reply stores it as the attempt Ref
(prefix `ut-` -> lookup by `foreign_transaction_id`, UUID client ids never
start with it). Verified in the sandbox 2026-11-17 (Virtual Solo only; see README).
The attempt (Ref = foreign id) is saved BEFORE the checkout POST, so a host
kill during a hung reply still lets the re-tap settle it; a 5xx or id-less 2xx
is treated as a lost reply (terminate + lookup, nothing after 24 s); a 4xx
clears it. Sandbox 2026-11-17: the lookup by
`foreign_transaction_id` answers 404 while pending, then 200; a matching `app_id`/key pair was accepted (a mismatch was not tested); foreign id has no documented length limit.

**Built-in affiliate key (v1.9.0; hard-coded constant since v1.9.1, ut-docs#6659):** the `sumup_affiliate_key` setting is gone (manifest + locales). `src/affiliate.go` holds the constant `universalTillAffiliateKey` (owner decision 2026-11-19: not a secret, it only attributes transactions to the affiliate account; a new key = new constant + new release). No ldflags/env/GitHub-secret injection any more (`scripts/build.sh` and release.yml are plain). `builtinAffiliateKey` (var, initialised from the constant) is only a test seam; a blank key still declines `no_affiliate_key`. `sumup_app_id` stays a setting. **Do not print the key in logs, PR text or review records.** A value saved in a till's old setting stays in the host DB, unread.

**Wire-level contract suite (ut-docs#6565, v1.5.2):** `src/contract_test.go` runs the reader flow and refund over real HTTP (paths, bodies, status codes; not headers/auth, the adapter is the test's) against a fake server modelled on the 2026-11-17 sandbox exchanges (lookup by `client_transaction_id` and the reply id field are assumed, not recorded) (flat `total_amount` + `affiliate{app_id,key,foreign_transaction_id}`, lookup 404 then 200, FAILED for decline and terminate, READER_BUSY 422, refund 204 as a separate entry). The suite caught that the checkout reply was only read as `data.client_transaction_id` while the sandbox note records it flat; `run()` now accepts both. Keep the fake in step with ut-docs#6561 when SumUp behaviour changes; no key is in the repo.

**Settings labels (ut-docs#6570, v1.5.3):** each setting's `label`/`help` are `payment_sumup.<name>.label`/`.help` keys in `locales/en.json`, English only (ADR-0160 §2; de/tr are not hand-written). `src/settings_labels_test.go` pins that every setting and option resolves.

**Refund safety + explicit test mode (v1.6.0, ut-docs#6598/#6599/#6606):** `src/refund.go` keeps a bounded `refunds` record (last 8, by event id): repeat of a done refund answered from it; lost-reply retry goes to the same leg only, full refund -> recorded, partial -> `refund_outcome_unknown`; a 5xx counts as unknown. Demo only with setting `sumup_test_mode`=on (`authorizeMode` in `demo.go`); refunds route by reference (`demo-` never calls the API). The stdout answer never carries `recent` (`updateLastTxn` copies the map); `declineAnswer` prints `decline_code` (incl. `outcome_unknown`) for core to read on exit 2.

**Per-leg refunds (v1.7.0, ut-docs#6603):** `src/refundlegs.go`. If any `original_payments[]` leg of a non-reversal refund has `refund_amount` (`*int64`, absent != 0), refund exactly that per leg in payload order; never pick a leg, never fall back to "next leg". `planLegs` validates everything before any call (`invalid_refund_amount`, `unknown_original_payment`, `too_many_original_payments` above `maxRefundLegs` = 16). Per-leg state lives in `refundRecord.Legs` (still one entry per event id, 8 max): `sending` + full leg -> resend, `sending` + partial -> `refund_outcome_unknown`; a definite refusal after a done leg is `refund_partial`, no answer is `refund_outcome_unknown`. A v1.6.0 record has no `legs`: `done` -> approve its ref, otherwise unknown. Amounts to SumUp are minor units since v1.11.0 (`minorToMajor` is only for the legacy call). A reversal never reads `refund_amount`. Logs: `maskRef`/`scrubRefs` only.

**Reader per call + state (ut-docs#6566, v1.8.0):** `src/readers.go` (untagged, `readers_test.go`). `chooseReader(payload reader_id, sumup_reader_id)`: payload wins, missing/blank falls back to the setting, a present id not matching `^[A-Za-z0-9_-]{1,64}$` declines `invalid_reader` (also in test mode) with no API call and NO fallback (the id goes into URL paths; strict, no trimming of a non-empty id). `authorizeMode` is unchanged and gets the effective id. A refund never reads or validates `reader_id` (also on `original_payments[]`): it goes by `transaction_ref`. Hook `payment.sumup.readers` (the manifest declaration is the capability core checks) answers `{"readers":[{reader_id,state,reason?}]}` via `readerStatus` (shared with `readerIdle`): ONLINE+IDLE ready, ONLINE other busy, OFFLINE offline, 404 offline `reader_unreachable`, else unknown; max 16 refs.

**Refund storage fails closed (v1.9.2, ut-docs#6650; since v1.14.0 the store is `src/refundstore.go`, see below, and the code is `refund_not_sent`):** saving returns the put error. The "sending" save before a refund call (`refundSale`, and each leg in `refundLegs`) must succeed or SumUp is NOT called: declines (`refund_partial` if an earlier leg of the event is already done; storage keeps the last saved leg states, so a retry continues from there). Otherwise a lost reply plus a retry would find no record and refund twice. "done"/clearing saves may ignore the error. Whole-amount mode clears the record after each definite "too large" before trying the next candidate (and again, best effort, when that candidate's "sending" save fails): a stale "sending" record on an earlier candidate would make a retry resend there, read "nothing left" as its own refund and approve with no money moved (review F1). Events with no event id keep skipping the record. Tests: `src/refund_storage_test.go`.

**Reader start refusals (v1.10.0, ut-docs#6961):** `src/readerdecline.go` (untagged, `readerdecline_test.go`). A definite 4xx on the reader checkout becomes a FIXED decline slug via `readerStartDecline(status, body)`, never SumUp text: type (nested `{errors:{type}}` or flat `{type}`; a problem+json URL type keeps its last path segment, `-` -> `_`; case-insensitive) `READER_BUSY` -> `reader_busy`; `*OFFLINE*`/`*NOT_CONNECTED*` -> `reader_offline`; `*AFFILIATE*`/`API_KEY`/`UNAUTHORIZED`/`FORBIDDEN`/exactly `MERCHANT_MISMATCH` or HTTP 401/403 -> `auth_failed`; `NOT_FOUND`/`READER_NOT_FOUND` or 404 -> `no_reader`; 409 -> `reader_busy`; else `reader_start_failed`. Known type beats status. A 404 carries no type, so a wrong merchant code also shows as `no_reader`. The till maps these codes to cashier text (no plugin locale strings); `outcome_unknown` is never used for a refusal. One log line: HTTP status + sanitised type only, never `detail`, body, key or ids.
**Only 4xx is a refusal (v1.10.1, ut-docs#6987):** any other non-2xx on the checkout start (1xx/3xx/5xx/out of range) takes the lost-reply path (terminate, lookup by foreign id, attempt kept); only 400-499 clears the attempt and uses `readerStartDecline`.

**Reconcile parsing (v1.11.0, ut-docs#6579):** `src/reconcile.go` (untagged, `reconcile_test.go`) has the pure payouts/history parsers and `buildReconcile` for ADR-0201's `payment.sumup.reconcile`; no event route, storage or HTTP yet (universal-till#6578). Decimals are parsed from text into minor units, never float64; a deduction is always negative; unmatched or inexact records go to `cannot_match`, 403 = `scope_missing`. Join: payout `transaction_code` -> history `id` (= `.authorize` ref). Fixtures are from the schema, not yet a sandbox merchant.

**Reader id hidden, not removed (v1.12.0, ut-docs#8253):** the Card reader ID field is gone from the settings screen (readers live on the till's Card readers page), but `sumup_reader_id` stays DECLARED with a `show_when` that can never be met (`currency` in `["never"]`). Do NOT delete the declaration: a till's `ReconcilePluginSettings` deletes undeclared keys on plugin upgrade, and tills do not enforce `min_pos_version` today (installer hard-codes 2.5.0), so an older till would lose its only reader. `chooseReader`'s setting fallback stays. `src/reader_setting_hidden_test.go` pins it. Removal waits for core enforcing `min_pos_version` (ut-docs#8253 follow-ups). `min_pos_version` 0.36.3 (first till with the Card readers page, #8253) is a declaration of intent, not a protection.

**v1.14.0 (epic ut-docs#8546; read `docs/code-reviews/2026-12-24-sumup-full-feature-set.md`).** LIVE for every shop: the refund store and settling rules below, `src/declinecodes.go`, and `src/refundproof.go` (retry of a refund with a lost reply: `settleRefund` reads the refund events, a resend refused for any reason but `max_refundable_amount: 0` is `refund_outcome_unknown`, never "refunded"; `sendRefund` never answers `network_error`: core unlocks the sale on every code but `refund_partial`/`refund_outcome_unknown`/`outcome_unknown`) and the hidden manual switch `sumup_refund_legacy_api`. Behind the preview flag (`caps`): `src/readerwait.go` (`budgetFor(authorize_wait_seconds)`: poll = the first 2 min, then up to wait-90 s, no call starts after wait-20 s; under 60 s the old 18/24 s plan; the cashier's Cancel is a marker key `cancel_req`, the authorize loop is the ONLY sender of terminate; a marker made before `run` starts counts, one older than 5 min does not, and it is cleared when the try ends; `checkoutEnd` = Get a Reader Checkout, believed only when `payment_status` does not contradict it, `endProof` 60 s after it was first seen (`attemptEntry.Ended`, kept across taps) and after one more transaction lookup; `settleCaps` settles with the flag on, `settleEarlier` with it off), `src/receipttext.go` (`receipt_text` from the transaction already read, no extra call, never stored), Go polling (`follow`), `src/status.go` (`payment.sumup.status`, against the PROPOSED contract text of ut-docs#6577: recheck it when that text is accepted). With the flag on, a settled earlier payment is REPORTED and only the next Pay starts another one; off keeps the v1.12.0 "settle, then start fresh". The manifest's `authorize_wait_seconds: 285` is not gated: core only widens its own deadline, and the plugin still ends at 24 s while dark. The setup card's manifest part is `setup-manifest.json` (merged only by `scripts/dev-bundle.sh`).

- `src/declinecodes.go`: codes from the till's fixed list only (`refund_denied`, `refund_not_sent`, `refund_outcome_unknown`; ut-docs PR 8775). The host has ONE code for "no connection" and "reply lost", so `sumupAnswers` does a GET before every money request: no answer = never sent (`refund_not_sent`; sale `network_error`). A start request without a reply is `outcome_unknown`, flag off too. `safeRefundCode`/`earlyCode`: a refund with a done or open part, or an open sale, never gets a refusal. A new refund code must be on core's list, else it becomes unknown.
- `src/refundstore.go`: one blob per refund `rf-<hash>` plus an index blob `ri-<payment>-<hash>`; put, read back, compare. Never one shared list again: two refunds at once lost records. The old kv list `refunds` is read only (both storage and its fallback file). States: `sending`, `done`, `found` (SumUp shows it, till never told), `taken` (only v1.14.0 wrote it: recorded under another id), `void` (never made: proven, or the manager says so).
- `src/sale.go` (v1.14.1): a try closed only by the inference "no transaction, time over, reader idle" (`settleEarlier` guessed, `goneAndIdle`, the Go resend after `settleWindow`) goes into `attemptEntry.Unproven`. While that list is not empty every answer of the id but approved is `outcome_unknown` (till v0.45.0 frees a locked sale on any other code) and none says `not_charged`. The status hook says pending. At most `maxUnproven` (3); a record that cannot be written starts nothing. A paid unproven try stops a later checkout (`stopLater`) only if that one is not over (a shared reader may serve another sale); its warning names the paid try. `putAttempt` keeps the list (nil = keep, empty = clear). Every run looks again: paid = approve that one, FAILED/CANCELLED = drop. `not_charged` only from `proven`/Go `verdict` (SumUp showed FAILED or CANCELLED).
- `src/refundsettle.go`: `settleOthers` before a new refund; an older refund is never the success of a new id (v1.14.0's `adopt` is gone): a `found` one = `refund_not_sent` for EVERY amount (v1.14.3, ut-docs#8818), until that one is settled by its own retry, by `closed_refunds`, or by `refunded_amount` covering all that SumUp shows. `refunded` = done; `not_refunded` = `void`, but only through `src/refundnotmade.go`, on every call and before anything is sent: SumUp reads clear, says the payment's `refunded_amount`, and shows no money back that neither the till's bookings nor our other records explain (`explained`), and the request is two minutes old. `sendOnce`: claim file per call (`src/refundclaim.go`: write, list, then re-read the record, then write `sending`); another live claim of the same id = nothing sent, unknown; the claim is written with `putChecked`; a claim more than `claimLease` old or ahead is dead and deleted. Never move the re-read before the claim. A refused "nothing left" approves only its own id, and only if this till has no other refund on the payment (`alone`). NEVER add a time rule or read "SumUp does not show it" / a missing or null field as "not refunded": a 24-hour rule paid 1000 for 500 in the third review. An open part ends only by proof that it was made (event or history REFUND row, `readTransaction`), or by the manager on the till. A rule "ten minutes and a clear answer" was built and taken out of v1.14.3: it may come only after step 3b of `docs/sandbox-test-plan.md` (idea in the review record). `settleSaleRefunds` (index `rs-<sale>-<hash>`) does the same for open refunds on other payments of the sale, and asks SumUp only when there is one; a record without a sale stops only its own payment. A time in the future becomes now (`onItsWay`). A blocked NEW id is `refund_not_sent` (it never left; the sale stays usable), the open refund's own id stays unknown (`safeRefundCode`). "Whole" = `txView.takes` (SumUp's own amount, the till may not know a tip) and one candidate payment only. Use `knownMinor`, not `rawMinor`, for an amount that proves something.
- Pay again with an open payment: every refusal is `outcome_unknown` until the earlier one is settled (`earlySaleCode`, also in `goCharge.run` and `demoSale`; `src/payagain_test.go`).
- Sandbox test plan (refunds and the preview, one hour): `docs/sandbox-test-plan.md`. Mutation checks: copy ALL tracked files and run the tests once unchanged first; some tests read `scripts/` and `setup-manifest.json`, and in a partial copy every mutation looks killed.
- Real refund answers (v1.14.4, sandbox 2026-12-26): `src/testdata/sumup-sandbox-2026-12-26.json`, played back by `src/sandboxanswers_test.go`. Too much = HTTP **400** `code: max_amount` + `max_refundable_amount`, not the documented 422 `amount_too_high`; `maxRefundable` (`src/refundproof.go`) takes both, only with that number. Only for "nothing left": `sumupTooLarge` stays 409/422, so a 400 never moves a refund on to another payment of the sale (the app may have given the first one back). `settleRefund`'s `byRefusal` = settled only by "nothing left": in `refundLegs` it frees no unsent leg (unknown). On a repeat (`repeated`) an unsent leg goes out only after `nothingUnknownBack` (`src/refundnotmade.go`): SumUp's total for that payment is readable, nothing pending, all of it known here (`src/refundrepeat_test.go`). Reader answers of the same day: `src/sandboxreader_test.go`; a terminate's 202 was followed by a paid transaction, and `cancelled` + `payment_status` null by PENDING. REFUND rows have a positive amount (negative on 2026-11-17): use `seenRefund`, never the sign. The refund answer's UUID `id` is not the numeric event id.
- `overflowKV` (`src/host.go`): the fallback file `kv2-<key>` is newer than storage and is read first; `kv-<key>` is what v1.13.0 left.
- `src/status.go` (v1.14.5): the outcome lookup is LIVE, not behind the preview; its `receipt_text` is. `attempt()` therefore keeps the checkout id and the reader with the preview off too; the authorize path must not use them there (`c.caps`). It never writes the attempt record (an authorize may be running): its one note is the key `status_over`. A payment starts only when its record is saved (`src/norecord_test.go`): `status.go` answers `declined` for a record without a reference. SumUp's checkout status `expired` is not an end: the sandbox paid one afterwards.
- `src/leftover.go` (v1.14.6, ut-docs#8848): the cancel hook has two ways. A payment call runs (`running` note, ends by its time too): only a mark, the call is the one sender (preview on; off = refused, as before). No call runs (New sale, Pay again after a lost Cancel): the hook stops the reader itself, preview on or off, but only while the payment's OWN checkout says `pending`. Never stop on the reader's state, on `expired` or without a checkout id: terminate names no payment and another till's sale may be on that reader. Since v1.14.9 (ut-docs#8948) the hook also writes `stop_asked` ("id@sent", BEFORE its look at `running`), and `try()` reads it after settling, before a new checkout: a Cancel sent in the same second as this Pay or later = `cancelled`, an earlier one is ignored, because tills v0.44.0 to v0.46.1 send the same id again for a wanted Pay. Compare the events' own `timestamp` (`Sent`, whole seconds), never the plugin's start: a queued Pay starts after the Cancel. Keep the order of write and look.
- `src/attempts.go` (v1.14.7, ut-docs#8857): an unclear payment outlives later clear ones. A full list drops the oldest payment whose end is known (closed or paid), then the oldest unclear one, never the one being written. Paid marks have their own key `paid`: never rewrite `attempts` at the moment of approval, another payment may be writing it. The mark decides nothing else: the status hook still asks SumUp. Ask the provider never writes the list, so a payment it settled still counts as unclear. `searchGo` (`src/status.go`): without a record, and only with the preview on, a PAID Go payment is found by our own reference.
- `checkoutStatus`: an end needs `payment_status` failed/cancelled too; null is not known.

**Capabilities, shipped DARK (v1.13.0, epic ut-docs#8546: ut-docs#8553 receipts, #8555 reader pairing, #8556 reader settings/tips, #8557 SumUp Go).** All UNVERIFIED against real SumUp: proven only against `src/sumupfake_test.go`, a loopback SumUp built from the published API docs (fetched 2026-12-17), not a recording. Dark gate: `src/darkgate.go`, setting `sumup_capabilities_preview` (UNTYPED, default `"false"`, on = `"true"`: a `"type": "bool"` is refused by tills before v0.35.0, where v1.12.0 still installs; `src/manifest_hooks_test.go` pins that every setting type is `""`/`choice`/`secret`; hidden by `show_when` on the plain-text `sumup_app_id` in `["never"]`; never a choice controller, since core shows a field whose choice controller holds a value outside its options; `src/darkgate_test.go`; typing exactly `never` as the app id would reveal the flag field, a known, harmless edge). Routing decisions live untagged in `src/wiring.go` (`planCharge`, `readersHookAnswer`, `receiptHookFromSettings`, `setupFromSettings`; `main.go` only calls them), tested flag-off there, including a byte-for-byte v1.12.0 checkout body. Off = exactly v1.12.0: authorize ignores `sumup_tip_percents`/`sumup_tip_timeout`/`sumup_reader_kind` and the payload `reader_kind` (Solo checkout, no `tip_rates`); `payment.sumup.receipt` answers `{"ok":false,"error":"not_enabled"}` with no SumUp call (when on, the same `{"ok":false,"error"}` shape, `{"ok":true,"card"}` on success); the setup card answers an empty document with no call and no storage write. The three new settings show only when the flag is `true`. Turning it on is a setting write, no release.
- `src/receipt.go` (hook `payment.sumup.receipt`, `GET /v1.1/receipts/{id}?mid=`): whitelisted, cleaned card fields; no AID (`emv_data` has no documented fields).
- `src/tips.go`: `sumup_tip_percents` (three distinct whole percents) -> checkout `tip_rates` + `tip_timeout` 30..120; invalid = tip screen off with a log line, never blocks a sale. Unverified: older Solo firmware, `tip_amount` shape on the transaction. The tip screen is asked only when the till waits long enough (`tipFits`, v1.14.0).
- `src/gocheckout.go` (`POST /v0/merchants/{m}/readers/{id}/go-checkout`, chosen by payload `reader_kind` or `sumup_reader_kind`): a 200 is never an approval alone, the transaction is read back; idempotent `utgo-<request id>[-N]` client id; a 4xx is a refusal with main's `readerStartDecline` slugs, any other non-2xx is read back like a lost reply; no call starts at or after the plan's hard end (24 s, or wait-20 s; spent = `outcome_unknown`, attempt kept); a Solo attempt on record for the same request id is never overwritten (declines `outcome_unknown`, the Solo flow settles it on a re-tap with Solo). The 200 means accepted; the Go guide (read 2026-12-24) confirms minor units and polling every ~2 s. UNVERIFIED: Go pairing.
- `src/readeradmin.go` + `src/setupview.go`: list/pair/rename/unpair/menu lock (manager PIN via `approve:"manager"`). Readers op `list` is LIVE since v1.14.8 (ut-docs#8943, `src/readerlist_test.go`; proven in the sandbox): it sends `status` online/offline for the till's Find readers, a 17th row so the till knows the list is cut, `state` unknown for ALL rows when one is not known (a test shop's till adds the only ready reader by itself), and `error` in the TILL's codes (`listError`; core `internal/cardreaders/listinfo.go`). An answer without `error` makes the till say "No readers found", so never leave it out on a failure (1 list + up to 16 sequential status calls; none starts after `listBudget` 1.5 s, the rest answer `unknown`). Reader states on the card are locale keys `payment_sumup.setup.state.*` (a table cell is plain text, so each state is a caption above its own table). Direct custody (the shop's API key on the till); relay custody needs a SumUp engine in ut-cloud. The page entry (slot `payments.providers`) and the `ui:page`/`ui:slot:payments.providers` permissions are deliberately NOT declared in 1.13.0: tills older than 0.43.0 refuse a manifest with that slot, and `min_pos_version` is not enforced, so declaring them would break the update on those tills (`src/manifest_hooks_test.go`). Declare them (with `ui.view.ask`/`ui.action.ask` hooks) once the preview is proven; the code is wired in `main.go` already.
- `src/merchant.go`: `merchantOf`/`validMerchantCode` for these calls; refund and reader flows still take the merchant code as a parameter (unchanged).
- Refund (#8554) was NOT ported: main's v1.11.0 v1.0-endpoint refund already covers it. Not taken: fixed per-status refund decline codes (would change v1.12.0 refund declines) and the old `checkoutRefusal` (main has `readerStartDecline`).
