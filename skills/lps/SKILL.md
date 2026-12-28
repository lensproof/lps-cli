---
name: lps
description: Sign PDFs, photos, and videos with C2PA Content Credentials, make a marked copy of a photo for each recipient, find out which copy a leaked picture came from, or read a file's validation codes, with the Lens Proof Sign CLI (lps). Use when a task asks to sign, add Content Credentials to, copy for a recipient, trace, or validate a file with Lens Proof Sign, or to check its usage.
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
- `lps status --json` says whether a key is set up and works, and reports `orgId` when the API
  returns it. Free. Run it first.
- `lps copy <photo> --for <label> --json` makes one marked copy of a JPEG or PNG for one
  recipient. Each copy is billed as one signature. It reports `output`, `photoId`, `copyId` and
  `record`, and `manifestId` when it can be read from the signed copy. The label, the photo's file
  name and the signed copy's path stay on this computer.
- `lps trace <picture> --json` says which copy a picture came from. Not billed. It sends the
  picture, and for photos that look like it, their small reference pictures, a photo key and
  copy names. It reports `verdict`, `photoId`, `copyId` and `label`, and `photoName`, `madeAt`,
  `copyPath`, `copyPathFound` and `manifestId` when `lps copy` kept them. A copy made by an earlier
  version of `lps` has no `manifestId`, and one made by `lps` 0.2 or earlier has none of these.
  `manifestId` names the signed copy that `lps copy` made, not the traced picture, so never give it
  as the picture's ID. `lps` does not check the signature. `--remote` also compares the records
  saved with Lens Proof.
  A `none` has `reason`: `no_mark`, `no_lookalike` or `not_compared`. With `no_mark` it has the
  `photoId` of a photo that looks like the picture, and `photoName` when kept. That photo is not a
  match. Read `verdict` or the exit code. A match with `labelNotOpened` has a label here that was
  not read, so do not say that the copy has none. It is sealed, and no records key was given, or it
  is sealed to another key. `photosNotCompared` counts photos that looked like the
  picture and were left out, because `lps` compares at most five kept pictures, and a photo kept
  with two takes two of them. An answer with it is not complete. `--report <path>` also writes the answer to a text file
  and reports `reportPath`. Use it only when the person asks for a file. The file names who the
  copy is for.
- `lps records import <file>... --json` reads record files into the records folder, so that
  `lps trace` can use copies made in the Sign console or on another computer. A file is a trace
  record or an export from `lps records export`. Offline and not billed. It reports `copiesKept`,
  `alreadyHere`, `labelsKept`, `copies`, `skipped` and `skippedCount`, and exits 5 when anything
  was skipped. That includes a `record_write_failed` from this command, which is not billed.
  `skipped` lists at most 100 things, and `skippedCount` counts them all. `photosWithoutCopies`
  counts photos left out because they have no marked copies to trace, which is not a failure.
  `photosKeptWithoutCopies` counts photos kept from an export that held none of their copies.
  `photo_key_conflict` from an import means that the photo here under that id has another picture
  or fingerprint. Tell the person, and delete nothing without their yes. A notice can say that the
  records key was replaced: tell the person, who runs the rotate it names.
  `--for <label>` names who the copies of trace records are for. Pass the paths, and do not open
  the files: a trace record is a secret. It needs a records key, as `lps copy` does. It does not
  read a file named `.pem`. Import only records from someone the person trusts, and ask when you do
  not know who sent a file. The sender decides who a copy is said to be for, and someone with the
  public records key can seal a label for a copy that has none. Imported records are compared in
  every later trace and can push the person's own out of the five that are compared, and
  `lps records save` also saves the sealed ones.
- `lps records list --json` lists the copies made on this computer. Offline, unless you add
  `--remote`, which lists the saved photos.
- `lps records save --json` saves the sealed records with Lens Proof. Not billed. `photos` lists
  what is saved and `skipped` lists each photo that was not saved, with its `code`.
  `photo_key_conflict` there means that records here of one photo differ. Tell the person, and
  delete nothing without their yes.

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
| 6 | No usable answer yet | Rerun the same command later. Leave out `--new-key` or `--new-copy` when `error.hint` says so. |
| 7 | Signing or copying this file again is billed | Ask the person before adding `--new-key`, or `--new-copy` for `lps copy`. |
| 9 | No Content Credentials in the file | Report it. |
| 10 | Failure codes present (`--fail-on-failure`) | Report the codes. |
| 11 | `lps trace` found a lead only | Say that it is unconfirmed and not evidence against anyone. |
| 12 | `lps trace` found no mark | Say that the picture can still be one of the copies. A `photoId` with it is not a match. |
<!-- exit-codes:end -->

A lead and a "none" are answers, so their JSON has `"ok": true`. Read `verdict` or the exit code.

## Rules

- Never ask for, print, or read the API key. Never run `lps login`: the person does.
- Add `--new-key`, `--new-copy` or `--force` only after the person says yes.
- Do not edit a signed file or a marked copy.
- Report validation codes as codes. Never call a file verified, authentic, or trusted.
- A starter workspace bills every request, reruns included. Check `lps usage --json` before
  signing or copying several files.
- The records key file holds a private key. Never open, print, move, or commit it. The person
  makes it with `lps records key new`, and runs the commands that use it in their own terminal:
  `lps copy`, `lps trace` and `lps records` when `LPS_RECORDS_KEY` or `--key-file <file>` names it.
  Give them the command to run.
- Never run `lps records rotate`. It reads two private key files and seals the records on this computer
  to the new one, so only the person runs it. Never delete an old key file: saved records, exports and
  backups can still need it.
- Add `--plain-record` only when the person asks for it. It keeps the record, the label, the
  photo's file name and the copy's path and manifest ID unsealed on this computer.
- Never print, log, or commit a trace record, or the `name` or `unconfirmedName` that a trace
  reports.
- Report a trace with its limits. A match says which copy a picture came from. It does not say who
  shared it, and it is not proof. A lead is unconfirmed. After a "none", the picture can still be
  one of the copies.
- Do not promise that a copy can be traced. A mark can be lost.
- `lps records delete` cannot be undone. Add `--yes` only after the person says yes.

## When something fails

Branch on `error.code`. Full guide: `lps help troubleshooting`.

- `missing_api_key`, `unauthorized`, `key_revoked`, `key_expired`: ask the person to run
  `lps login` in their terminal, then `lps status --json`.
- `needs_terminal`: you ran `lps login`. Ask the person to run it instead.
- Exit 6, any code: rerun the same command after `error.retryAfterSeconds` seconds if that field is present. If `error.hint` says to run it without `--new-key` or `--new-copy`, leave that flag out: with it, the rerun is a new, billed request.
- `needs_new_key`, `idempotency_key_used`, `idempotency_replay_limit`: exit 7. Ask the person before `--new-key`, or `--new-copy` for `lps copy`; it bills again. With `recordsKeyId`, an earlier copy of that photo was made with another records key, so tell the person that key id first. If the message says that the file was sent with more than one key, ask before `--idempotency-key <key>` too: it bills again if that key was not billed.
- `idempotency_key_not_honored`: exit 7. A starter workspace ignores `--idempotency-key <key>`; ask the person before signing without it, because that spends a starter signature.
- `copy_exists`: exit 7. This photo already has a copy for this label. Use that copy, or ask the person before `--new-copy`. When the file at the path in `error.hint` was never written, rerun the command that made the copy, without `--new-copy`.
- `output_write_failed`, `record_write_failed`: exit 1. The file may be billed, and it was not written. Fix the folder or the name, then rerun without `--new-key` or `--new-copy`. `lps trace --report` is not billed.
- `unrecognized_file`, `file_too_large`: exit 5. Check `lps formats --json`.
- `unsupported_photo_type`, `photo_size_unsupported`, `photo_type_unsupported`, `unreadable_file`, `copy_too_large`, `location_not_removable`: exit 5. This photo cannot be used as it is. Tell the person.
- `photo_not_markable`: exit 5. One more try can work, because each copy gets a new mark. In a starter workspace, ask first.
- `no_records_key`, `key_file_unreadable`, `key_file_shared`: no usable records key. Ask the person to name the key file or fix it. Do not switch to `--plain-record` on your own.
- `record_not_found`: exit 5. There is no trace record to work with. Tell the person. A copy made in the console or elsewhere can be read in with `lps records import`.
- `record_other_key`, `record_does_not_open`, `record_unreadable`: exit 5. The records do not open with this key file. Ask the person which one they were sealed to. From `lps records import`, `skipped` names each file and why, and the rest were kept.
- `records_key_replaced`: exit 5. The records here were moved to another key, and nothing was sent. Ask the person for the new key file. Never rotate back on your own.
- `records_busy`: exit 6. `lps records rotate` or `lps records delete` and another command need the records folder at the same time. Rerun later.
- `storage_not_enabled`: exit 5. An organization admin has to turn storage on. Never do that for them.
- `sealing_key_changed`, `photo_not_found`, `record_limit_reached`: exit 5 from `lps records save`. Report `photos` and `skipped`, and keep the records on this computer. For `sealing_key_changed`, tell the person that `lps records rotate` can seal them to the current key.
- `invalid_record_request`: exit 5. Check `--org <id>`: it must be the organization of the API key.
- `confirmation_needed`: exit 2. Nothing was deleted. Ask the person before `--yes`.
- `identity_key_unusable`, `identity_certificate_expired`: exit 4. Stop the whole batch and tell the person; an organization admin must fix the identity before any file can sign.
