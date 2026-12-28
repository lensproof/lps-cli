# AGENTS.md

Guidance for agents and contributors working in lps-cli, the `lps` command for the
Lens Proof Sign API. `CLAUDE.md` imports this file.

## The contract comes from elsewhere

- The API contract is https://sign.lensproof.app/openapi.yaml. The rules for callers are
  https://sign.lensproof.app/docs/agents and https://sign.lensproof.app/docs/errors. When the
  CLI and those documents disagree, the documents win, and the CLI changes with a test.
- The format table and type sniffing mirror https://sign.lensproof.app/docs/media-types.
  `TestRegistryAndSnifferMatchBackend` runs the server's own registry on the same vectors
  when `LPS_BACKEND_FORMATS` points at it.
- The records key file and the sealed record mirror `sealed-records.mjs` and the server's
  `seal.mjs`. `internal/records/interop_test.go` runs both ways against them when
  `LPS_BACKEND_SEALING` is a folder holding the two files. `testdata/sealed-by-backend.json`
  holds ciphertext from `seal.mjs` to a test key derived at run time. Never commit a private key.
- Text about validation results names the validator, lists the codes, and never writes
  "verified", "authentic", or a trust claim.

## Rules that protect money and keys

- Never add a flag or argument that takes the API key. It comes from
  `LENS_PROOF_SIGN_API_KEY`, then the OS keychain (`internal/keyring`), which gets it on stdin.
- Keep `TROUBLESHOOTING.md` and the skill's "When something fails" section in step with the
  error codes; `internal/cli/skill_test.go` fails on a code or command that does not exist.
- Never send a request before every local check has passed: type, size, flags, and output
  writability.
- Never mint a new `Idempotency-Key` for a file whose journal entry exists, unless the caller
  passed `--new-key` or `--idempotency-key`. The journal follows the API's published key
  rules (https://sign.lensproof.app/docs/limits); its transition table is `TestTransitions`.
  Change the table first.
- Treat a send as possibly billed unless one of these is sure. It never left the computer
  (`api.Error.NotSent`: no proxy, and no connection was ever handed to the request). Or the API
  refused it before admission (https://sign.lensproof.app/docs/limits): 401, 402, 403, 404,
  405, 429, 503 `server_busy`, 415 `unsupported_media_type`, a 400 for a query string, an extra
  header, a photo key or an AI disclosure, and on `/v1/sign` only, 503 `service_unavailable`.
  A 409 counts only when it says that the API already holds the key (`idempotency_key_in_use`,
  `idempotency_key_used`, `idempotency_replay_limit`). When unsure, say billed: it only shortens
  the window.
- Keep `skills/lps/SKILL.md` to commands and flags the binary has. `skill_test.go` enforces it.
- Never add retries outside the published table.
- No third-party Go modules. The standard library covers HTTP, flags, JSON, and tests.

## Testing

- Write the test first and show it failing. Every test file starts with the ways the code
  under test can fail a user, and keeps only assertions that catch those.
- For billing paths, run a mutant: break the line, confirm a test fails, restore it.
- `cmd/lps/e2e_test.go` builds the real binary and kills it mid-request. Keep it.
- `scripts/check.sh` is the one gate. Report its pass and skip counts. `ok` with zero tests
  is not proof.
- A live check needs a real key and the starter workspace's signatures. Never pin live
  output, only its shape. A fake well-formed key against the live API returns `401` after
  the header checks, which proves the request shape at no cost.

## File naming

Docs use `YYYY-MM-DD_<name>.md`. The default signed output name is
`YYYY-MM-DD_<name>-signed.<ext>`, to match the web app's downloads.
