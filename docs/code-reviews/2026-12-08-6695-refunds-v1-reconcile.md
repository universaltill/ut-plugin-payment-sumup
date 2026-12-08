# Review — SumUp 1.11.0: refunds v1.0 minor units + reconcile parsers (ut-docs#6695, #6579)

Date: 2026-12-08 · Lane: `lane:local` (orchestrator, local gate) · Branch: `feat/6695-refunds-v1` · Version 1.11.0

Pre-flight: gofmt, go vet (host + wasip1), go test, scripts/build.sh, validate.sh, guard-plugin-i18n.sh, package.sh, check-version-bump.sh all pass locally.

## Findings

- Refund: moved to `POST /v1.0/merchants/{code}/payments/{txn}/refunds` with the amount as integer minor units (no `minorToMajor`, no float). The merchant code is path-escaped; a missing `sumup_merchant_code` declines (`no_merchant_code`) before any request or "sending" record and never falls back to the retired legacy path. The double-refund guard (record before send, #6650) is unchanged.
- Reconcile parsers: `decimalToMinor`/`rawMinor` read the decimal text exactly (no float; more than two significant decimals, exponents, overflow = error). Pure functions, no key, no HTTP.
- Unwired: no function in `reconcile.go` is referenced outside it and its tests.
- Manifest: only the version changes; permissions, settings and the network allow-list are untouched (api.sumup.com only). No secrets in code.
- No commission or fee is added (SumUp is affiliate-only).
