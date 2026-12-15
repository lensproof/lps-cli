# Security

## What the CLI holds

- The API key, from `LENS_PROOF_SIGN_API_KEY` or, after `lps login`, from the OS credential
  store: the macOS keychain (`security`, service `lens-proof-sign-cli`, account = API origin)
  or the Linux Secret Service (`secret-tool`). The key reaches those tools on stdin, never in
  their arguments. lps never writes it to a plain file, never prints it, and never accepts it
  as a flag or argument. `lps login` refuses to run without a terminal unless `--with-key`
  is given. That keeps an agent from starting an interactive login, but anything that already
  holds a key can still pipe it to `--with-key`; the skill tells agents never to run login.
  On macOS the keychain item trusts `/usr/bin/security`, so any process running as the same
  user can read the saved key with `security find-generic-password -s lens-proof-sign-cli
  -a <origin> -w` and no prompt. The keychain protects the key at rest and from other users,
  not from your own other programs.
- Idempotency-Keys, one small JSON file per file signed, in the user cache folder
  (`LPS_STATE_DIR` overrides it, and must be an absolute path). A folder the CLI creates is
  mode 0700, and each file is 0600. An existing folder that group or others can write is
  refused; one that others can only read keeps its permissions, so they can list the file
  names (hashes) but not read the files. A file is named by the SHA-256 of the API origin and
  the input, and holds the key, when it was sent, whether it was delivered, and the output
  path.
- One marker per API origin and key, named by the SHA-256 of the origin and the key's public
  ID (never the secret), saying usage answered "approved" and when. It lets a batch skip
  repeated usage calls and counts for 24 hours.
- Journal entries and markers, readable or not, are removed 30 days after their last use.
- A signed copy keeps the input's permission bits, minus what your umask removes.
- Nothing else. The CLI sends no telemetry and checks for no updates.

## Network

- HTTPS only. `LPS_API_ORIGIN` may use plain HTTP only for loopback addresses.
- Redirects are refused, so the key is never sent to a host the user did not choose.
- Go's own debug logging (`GODEBUG=http2debug`) goes through the same redactor as stdout
  and stderr, so it cannot print the key.
- net/http cannot resend a request on its own; every request the server sees is an attempt
  the CLI counted and reported.
- Only headers the API accepts are sent: `Authorization`, `Content-Type`,
  `Idempotency-Key`, `User-Agent`, and the optional `X-Lens-AI-*` headers.

## Supply chain

The module has no dependencies outside the Go standard library. `scripts/check.sh` runs
`govulncheck` on every check.

## Reporting a problem

Report a vulnerability by email to security@lensproof.app. Do not open a public issue, and
never include an API key.
