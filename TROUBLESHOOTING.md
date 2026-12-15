# Troubleshooting lps

Find what you see, then do what it says. Every failure prints an `Error:` line and a next
step. With `--json`, the same failure is `error.code` and `exitCode`.

**For coding agents:** branch on the exit code and `error.code`, never on the message. The
short version is in `lps help agents`. Never ask for, read, or print the API key, and never
run `lps login`: ask the person to.

Start here when anything is wrong with the key:

```
lps status
```

It shows the API origin, the start of the key in use (`lps_live_` and four characters), where
it came from (the environment or the keychain), and whether it works. It is free.

## The key

### `missing_api_key` (exit 3): "No API key"

No key is set for this API origin.

- At your own computer: run `lps login` and paste the key at the prompt. It is saved in the
  macOS keychain or the Linux Secret Service.
- In CI or a script: set `LENS_PROOF_SIGN_API_KEY` from your secret store. On a workstation
  with a keychain you can also pipe the key in: `op read <ref> | lps login --with-key`.
- No key yet: create one in the developer console, https://sign.lensproof.app/developers.

A key saved for one origin is not used for another. If you set `LPS_API_ORIGIN`, log in again
for that origin.

### `unauthorized`, `key_revoked`, `key_expired` (exit 3): the key was refused

The key is wrong, was revoked, or has expired. Create a new key in the developer console,
then run `lps login` again. `lps status` says whether the key came from
`LENS_PROOF_SIGN_API_KEY` or the keychain.

### `malformed_api_key` (exit 3): "does not look like a Lens Proof Sign API key"

Nothing was sent. A key looks like `lps_live_`, 16 hex digits, an underscore, and 43 more
characters. Copy it again from the developer console. A stray space or a missing piece is the
usual cause.

### The saved key is not the one being used

`LENS_PROOF_SIGN_API_KEY` wins over the keychain. `lps status` shows `Key from
LENS_PROOF_SIGN_API_KEY` in that case. Unset the variable to use the saved key.

### `needs_terminal` (exit 2): "lps login needs a person at a terminal"

`lps login` ran without a terminal, usually from an agent or a script. Run it yourself in a
terminal. For CI, set `LENS_PROOF_SIGN_API_KEY` instead; CI runners usually have no keychain.

### `no_keychain` (exit 2): no keychain lps can use

This happens on Windows, and on Linux without `secret-tool` or an unlocked keyring (common
over SSH and in containers). lps never writes a key to a plain file. Set
`LENS_PROOF_SIGN_API_KEY` from your secret manager instead.

### `keychain_unavailable` or `keychain_write_failed`

The keychain is locked or refused access. `keychain_unavailable` exits 3 from every command,
`lps logout` included; `keychain_write_failed` (login could not save) exits 1. On macOS over
SSH, run `security unlock-keychain`, then try again. Or set `LENS_PROOF_SIGN_API_KEY`.

On Linux, `secret-tool` gives the same answer for a locked keyring as for a missing key, so a
locked keyring shows up as `missing_api_key`, and `lps logout` says no key was saved. Unlock
the keyring (log in to the desktop session, or start `gnome-keyring-daemon --unlock`) and try
again.

### Logging out

`lps logout` removes the saved key from this computer. The key still works until you revoke
it in the developer console.

## Signing

### Exit 6: "try again later"

The API did not give a usable answer: no network (`network_error`), a rate limit, or the
service is busy. Run the **same command** again, unchanged, after the time it gives. For an
approved organization this is free: lps keeps the request's Idempotency-Key for 23 hours, so
a rerun replays the first signature instead of billing a new one.

If you run it from a different computer or a fresh container, add the
`--idempotency-key <key>` that the failed run printed. With your own key, lps first asks
`/v1/usage` which kind of workspace this is. A starter workspace ignores the key and bills every
request, so there lps refuses the key and sends nothing.

`workspace_unknown` is the same advice. An earlier run sent this file and may have been
billed, and the usage check did not answer, so lps could not tell whether this is a starter
workspace, which bills every request. It sent nothing. Run the same command again later.

### `response_too_large` (exit 1)

The answer was larger than any signed file the API returns, so lps did not keep it. It may
still have been billed, and the Idempotency-Key is kept. Check `LPS_API_ORIGIN`: something
other than the Sign API may be answering.

### `idempotency_key_not_honored` (exit 7)

You passed `--idempotency-key` and the key belongs to a starter workspace. A starter workspace
ignores the key and bills every request, so the key cannot keep a rerun free, and lps sent
nothing. An earlier send with this key may already have spent a starter signature, so run
`lps usage` first. Running the command without `--idempotency-key` sends the file and spends
one starter signature.

### `needs_new_key`, `idempotency_key_used`, `idempotency_replay_limit` (exit 7)

Signing this file again would be a new, billed signature. Add `--new-key` only if you mean
to sign it again and pay for it. `idempotency_replay_limit` clears at 00:00 UTC.

A starter workspace bills every request, reruns included, so exit 7 there means "this uses
another starter signature".

### `insufficient_credits`, `billing_hold`, `credit_limit_reached`, `customer_paused` (exit 4)

The organization cannot sign right now. An organization admin can see why in the developer
console. `lps usage` shows where the organization stands.

### `identity_key_unusable`, `identity_certificate_expired` (exit 4)

The organization signs with its own identity, and that identity cannot be used. For
`identity_key_unusable`, the signing key in the organization's AWS account is disabled,
scheduled for deletion, missing, or no longer allowed; the request was not charged. Every
signature for the organization fails the same way, so stop a batch rather than retrying. An
organization admin re-enables or replaces the key (or renews the certificate), then the same
command works. A brief AWS outage is different: it answers `identity_signer_unreachable`
(exit 6), and a rerun later is right.

### `unrecognized_file`, `file_too_large` (exit 5)

The file is not a type the API accepts, or it is too big. `lps formats` lists the types and
size limits. lps decides the type from the file's contents, not its name.

### `output_exists` (exit 5)

The signed copy would replace a file. Pick another path with `-o`, or add `--force`.

### `journal_unavailable` (exit 2)

The CLI cannot keep this file's Idempotency-Key on disk, so it sends nothing. Without that
record, a rerun could not reuse the key and might be billed again. Set `LPS_STATE_DIR` to an
absolute path of a folder this user can write and no other user can (a shared folder such as
`/tmp` is refused), or pass `--idempotency-key` with a UUID you keep
and reuse on reruns.

### `output_dir_missing` (exit 2)

`LPS_OUTPUT_DIR` names a folder that does not exist. Nothing was sent. Create the folder, fix
the variable, or pass `-o`.

### Where did the signed file go?

At a terminal, the summary names the file. When stdout is a pipe or a file, or stderr is
redirected, `lps sign` prints the bare path on stdout, so `out=$(lps sign photo.jpg)` works.
Without `-o`, the file goes in `LPS_OUTPUT_DIR` if it is set,
otherwise next to the input, named `YYYY-MM-DD_<name>-signed.<ext>`.

## Validating

### `signingCredential.untrusted` in the failure codes

Expected for a file signed by a starter workspace: starter signatures use a test certificate
that is not publicly trusted.

### Exit 9: no Content Credentials

The file has no C2PA manifest. It may never have been signed, or something removed the
credentials when it re-saved the file.

## The terminal

### No colors, or no progress line

Color and the progress line appear only at a terminal. `--json`, a pipe, `TERM=dumb`, and
`CI` turn both off. `NO_COLOR` turns off color only.

### Garbled characters

Your terminal does not show Unicode symbols. Set `TERM=dumb` for plain output, or use
`--json`.

## Network

### A proxy or corporate network

lps uses `HTTPS_PROXY` and `NO_PROXY` like other tools. A network that changes TLS
certificates needs its root certificate in the system trust store.

### `redirect_refused` (exit 5)

The API never redirects, so a redirect means `LPS_API_ORIGIN` is wrong or something in
between is answering. Unset `LPS_API_ORIGIN` to use the default.

## Reporting a problem

Send `lps --version`, the command, the exit code, `error.code`, and the `requestId` from the
error. Never send the API key: lps prints it as `[redacted]` if it ever appears.
