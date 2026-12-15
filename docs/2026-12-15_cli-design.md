# lps CLI: design and decision trail

Date: 2026-12-15

## Goal

Let people and AI agents drive Lens Proof Sign from a shell, safely, on an endpoint where
every signature is billed.

The smallest change that meets it: one Go binary that wraps the three API-key endpoints,
`POST /v1/sign`, `POST /v1/validate`, and `GET /v1/usage`, and turns the published caller
rules into behavior.

## Definition of done

Each item is a test in `scripts/check.sh` unless marked otherwise.

| Predicate | Proof |
| --- | --- |
| A rerun after a lost answer, a SIGKILL, or a SIGINT sends the same Idempotency-Key | `TestRerunAfterLostAnswerReusesKey`, `TestKilledRunThenRerunSendsSameKey` (built binary), `TestInterruptKeepsKeyAndExitsTryLater` |
| A spent key is never replaced without `--new-key` | `TestUsedKeyNeedsExplicitNewKey` |
| The journal follows the API's key rules: kept after delivery, 23-hour window from the first possibly admitted send, untouched by refusals before admission, shared by concurrent runs | `TestTransitions`, `TestConcurrentAcquireSharesOneKey`, `TestRefusalBeforeAdmissionKeepsKey` |
| A starter workspace is never retried or re-signed without `--new-key`; when the usage check fails too, nothing is retried or resent | `TestStarterStopsRetryingAfterALostAnswer`, `TestUsageFailingTooStopsAndTheRerunReplays`, `TestRerunAfterAnUnknownWorkspaceAsksBeforeSending` |
| A caller's `--idempotency-key` asks usage before every send and is refused for a starter workspace; "approved" is remembered 24h per origin and key ID, "trial" never | `TestCallerKeyIsCheckedBeforeSendingToo`, `TestApprovedAnswerIsRememberedButTrialIsNot` |
| `--json` writes one object to stdout and nothing to stderr | `TestJSONModeWritesNothingToStderr`, `TestUnknownCommandAnswersInJSON` |
| The agent guide names only real commands and flags, and its exit table matches the code | `skill_test.go` |
| Wrong type, oversize, bad flags, and unwritable or existing output send no request | `TestPreflightRefusalsSendNothing` |
| Type sniffing and caps match the API | `TestRegistryAndSnifferMatchBackend` runs the server's own format registry when `LPS_BACKEND_FORMATS` points at it |
| Retries match the published table and never sleep past the budget | `internal/api` tests |
| The key never reaches stdout or stderr, and is never sent over plain HTTP or a redirect | `noKeyLeak` checks, `TestKeyAndOriginChecks`, `TestRefusesRedirects` |
| The CLI's request shape passes the live API's header allowlist | Manual: a fake well-formed key on all three endpoints got `401 unauthorized` with a request id. The API checks headers before the key, so a `400` would have shown a bad header. No signature was spent. |
| A real signature is written and validates | Manual, 2026-12-15, one billed signature: sign (billed), rerun (free replay), third run exit 7; the file validates. |

Mutants run on the billing paths, each killed by a test. Journal: the latest send starts the
window, a mint that clobbers, a refusal counted as exposure, no starter check, no window, a
corrupt entry that mints, a crash not counted. Client: a hidden net/http resend, no
Retry-After cap, `MayRetry` ignored, a fixed attempt cap. CLI: log not redacted, help then
`{"ok":true}`, zero timeout, loose key check, redirect as try-later, starter never detected, a
failing usage check taken as starter, starter not recorded, no stateless hint, a fixed 0644
output mode. Earlier: a fresh key every run, skipping the output type check, an unlimited
504 retry, and following redirects.

The first version forgot the entry after success and after most 4xx answers. An adversarial
review showed both lost keys that still held a paid replay; decisions 5 and 6 describe the fix.

## Decisions

1. **Go.** A static binary runs without Node or Python, which suits agents in any stack.
2. **Standard library only.** A tool that holds an API key earns zero third-party code, and
   `flag` plus a ten-line loop handles flags after positionals.
3. **API-key endpoints only.** Creating a key from the CLI would print a show-once secret into
   an agent's transcript, so keys are made in the developer console and handed to
   `lps login`.
4. **The bytes decide the type.** This mirrors the API. A `415 type_mismatch`, a `413`, and a
   `400 unrecognized_file` are all counted after admission, so a guess from the file name
   costs money.
5. **The Idempotency-Key journal.** The published samples keep the key in memory. An agent
   harness that kills the CLI at its tool timeout and reruns it would then pay twice. The CLI
   writes the key to disk before sending, keyed by the SHA-256 of the API origin and the
   input, and keeps it after delivery. It follows the API's published key rules: the
   24 hours count from the first send that may have been admitted, less an hour for clock
   skew and upload time; a refusal before admission changes nothing; a starter answer is
   recorded. The CLI cannot see when the API admitted a request, so it takes the earliest
   possible time. That can make a person choose `--new-key` where a replay was still free,
   but it never sends a key the API would treat as new. Entries go after 30 days unused. A
   local digest of the user's own file is the price, and it never leaves the machine.
6. **Never mint a key on our own when signing again could be billed.** A delivered file past
   its window, a starter file, a corrupt entry, `idempotency_key_used`, and
   `idempotency_replay_limit` all exit 7 and send nothing. Only `--new-key` signs again. The
   error names the previous key so `--idempotency-key` stays possible.
7. **Writability is checked before sending.** The temp file is created in the output folder
   before the request, so a missing folder costs nothing. The final move uses a hard link
   when the output must not be replaced, so a file that appears mid-request is never
   clobbered.
8. **The output must be the signed type.** A `200` whose body is not the input's type is not
   written, and the key is kept, so the rerun replays.
9. **Exit codes by outcome, not by status.** Agents need to know who acts next: the CLI user
   (2, 5), the key holder (3), an organization admin (4), nobody yet (6), or the person
   deciding to pay again (7). `validate` exits 0 for any report, because a report with
   failure codes is still an answer. `--fail-on-failure` opts into exit 10.
10. **The validate summary lists codes and names the validator.** It makes no trust claim.
11. **The key never touches argv or a plain file.** It comes from `LENS_PROOF_SIGN_API_KEY` or
    the OS keychain. `lps login` reads it from a hidden prompt or stdin, checks it with a free
    `GET /v1/usage`, and stores it per API origin. With no keychain, it refuses rather than
    write a file. Output passes a redactor that removes the key and anything key-shaped.

## Open

- The journal is keyed by origin, not organization. Switching to a key in another
  organization on the same origin reuses the entry; keying by API key id would instead lose
  the free replay when a key is rotated within one organization.
- Exit 1 covers both "signed but not written" and "nothing sent" (`journal_error`).
- A browser sign-in for `lps login`, so a key never has to be copied by hand.
- Batch signing, a `--verify` flag that validates the output, and an MCP server mode. Each
  waits for a real request.
- A SIGKILL leaves one hidden `.lps-*.tmp` file in the output folder. The next run does not
  clean it up.
