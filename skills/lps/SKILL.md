---
name: lps
description: Sign PDFs, photos, and videos with C2PA Content Credentials, or read a file's validation codes, with the Lens Proof Sign CLI (lps). Use when a task asks to sign, add Content Credentials to, or validate a file with Lens Proof Sign, or to check its usage.
---

# lps

Pass `--json` to every command. Stdout is then one JSON object and stderr is empty. Branch on
the exit code and `error.code`, never on `error.message`.

- `lps sign <file> --json` writes the signed copy and reports `output`. `-o <path>` picks the
  path. `--dry-run` checks the file and sends nothing.
- `lps validate <file> --json` lists status codes per manifest. `--full` adds the whole report,
  which is large.
- `lps usage --json` shows limits and what is left. Free.
- `lps formats --json` lists accepted types and size caps. Offline.
- `lps status --json` says whether a key is set up and works. Free. Run it first.

## Exit codes

<!-- exit-codes:start -->
| Code | Meaning | Next |
| --- | --- | --- |
| 0 | Done | Report the result. |
| 1 | lps failed | Report `error.code` and `requestId`. |
| 2 | Bad command or flag; nothing sent | Fix the command. |
| 3 | No usable API key | Ask the person to run `lps login` in their own terminal. |
| 4 | The organization cannot sign now | Tell the person; an admin acts. |
| 5 | The file or request was refused | Report `error.code`; do not retry unchanged. |
| 6 | No usable answer yet | Rerun the same command later, unchanged. |
| 7 | Signing this file again is billed | Ask the person before adding `--new-key`. |
| 9 | No Content Credentials in the file | Report it. |
| 10 | Failure codes present (`--fail-on-failure`) | Report the codes. |
<!-- exit-codes:end -->

## Rules

- Never ask for, print, or read the API key. Never run `lps login`: the person does.
- Add `--new-key` or `--force` only after the person says yes.
- Do not edit a signed file.
- Report validation codes as codes. Never call a file verified, authentic, or trusted.
- A starter workspace bills every request, reruns included. Check `lps usage --json` before
  signing several files.

## When something fails

Branch on `error.code`. Full guide: `lps help troubleshooting`.

- `missing_api_key`, `unauthorized`, `key_revoked`, `key_expired`: ask the person to run
  `lps login` in their terminal, then `lps status --json`.
- `needs_terminal`: you ran `lps login`. Ask the person to run it instead.
- Exit 6, any code: rerun the same command, unchanged, after `error.retryAfterSeconds` seconds if that field is present.
- `needs_new_key`, `idempotency_key_used`, `idempotency_replay_limit`: exit 7. Ask the person before `--new-key`; it bills again.
- `idempotency_key_not_honored`: exit 7. A starter workspace ignores `--idempotency-key <key>`; ask the person before signing without it, because that spends a starter signature.
- `unrecognized_file`, `file_too_large`: exit 5. Check `lps formats --json`.
- `identity_key_unusable`, `identity_certificate_expired`: exit 4. Stop the whole batch and tell the person; an organization admin must fix the identity before any file can sign.
