# Review record: SumUp capabilities, shipped dark (v1.13.0)

Cards: epic ut-docs#8546 (ut-docs#8553 receipts, #8555 reader pairing, #8556 reader settings/tips, #8557 SumUp Go).
Reviewer: independent subagent (Fable), read-only, over `git diff origin/main...HEAD`.
Everything here is proven against `src/sumupfake_test.go` only, not real SumUp.

## Findings and fixes

| # | Severity | Finding | Fix | Test (red -> green) |
|---|----------|---------|-----|---------------------|
| 0 | SHOULD-FIX | Flag hidden by a `currency` choice controller: a stored currency outside the options shows it. | Keyed on the plain-text `sumup_app_id` in `["never"]` (reviewer's commit). | `TestManifestDeclaresTheDarkFlagOffAndHidden`, `TestDarkFlagControllerIsPlainText` |
| 1 | BLOCKING | `"type": "bool"` is refused by tills before v0.35.0 (`isValidSettingType`), where v1.12.0 installs; the update would fail there. | Flag untyped, `default_value` `"false"`; the three `Default any` test edits reverted. | `TestManifestDeclaresTheDarkFlagOffAndHidden` |
| 2 | SHOULD-FIX | Nothing pins older-till installability of setting types. | Assertion: every type is `""`, `choice` or `secret`. | `TestEverySettingTypeInstallsOnOlderTills` |
| 3 | SHOULD-FIX | Dark routing lived only in wasip1 `main.go`, untested. | Untagged `src/wiring.go`: `planCharge`, `readersHookAnswer`, `receiptHookFromSettings`, `setupFromSettings`; `main.go` only calls them. | `TestDarkAuthorizeSendsTheV112CheckoutBody` (byte-for-byte v1.12.0 body with tip/kind settings set), `TestReadersHookDarkListIsV112`, `TestReceiptHookFromSettingsDarkBuildsNoAPI`, `TestSetupFromSettingsDarkBuildsNoAPI` |
| 4 | SHOULD-FIX | Go checkout: `start` never read; up to two lookups after the blocking POST with no deadline. | No call starts at or after `hardDeadline` (24 s); spent = `outcome_unknown`, attempt kept. | `TestGoCheckoutStartsNoCallAfterTheHardDeadline` |
| 5 | SHOULD-FIX | A Solo attempt for the same request id was overwritten by a Go charge (double charge if the kind changes mid-retry). | Non-`utgo-` attempt on record: decline `outcome_unknown`, no call, attempt untouched. | `TestGoCheckoutNeverOverwritesASoloAttempt` |
| 6 | BLOCKER (enabling) | `tip_timeout` >= 30 s but the Solo flow terminates the reader at 18 s. | Not fixable in the plugin; documented in CLAUDE.md, README and the `tip_timeout` help text (needs core: longer gate or async). | - (docs) |
| 7 | SHOULD-FIX | Go amount units (`total_amount` without `minor_unit`) unconfirmed. | Listed as UNVERIFIED in CLAUDE.md. | - (docs) |
| 8 | SHOULD-FIX | Hard-coded English reader states in the setup card. | `payment_sumup.setup.state.*` keys; a cell is plain text, so each state is a caption above its own table. | `TestSetupViewStatesAreLocaleKeys` |
| N1 | NIT | Receipt failure shape `{"error"}` differed from the dark answer. | `{"ok":false,"error"}` / `{"ok":true,"card"}`. | `TestReceiptAnswerUsesTheSameShapeAsTheDarkAnswer` |
| N2 | NIT | Go checkout invented decline codes; a 3xx was a refusal. | Main's `readerStartDecline` slugs for every 4xx; any other non-2xx is read back like a lost reply (ut-docs#6987). | `TestGoCheckoutDefiniteRefusalsAndUnknowns`, `TestGoCheckoutNon4xxIsNotARefusal` |
| N3 | NIT | Readers op `list`: 1 + 16 sequential calls, unbounded. | `listBudget` 8 s; later readers answer `unknown` with no call. | `TestReadersListStopsStatusCallsAtTheBudget` |
| N4 | NIT | Stale darkgate comment; setupview header cited a non-existent rule/list. | Reworded; CLAUDE.md notes that typing exactly `never` as app id reveals the flag. | - |

Red: with ungated stubs for the wiring functions and the old manifest, 16 tests failed (the tests above plus
`TestManifestHasNoAffiliateKeySetting`, `TestPickerMatchesManifestAndLocales`,
`TestManifestHasExplicitTestModeSettingDefaultOff` from the reverted `Default any` edits).
Green: `go test ./...` 192 passed, 0 failed.
