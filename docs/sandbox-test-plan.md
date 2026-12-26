# SumUp sandbox test plan (one hour)

For whoever holds the sandbox account. It tests what so far only ran against our own fake: refunds (**live in every
shop**) and the features behind `sumup_capabilities_preview` (**off**). Sources: SumUp's API reference, read 2026-12-24;
sandbox notes of 2026-11-17 (ut-docs#6561).

**Run so far, 2026-12-26:** steps 1, 3, 4, 5 and 6 and the start of 3b, with a script that calls SumUp's API directly
(one payment of 10.00, Virtual Solo). Later that day by hand, also API only: steps 9, 10, 11 and 12, with a full refund of 12. Their answers are in the tables as **[seen 12-26]** and in
`src/testdata/sumup-sandbox-2026-12-26.json`. `src/sandboxreader_test.go`. **Still open:** the timing of a paid card (step 2), the later readings of 3b, step 7, the
receipt (8) and all of part 2 (the plugin on a till).

"Expected" says where it comes from: **[doc]** SumUp's reference, **[seen]** sandbox 2026-11-17, **[open]** nobody knows:
write down what you see, there is no wrong answer.

**Rules.** Sandbox merchant only: stop if `GET /readers` shows a reader you do not know. Never paste a key into a file, a
chat or a card. Results go to ut-docs#8546 as text; leave out the `user` field (an email address).

## 0. Prepare (10 min)

You need: the sandbox secret key, merchant code, sandbox affiliate key and app id; `jq`; a clean browser window (a
normal one got a 403 [seen]) with https://virtual-solo.sumup.com. The virtual reader stays online only for a short time:
have everything else ready first, and pair again if a start answers `READER_OFFLINE`.

Paste this into `bash` (not zsh). Keys are typed without echo and are never on a command line.

```bash
umask 077; H=$(mktemp); trap 'rm -f "$H"' EXIT
B=${B:-https://api.sumup.com}; read -rp 'merchant code: ' M; read -rp 'app id: ' APP
read -rsp 'secret key: ' K; echo; printf 'Authorization: Bearer %s\n' "$K" > "$H"; unset K
read -rsp 'affiliate key: ' AFF; echo
call() { curl -sS -m 20 -H @"$H" -H 'Content-Type: application/json' -X "$1" "$B$2" -w '\n%{http_code}\n' "${@:3}"; }
T="/v2.1/merchants/$M/transactions"; R="/v0.1/merchants/$M/readers"
pair() { call POST "$R" --data "{\"pairing_code\":\"$1\",\"name\":\"plan\"}"; }        # pair CODE, then RD=rdr_...
# pay MINOR [extra json], for example: pay 800 ',"tip_rates":[0.1,0.15,0.2],"tip_timeout":30'
pay() {
  F="plan-$(date +%s)"; START=$(date +%s)
  A=$(printf '{"total_amount":{"currency":"GBP","minor_unit":2,"value":%s},"affiliate":{"app_id":"%s","key":"%s","foreign_transaction_id":"%s"}%s}' \
    "$1" "$APP" "$AFF" "$F" "$2" | call POST "$R/$RD/checkout" --data @-)
  echo "$A"; CO=$(echo "$A" | head -1 | jq -r '.data.checkout_id // .checkout_id'); CL=$(echo "$A" | head -1 | jq -r '.data.client_transaction_id // .client_transaction_id')
}
# watch SECONDS: one line every 2 s. Press Enter at the moment you press Pay on the reader. Ctrl-C ends it.
watch() {
  local end=$(( $(date +%s) + $1 )) f c g
  while [ "$(date +%s)" -lt "$end" ]; do
    f=$(call GET "$T?foreign_transaction_id=$F"); c=$(call GET "$T?client_transaction_id=$CL"); g=$(call GET "$R/$RD/checkout/$CO")
    printf '%4ss  foreign %s %s | client %s %s | checkout %s\n' $(( $(date +%s) - START )) \
      "$(echo "$f" | tail -1)" "$(echo "$f" | head -1 | jq -rc '.status // .items[0].status // "-"' 2>/dev/null)" \
      "$(echo "$c" | tail -1)" "$(echo "$c" | head -1 | jq -rc '.status // .items[0].status // "-"' 2>/dev/null)" \
      "$(echo "$g" | head -1 | jq -c '.data | [.status, .payment_status, .payment_failure_reason]' 2>/dev/null)"
    read -rt 2 && echo "      >>> MARK at $(( $(date +%s) - START ))s"
  done
}
stop() { call POST "$R/$RD/terminate"; }
txn() { call GET "$T?foreign_transaction_id=$F" | tee /dev/stderr | head -1 | jq -r '.id // .items[0].id'; }   # ID=$(txn)
show() { call GET "$T?id=$ID" | head -1 | jq '{id,transaction_code,status,amount,tip_amount,events,transaction_events}'
  CODE=$(call GET "$T?id=$ID" | head -1 | jq -r .transaction_code)
  call GET "$T/history?limit=100&transaction_code=$CODE" | head -1 | jq '[.items[]? | del(.user)]'; }
refund() { call POST "/v1.0/merchants/$M/payments/${2:-$ID}/refunds" --data "{\"amount\":$1}"; }                # refund MINOR [id]
```

## 1. Calls to SumUp (35 min)

| # | Do | Expected | Proves |
|---|---|---|---|
| 1 | `pair CODE`, set `RD=`, then `call GET "$R/$RD/status"` | 201 [seen]; `ONLINE` [seen 12-26] and `IDLE` [doc] | The till's reader state |
| 2 | `pay 1000`, `watch 90`; after 20 s press Pay and Enter | 201. Before Pay: both lookups 404 [seen for foreign], checkout `pending` [doc]. After Pay: 200 `SUCCESSFUL`, `payment_status` [open] | **How late a payment shows** (lines after MARK). Whether the `client` lookup answers one object or `items` |
| 3 | `ID=$(txn)`; `refund 300`; `show` | [seen 12-26]: 201. Transaction stays `SUCCESSFUL`, its own `refunded_amount` is null. A `REFUND` event of 3.0, status `REFUNDED`, in `events` and `transaction_events`; a `PAYOUT` event beside it. History: PAYMENT row with `refunded_amount` 3.0, REFUND row of **+3.0** (a full refund showed a negative row on 2026-11-17). The answer's own `id` is a UUID, not the event id | The v1.0 refund and its unit: **3.00, not 300.00 or 0.03**. Which of the three places shows it, its status, sign, time and `transaction_code` |
| 3b | Only read: `show` at once, after 2 min, after 10 min and the next day; write down `refunded_amount` and the REFUND rows each time | 3 every time: right five seconds after each refund [seen 12-26]; after 2 and 10 minutes and the next day [open] | Whether SumUp's total can be trusted after a refund, and how soon |
| 4 | `refund 300` again; `show`, and once more after 5 min | 201; two refunds of 3.0 with different event ids [seen 12-26] | The plugin can tell two equal refunds apart |
| 5 | `refund 500` (4.00 is left) | **400**, `code` `max_amount`, `max_refundable_amount` 400 [seen 12-26]. SumUp's page says 422, `amount_too_high` [doc] | **SumUp never gives back more than is left.** The rule "a full refund may be sent again" rests on it |
| 6 | `refund 400`; then `refund 100`; `show` | 201; then the same 400 with `max_refundable_amount` 0 [seen 12-26] | How "nothing left" looks. The plugin accepts the 400 and the documented 422, only with 0 (v1.14.4) |
| 7 | `refund 100 "$CODE"` (nothing is left, so no money moves) | 404 [open] | The path wants the transaction `id`, not its code |
| 8 | `call GET "/v1.1/receipts/$ID?mid=$M"` | 200 with card data [doc] | Card lines on the receipt |
| 9 | `pay 1100`, `watch 100`; after 10 s press Pay and Enter | Declined on the reader; 404 and checkout `pending`, `payment_status` null; about 3 s after the start `FAILED`, checkout `failed`, `payment_status` `failed`, reason "Authorization declined" [seen 12-26] | How late a **refused** card shows; whether the checkout says it earlier |
| 10 | `pay 500`; do not touch the reader; `stop`; `watch 90` | 202; at once `FAILED`, checkout `cancelled`, `payment_status` `failed` [seen 12-26] | Whether Cancel on the till can be confirmed, and how fast |
| 11 | `pay 700`; press Pay and run `stop` at the same moment; `watch 100` | [seen 12-26], two runs. 1: about a second `PENDING` with checkout `cancelled`, `payment_status` null; then `FAILED` and `failed`. 2: 202, **but paid**: `SUCCESSFUL`, checkout `successful`, `payment_status` `successful` | **Whether a checkout can say `cancelled` while the payment went through**, and how late that payment shows |
| 12 | `pay 800 ',"tip_rates":[0.1,0.15,0.2],"tip_timeout":30'`; choose 10 %; `ID=$(txn)`; `show` | 201; `amount` 8.8 with `tip_amount` 0.8; a refund of 880 gives all of it back, its row has the payment's `transaction_code` [seen 12-26] | `amount` includes the tip, and the format of `tip_amount` |

## 2. The plugin on a debug till (15 min)

Build it with the **sandbox** affiliate key in `src/affiliate.go` (never commit it), then `scripts/dev-bundle.sh`. Import it into a
devplugins till of v0.45.1 or later. Open the virtual reader on
**another device** (steps 17 and 18 cut the till's network, not the reader's) and pair it there. Enter the sandbox secret key and merchant code; the preview is on in this bundle.

| # | Do | Expected | Proves |
|---|---|---|---|
| 13 | Pair on the setup card, sell 10.00, press Pay on the reader after 40 s | Paid; card lines on the receipt | The longer wait and the receipt |
| 14 | Sell 5.00, press Cancel on the till | "Cancelled" within about 70 s; the basket is open | Cancel, end to end |
| 15 | Sell 11.00 | A failed payment, basket open, never "paid"; in the till log the decline has `"not_charged":true` | A refused card, end to end, and when `not_charged` is sent |
| 16 | Refund 3.00 of sale 13 by card, then 3.00 again | Two refunds at SumUp | Two real refunds of the same amount are both sent |
| 17 | Network off; refund 2.00 of sale 13; network on; same refund again | First: refused, nothing at SumUp. Then: refunded once | `refund_not_sent` is true |
| 18 | Sell 4.00; network off while the reader waits; press Pay on the reader; network on; Pay again on the till | First "may have been charged", basket locked. Then paid, **one** payment at SumUp | An unknown payment is settled, never charged twice |
| 19 | Last, in the shell of part 1: `pay 600`; leave the reader alone; `watch 420` | Checkout `cancelled` after its `valid_until` [doc]; lookup 404 or `FAILED` [open] | What an unattended payment looks like |

## 3. What the answers decide

| Seen | Then |
|---|---|
| 3: the amount is wrong by 100 | **Stop: refunds are live in every shop.** Tell the lead at once |
| 3: 404 or another 4xx for a correct refund | Set `sumup_refund_legacy_api` = `true` for shops that refund, and fix the call |
| 3b: `refunded_amount` was right in every reading from two minutes after the refund on, and a REFUND row or event was there | Condition for a later version: a refund that SumUp clearly does not show may then stop blocking after ten minutes (idea in `docs/code-reviews/2026-12-25-closed-refunds.md`) |
| 3b: `refunded_amount` was still 0, null or missing in any reading from two minutes on | **Stop.** Never build that rule. "Not refunded" rests on the same field with a two-minute wait: tell the lead |
| 3: neither an event nor a REFUND row for this code | A lost part refund can never be settled by the plugin; look for another place |
| 4: the same id twice, or one row for both | Change how `src/refundproof.go` tells refunds apart |
| 5: 201 | **Stop.** Remove every second sending of a full refund |
| 6: another answer for "nothing left" | Add it to `maxRefundable` (`src/refundproof.go`), if it differs from other refusals. Done for the 400 of 2026-12-26 |
| 2, 9, 11: anything shows more than 60 s after its MARK or `stop` | Raise `endProof` (`src/readerwait.go`) above it before the preview goes on |
| 9, 10: `payment_status` is always null | Cancel and timeouts stay "unknown" with today's rule; the preview is of little use until that is solved |
| 11: `cancelled` together with `payment_status` cancelled, and the payment went through | Do not switch the preview on |
| 2 to 6 and 9 to 19 as expected | The preview may go on for one pilot shop with a real Solo |

## Also look at

- **`minor_unit`** in the checkout body (step 2, `src/reader.go`) is not in SumUp's create-checkout schema. The sandbox took
  it on 2026-11-17. Check that the amount is still right without it and with it; if SumUp starts to refuse unknown fields,
  remove it.
- **The history's `next` link** (step 3, `show`): note its exact form. The plugin reads a full URL, a path, a path relative
  to the merchant (`transactions/history?...`) or only a query (`refundRows`, `nextPage` in `src/refundproof.go`).

## Not provable in this sandbox

A real card and PIN, the Solo's own tip screen and software version, the menu lock (`PATCH .../settings`), printing, SumUp Go (only
Australia, Canada and Mexico; also that the same `client_transaction_id` never charges twice), and the live affiliate key.
