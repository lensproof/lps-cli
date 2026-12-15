# lps, the Lens Proof Sign CLI

`lps` adds Content Credentials to PDFs, photos, and videos with the Lens Proof Sign API, and
reads validation reports and usage. It is built for people at a shell and for AI agents that
run shell commands. It has no dependencies outside the Go standard library.

## Install

With Homebrew on macOS or Linux:

```sh
brew install lensproof/tap/lps
```

Or download the archive for your system from the [releases](https://github.com/lensproof/lps-cli/releases),
then check it before you run it:

```sh
shasum -a 256 -c checksums.txt --ignore-missing
gh attestation verify lps_*.tar.gz --repo lensproof/lps-cli
```

Or build it with Go 1.27 or later:

```sh
go install github.com/lensproof/lps-cli/cmd/lps@latest
```

`lps --version` prints the version. There is no Windows build yet. The release binaries are
reproducible: `scripts/release-build.sh vX.Y.Z` on the tagged commit, with the Go version in
`go.mod`, gives the hashes in the release's `binaries.sha256`.

## Use

```sh
lps login                                  # paste a key from https://sign.lensproof.app/developers
lps sign photo.jpg                         # writes 2026-12-15_photo-signed.jpg and names it
                                           # (next to the input, or in LPS_OUTPUT_DIR; -o picks a path)
lps validate 2026-12-15_photo-signed.jpg   # prints the report's status codes
lps usage                                  # limits, counts, starter signatures left
lps formats                                # accepted types and size limits, offline
```

Add `--json` to any command to get one JSON object on stdout. Run `lps help` for every flag
and the exit code table. Something wrong? `lps status` checks the key, and
`lps help troubleshooting` (the same text as [TROUBLESHOOTING.md](TROUBLESHOOTING.md)) says
what each error means and what to do.

## The API key

`lps login` checks the key with the free usage endpoint, then saves it in the macOS keychain
or the Linux Secret Service, one key per API origin. At a terminal it asks for the key at a
hidden prompt. On a workstation with a keychain you can also pipe the key in from a secret
manager: `op read <ref> | lps login --with-key`. In CI, set `LENS_PROOF_SIGN_API_KEY` from your
secret store instead: CI runners usually have no unlocked keychain. The variable wins over a
saved key. `lps status`
says which one is in use, and `lps logout` removes the saved key. Where there is no keychain,
lps refuses to save rather than write the key to a plain file.

## What it does for you

The API documents rules that every caller must follow. The CLI follows them so that you do
not have to write them yourself.

- **The bytes decide the type.** The CLI reads the file's contents, the same way the API
  does, and sends the matching `Content-Type`. A file named `.png` that holds a JPEG is sent
  as `image/jpeg`.
- **Nothing is sent that the API would refuse.** Type, size, and whether the output can be
  written are all checked first. The API counts a request that it refuses after admission,
  so this check saves signatures. `--dry-run` runs only the checks and needs no key.
- **A rerun reuses the file's key.** Each file gets one `Idempotency-Key`, saved on disk
  before the request is sent and kept after the signed file is written. If the answer is
  lost, the process is killed, or the timeout runs out, running the same command again
  within 23 hours sends the same key, and for an approved organization the API replays a
  billed signature at no charge. Past that window, or once a starter workspace has answered,
  signing the file again exits `7` and sends nothing until you pass `--new-key`, which is
  billed. Starter workspaces ignore the key and bill every request, so the CLI does not
  retry there, and before it resends a key that may already be billed it asks `/v1/usage`
  which kind of workspace this is. If usage cannot answer, it sends nothing (exit `6`). Your
  own `--idempotency-key` gets the same check before every send and is refused for a starter
  workspace. An "approved" answer is remembered for 24 hours per API origin and key ID, so a
  batch makes about one usage call; a starter answer is never remembered. The marker lives in
  the state folder, so without a writable one every caller-key send asks usage, which allows
  30 reads a minute.
- **Retries follow the published table, and every attempt is counted.** A `429`, a busy server, or a key still in use
  waits for `Retry-After`. A `500`, `502`, or `503` backs off. A `504` from validation is
  retried once. Nothing else is retried. The CLI never waits longer than `--timeout`, and it
  reports the wait instead.
- **The key stays out of sight.** The key comes from `LENS_PROOF_SIGN_API_KEY` or the OS
  keychain. There is no flag for it, because flags show up in shell history and process
  lists, and the keychain tools get it on stdin for the same reason. It is never
  printed, and it is only sent over HTTPS. On macOS the saved key is protected from other
  users, not from other programs you run: they can read it with `security find-generic-password`. Redirects are refused.
- **The output is never half written.** The signed file is written to a temp file, synced,
  and moved into place. The input is never overwritten, and an existing output is replaced
  only with `--force`.

## At a terminal

A person at a terminal gets a progress line (upload, signing, download) and colored results.
It appears only after a quarter second, so fast commands stay quiet. `--json`, a pipe,
`TERM=dumb`, and `CI` turn both off, so scripts and agents get plain text. `NO_COLOR` turns
off color only; the progress line stays.

## For agents

- Use `--json`: stdout is one JSON object, stderr is empty, and progress goes in `notices`.
  Branch on `exitCode` and `error.code`. Never parse `error.message`.
- `lps help agents` prints the agent guide, which is also `skills/lps/SKILL.md`. A test keeps
  it in step with the binary.
- Exit `6` means "run the same command again later, unchanged". Exit `7` means signing the
  file again would be billed, so ask the person before you pass `--new-key`.
- A validation report with no failure codes says nothing about whether the content is true.
  Report the codes. Do not summarize them as "verified".
- Never ask a person to paste the API key into a chat. Ask them to set the variable, or use a
  secret manager such as `op run`.

## Build and test

```sh
go build -o lps ./cmd/lps
scripts/check.sh   # gofmt, vet, staticcheck, govulncheck, race tests, built-binary e2e
```

The format table can be checked against the server's own format registry: set
`LPS_BACKEND_FORMATS` to its path. Without it that one test is skipped; set
`LPS_REQUIRE_DRIFT=1` to make it fail instead.

`LPS_API_ORIGIN` points the CLI at another API host. It must be HTTPS, except for loopback
addresses used by tests.
