# Review record: SumUp v1.14.2, the reviewer's second look at PR 36

Epic ut-docs#8546. Follows `2026-12-24-sumup-test-gaps-and-sandbox-plan.md` (v1.14.1, PR 36 at b52485c).
Independent review: pending.

| Finding | Fix | Test (red first) |
|---|---|---|
| `stopLater` sent terminate without the "already over" check that `settleCaps` has: on a reader shared by two tills it could stop another sale's checkout | No terminate when the later try shows a final status, was seen over (`Ended`), or its checkout says FAILED, CANCELLED or gone | `TestStopLaterLeavesAnotherSaleAlone`: `terminates 2 -> 3, other sale waiting=false` |
| Its warning named the first unproven try, not the paid one | Names the paid try and the later one | `TestTwoPaymentsWarningNamesThePaidTry` |
| The same refund id run twice at once still had a window between the re-read and the write | One claim file per call (`src/refundclaim.go`): write, list the claims of the id, then read the record again, then write "sending". Another live claim: nothing sent, unknown. A claim that cannot be written: `refund_not_sent`. A claim older than 2 minutes is of a call that died, which sent nothing after it unless its record says "sending" | `TestRev2_SameIDWindowAfterTheReRead` (back=1000), `TestRefundClaims`, `TestSameIDEndedJustBeforeTheClaim` |
| No test that a `void` refund is not counted as made in `unbooked` | Test only; the code already did not count it | `TestVoidIsNotBooked` |
| Go sends the same id again, so the unproven list held it three times | Each reference once | `TestUnprovenListHasNoDoubles` |

The reviewer's second-look tests are in `src/review36b_test.go`. The cap, two-tills and manager-booked cases passed already.

**Risk to check:** the lease is a time rule, but it only says whether another call still runs. It never decides whether money
moved: that is the record's job, and a call writes "sending" before its request.

Mutations checked one at a time: re-read after the claim, the claim itself, the lease, the shared-reader check and the warning
were each removed or changed. Every change failed a test.

## Third look (at 1801fca)

| Finding | Fix | Test |
|---|---|---|
| A claim the store takes but does not keep reopened the window (back=1000) | The claim is written with `putChecked` (read back). With a store that keeps no claim nothing is sent at all (`refund_not_sent`), as for a record that does not read back; the test's "exactly 500" became "never more than 500, refund_not_sent" | `TestRev3_ClaimThatDoesNotReadBack` (red: back=1000) |
| A claim dated in the future held a repeat for as long as the clock was wrong | More than 2 minutes ahead counts as dead (the coordinator's rule; the reviewer's test expected an hour-ahead claim to hold, changed in `src/review37_test.go`) | `TestRev3_DeadClaimAndClock` (red: -3600 and -121 held) |
| A claim that cannot be written: the mutant survived | Test only | `TestClaimNotWrittenIsNotSent` |
| Expired claims stayed | Dead claims of the same id are deleted when seen; other ids' stay | `TestExpiredClaimsAreDeleted` (red) |
| README | "After outcome unknown, repeating the same refund works after two minutes" | - |

