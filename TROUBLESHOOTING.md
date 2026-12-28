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

When the hint says that lps could not connect to the API, nothing was sent, and that run billed
nothing. Behind a proxy (`HTTPS_PROXY`) lps cannot tell, so there it counts a request that got no
answer as one that may have been billed.

There is one exception. If the command had `--new-key` or `--new-copy` and the hint says to run it
without that flag, leave the flag out. With it, the rerun makes a new key, which is a new, billed
request. When the hint does not say so, this request was not billed, so keep the flag.

If you run `lps sign` from a different computer or a fresh container, add the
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
to sign it again and pay for it. For `lps copy` the flag is `--new-copy`.

The API does not count every refusal. The hint then says "This run billed nothing" or "nothing was sent", or the
code is one such as `unauthorized`, `billing_hold` or `customer_paused`. The new key was then not used, and a run
without the flag is again about the signature from before. After any other failure, a run without the flag sends
the new key, and that can be billed.

`idempotency_replay_limit` clears at 00:00 UTC.

`lps sign` also says `needs_new_key` when you gave the key with `--idempotency-key` and lps had not seen it
before. The hint names the key. Sending it again is free for an approved organization within 24 hours of its
first use, wherever that was.

lps counts the age of a key with this computer's clock. If the clock was ahead when a file was sent and you set
it right since, wait for the time that lps saved, or run `lps usage` first. More than a day after the send, a key
can look younger than it is, and sending it again is then billed.

Both commands say `needs_new_key` when a file was sent with more than one `Idempotency-Key` and lps
cannot tell which of them was billed. This happens when an lps before v0.7.0 and a later one send the
same file at the same time, or when a run with `--idempotency-key` was stopped. Nothing is sent.
`lps usage` shows how much was billed, but not for which key. For `lps sign`, the hint names the keys that can still be free. `--idempotency-key` with a key
that was billed is a free replay for an approved organization, and with a key that was not billed it
is a new, billed signature. A copy can only be made again with `--new-copy`, which is billed. Update
every lps on the computer, so that this does not come back.

`lps copy` asks the same when the two made one copy in two ways: with and without `--photo-key-from`,
or with two records keys. `recordsKeyId` is then the records key of the other copy, and lps cannot tell
whether it is the same one. Running the command with that key does not send anything either. When lps
knows that the other copy is the same one and was made, it says `copy_exists` and where the file is.

When the answer to `--new-copy` is lost, run the command again without `--new-copy`. It sends the same
key and does not ask about the same entries again. But when you have made the copy once more since, with
or without `--photo-key-from`, it says `copy_exists` and names that copy or its file. An entry that lps
v0.7.2 or earlier wrote can ask once more.

When the API refuses `--new-copy` without counting it, as above, a run without `--new-copy` is again about the
copy from before. Run it with `--new-copy` again for a new one. After any other failure, a run without
`--new-copy` makes the new copy, and that can be billed.

`--new-copy` answers the question for the command that you add it to. The other of the two commands can
still ask, because its key may never have been billed. Use the copy that `--new-copy` made. Add
`--new-copy` to the other command too only if you want one more copy and mean to pay for it.

`lps copy` also says `needs_new_key` when it finds an entry for a copy of the same photo and cannot
tell who that copy was for, or when the copy may have been billed already. Nothing is sent.

- This copy was not sent yet, and the entry was made with another records key. The message and
  `recordsKeyId` give the key id. Run the command with that key, and without `--plain-record`. If
  `lps records rotate` replaced that key, run the same rotate again first, with the same
  `LPS_STATE_DIR`. It moves the entry to the new key.
- Or the same command ran before without `--photo-key-from`, or with another one, and its copy was
  lost. Within a day, run it as it was run then, which sends the same `Idempotency-Key`.
- Or the entry's file is damaged. The message names the file. Every new copy of that photo asks until
  the file is removed, which happens 30 days after it was written. You can delete it yourself, once
  you know from `lps usage` what was billed.

If you know that this copy is another one, add `--new-copy`.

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

The output would replace a file. Pick another path, with `-o` for `lps sign` and `lps copy`, or with
`--report` for `lps validate` and `lps trace`. `lps sign`, `lps validate` and `lps trace` also take
`--force` to replace it. `lps copy` and `lps records` never write over a file that you name.

### `output_write_failed` (exit 1)

The request worked, and lps could not write the file. The disk may be full, or the file name too
long. `lps trace --report` is never billed, so it is safe to run the same command again.
For `lps sign` and `lps copy` the request may be billed. Fix the problem, then run the same command
again, without `--new-key` or `--new-copy`. For an approved organization that is a free replay, and
there is only one, so fix the problem first. A starter workspace bills every request, so there lps
stops with exit 7.

lps checks the folder before it sends anything, but not the length of the name. If the photo or
document has a very long name, pick a short output name with `-o`.

### `journal_unavailable` (exit 2)

The CLI cannot keep this file's Idempotency-Key on disk, so it sends nothing. Without that
record, a rerun could not reuse the key and might be billed again. Set `LPS_STATE_DIR` to an
absolute path of a folder this user can write and no other user can (a shared folder such as
`/tmp` is refused). For `lps sign` you can also pass `--idempotency-key` with a UUID you keep
and reuse on reruns.

If the message says "The entries of an earlier lps could not be moved", the cache folder that it
names still holds keys from before v0.7.0. Fix what the message says about that folder and run the
command again. If you set `LPS_STATE_DIR` or remove that folder instead, those keys are not used,
and a file whose answer was lost can be billed again. An earlier `lps` may not find them any more
either, so do not go back to one.

From `lps records rotate` it means that entries of unfinished copies may still be under the old key.
The records in the records folder, if there are any, are on the new key. Fix the state folder, then
run the same rotate again.

### `output_dir_missing` (exit 2)

`LPS_OUTPUT_DIR` names a folder that does not exist. Nothing was sent. Create the folder, fix
the variable, or pass `-o`.

### Where did the signed file go?

At a terminal, the summary names the file. When stdout is a pipe or a file, or stderr is
redirected, `lps sign` prints the bare path on stdout, so `out=$(lps sign photo.jpg)` works.
Without `-o`, the file goes in `LPS_OUTPUT_DIR` if it is set,
otherwise next to the input, named `YYYY-MM-DD_<name>-signed.<ext>`.

## Marked copies

`lps copy` is billed like a signature, so the sections above about exit 6 and exit 7 apply to it too.

### `copy_exists` (exit 7)

This photo already has a copy for this label, or the same command already made one. Nothing was sent.
If you have that copy, use it.

The label is kept before the file is written, so a copy can be billed and its file missing. The hint
then names where `lps` was to write it. Run the command that made it again, without `--new-copy`.
`lps` then writes it with the same `Idempotency-Key` at no charge, or says why it cannot. Add
`--new-copy` only if you want another copy and mean to pay for it.

### `no_records_key` (exit 2)

The command needs your records key file, and neither `--key-file` nor `LPS_RECORDS_KEY` names one.
Nothing was sent.

- No key file yet: run `lps records key new <file>`. The new file holds your private key. It stays on
  this computer and lps never sends it. Back it up: without it, nobody can open your sealed records.
- You have one: set `LPS_RECORDS_KEY` to its path, or pass `--key-file <file>`.
- `lps copy` can also work without a key. `--plain-record` keeps the record and the label unsealed, in
  files that only you can read. `lps records import` takes the same flag for a trace record.
- `lps records import --plain-record` can report this for a copy that is kept here sealed and has no
  label. Leave out `--plain-record`, so that the label can be sealed beside the record.

### `key_file_shared`, `key_file_unreadable` (exit 5)

`key_file_shared` means that other users on this computer can read or change the key file. Run
`chmod 600` on it. `key_file_unreadable` means that the file is missing, or is not a records key.
Check the path in `--key-file` or `LPS_RECORDS_KEY`. The key file is not your API key.

### `unsupported_photo_type`, `photo_size_unsupported`, `photo_type_unsupported` (exit 5)

`lps copy` and `lps trace` take a JPEG or a PNG up to 10 MB. Each side must be 256 to 30,000 pixels,
with at most 50 million pixels in all. The picture must be a still one, with 8 bits for each color,
in RGB or grayscale. Export it again in that form. lps checks the type and the file size before it
sends anything. The API checks the rest.

### `photo_not_markable`, `copy_too_large`, `location_not_removable` (exit 5)

The API could not make a copy of this photo. Only a copy that comes back is billed, but the request
can still use a starter signature or count toward your limits.

- `photo_not_markable`: no mark was both hidden and readable, for example in a blank photo. Try once
  more, because each copy gets a new mark. Then use another photo.
- `copy_too_large`: the marked copy would be over 20 MB. Use a smaller photo.
- `location_not_removable`: the photo's own Content Credentials may show where it was taken, or show
  the photo without a mark, in a part that cannot be removed. Use a version without that part.

### `photo_busy` (exit 6)

Another `lps copy` of the same photo is running, or another `lps` is using the saved
Idempotency-Keys, and this one waited for it until `--timeout`. The first run after an update moves
the saved keys, which can also take longer than a short `--timeout`. Nothing was sent. Run it again
when the other one has finished.

### `photo_key_conflict` (exit 5)

The records do not agree on this photo. Nothing was sent.

- The record in `--photo-key-from` holds another key than the one this photo already has. Leave out
  `--photo-key-from`.
- Or a record kept on this computer is in the way, because it holds another photo key or none. A
  record imported from someone else can do this. The message names the photo id.
  `lps records delete <photoId>` removes every record of that photo on this computer, not only the
  bad one. If some of them are your own, first run `lps records export -o <new file>`. Then delete the
  photo and import that file again. The export leaves out unsealed records.
- From `lps records import` of an export, the photo kept here under this id has another picture or
  fingerprint. One of the two is not the picture of this photo, so neither the photo in the file nor
  its copies were imported. `lps records delete <photoId>` removes all its records here. Then import
  your own file again.
- From `lps records save`, records here of one photo have different pictures or fingerprints, and
  lps cannot tell that `lps copy` made all of them on this computer. One may not be the picture of
  this photo, so nothing was sent for it. `lps records delete <photoId>` removes the wrong one here, and then save
  works. If both are your own, delete neither. Both trace on this computer, and the photo is not saved.

After a delete, lps no longer knows which file the photo was, also when you import its records again.
To copy that file again, add `--photo-key-from` with a record of it, such as `photo.json` in its folder
under the records folder. Without it the copy gets a new photo key, and it can be billed again.

### `record_write_failed` (exit 1)

The API made the copy, and lps could not keep its trace record. A copy without a record can never be
traced, so lps did not write the copy either. It may be billed. Fix the records folder, then run the
same command again, without `--new-copy`.

lps checks the records that it can find for the photo before it sends. It cannot always check a damaged
record that lies under an organization which only the API's answer names. The copy is then made, and may
be billed, before lps finds the damage.

A message that a record under a photo id has another photo key means that a file there is in the way.
`lps records delete <photoId>` removes every record of that photo here. If some of them are your own,
first run `lps records export -o <new file>`, and import that file after the delete. The export leaves
out unsealed records. To copy a deleted photo's file again, see `photo_key_conflict`.

From `lps records import` it exits `5`, and `skipped` names the file whose record or label could not
be kept. Nothing was sent or billed. A record or a label that would be too large to read back is
refused, and nothing of the refused one is written. Fix what the message says, then run the import
again.

### `records_folder_unusable` (exit 5)

lps cannot read or write the folder that holds the trace records, or a file in it is damaged. The
message names it. `LPS_RECORDS_DIR` must be an absolute path of a folder that you can write to.

For a damaged record file, put back your backup of it, or of the folder that it is in. Without a backup,
move that whole folder out of the records folder, and keep it. Then run `lps records import` on an export or
on the trace records of those copies. lps does not know what is not brought back, such as who a copy was for,
so it does not say `copy_exists` for it, and making that copy again is billed.

## Tracing

Tracing is never billed.

### Exit 11: a lead

Only the public mark was read, and anyone can forge that mark. The lead is unconfirmed. It is not
evidence against anyone.

### Exit 12: no mark was found

The picture can still be one of your copies. A mark can be lost when a picture is cropped, edited, or
made small. lps says why it read no mark. With `--json`, `reason` is one of these:

- `no_mark`: the picture looks like one of your photos, but no copy's mark could be read. lps names
  that photo by its `photoId`, and by its file name when lps copy kept it. It is not a match.
- `no_lookalike`: none of the photos compared looks like the picture.
- `not_compared`: not everything was compared. Either none of the records could be compared with
  the picture, because each one that lps could open was made with another fingerprint model. Or
  more photos looked like the picture than the five lps compares. A photo kept with two pictures
  takes two of the five.

Before you stop looking:

- Find a larger or less edited version of the picture.
- Look at what was compared. lps says how many copies it checked, how many records it could not open
  (`recordsNotOpened`), and how many were made with another fingerprint model
  (`recordsSkippedForModel`).
- When an answer is not a match, lps also says how many photos looked like the picture and were not
  compared (`photosNotCompared`). Records imported from others can take up the five places. To
  compare your own only, import just their record files into a new folder named by
  `LPS_RECORDS_DIR`, and trace again.
- Add `--remote` if copies were made on another computer and saved with Lens Proof.
- For copies made in the Sign console, or on another computer and not saved, read their record
  files in with `lps records import <file>`.

### `record_not_found` (exit 5)

There is no trace record to work with. `lps trace` found none to compare with, or `lps records delete`
found none for that photo id, or `lps records rotate` found nothing sealed in the records folder. Run
`lps records list`. Records are kept for each computer and user, and
`LPS_RECORDS_DIR` can name another folder. A copy made in the Sign console or on another computer
needs its record from there: `lps records import <file>` reads it in. `--remote` covers the records
saved with Lens Proof.

### `record_other_key`, `record_does_not_open`, `record_unreadable` (exit 5)

`record_other_key` means that the record is sealed to another records key. Pass that key file with
`--key-file`. Older records open only with the key they were sealed to, so keep every key file.
From `lps copy`, it can also mean that `lps records rotate` stopped before it was done. Run that command
again first.
`record_does_not_open` means that the key is wrong or the record was changed.
`record_unreadable` means that the file is not a record, or a part of it is missing.
`lps records import` also gives it for a record whose picture `lps trace` could not send. The picture
has to be a whole color or gray JPEG of at most 1,000,000 bytes and at most 4 scans, without Exif,
XMP or a color profile. Its long side has to be from 256 to 2,048 pixels, and its short side at
least 8. An export is read up to 500,000 copies and labels, 500,000 parts that cannot be used, or
1,280 MB of copies and labels.

From `lps records import`, `skipped` names each file that was left out, with its code and the reason,
and the rest were kept. It lists at most 100 things, and `skippedCount` counts them all. It takes a
trace record or a file of `lps records export`. A sealed record on its own is not one of those:
`lps records open` makes a trace record of it, which can be imported. A file named `.pem` is never
read. Import records only from someone you trust, because the sender decides who a copy is said to
be for.

## Changing the records key

`lps records rotate --key-file <old file> --to-key <new file>` seals the records on this computer to a new
key. It sends nothing. It replaces a file only after the new form was opened again with the new key, so a
run that stops loses nothing. Run the same command again, and it goes on from there.

### `skipped` in the answer of `lps records rotate` (exit 5)

These records were left as they were, and the rest are sealed to the new key. Each one is named with its
code. Keep the old key file, also after a run exits `0`: records saved with Lens Proof, old
exports and old backups still need it.

- `record_other_key`: it is sealed to a third key. Run the command again with that key file as
  `--key-file`. When this is all that a run left, the old key counts as replaced, and `lps copy`
  refuses it.
- `record_does_not_open`, `record_unreadable`: the file is damaged, or it is not where it belongs. Put it
  back from a backup. Then run the command again.

### `records_key_replaced` (exit 5)

`lps records rotate` moved the records in this folder from the key that you gave to `lps copy` to
another one. The message has both key ids. Nothing was sent. Set `LPS_RECORDS_KEY` to the new key
file, or pass it with `--key-file`. If you want the old key back, rotate to it. If the new key file is
lost, make another key with `lps records key new` and use that one.

`lps records import` still takes the old key, because old exports open only with it. It then says that
what it keeps does not trace with the new key, and how to move it.

### `records_busy` (exit 6)

`lps records rotate` and `lps records delete` cannot run at the same time as each other, or as
`lps copy` or `lps records import`. This command waited for the other one until `--timeout`, and then
stopped. It sent nothing and changed nothing. Run it again when the other one has finished.

## Saved records

Saving, listing, reading and deleting records is never billed.

### `skipped` in the answer of `lps records save` (exit 5)

lps did not save these photos, and went on with the rest. Each one is named with its code. The ones
under `photos` are saved. A photo in both lists is saved in part. The error is `photo_key_conflict`
when there is one, and else the last refusal.

- `photo_key_conflict`: the records here of this photo differ, so nothing was sent for it. See
  `photo_key_conflict` above.
- `sealing_key_changed`: the record is sealed to a key that is not your organization's current
  key. If you have the current key's file, run `lps records rotate` with it as `--to-key`, and then save
  again. Without that file it cannot be saved. Keep it and its key file: it still traces on this computer.
- `photo_not_found`: a copy arrived, and its photo is not saved. The photo's part of the record is
  missing here, or somebody deleted the saved photo during the run. Run the command again to see
  which.
- `file_too_large`: the record is over the API's limit.

### `invalid_record_request` (exit 5)

The API did not accept the record. The usual cause is a wrong `--org`. It must be the id of the
organization that your API key belongs to. Run `lps status` to see it, or check Saved records in
the developer console (in the Sealing key card).

### `storage_not_enabled` (exit 5)

Your organization does not keep records with Lens Proof. An organization admin can turn storage on in
the developer console. Your records on this computer still trace.

### `record_limit_reached` (exit 5)

Your organization has saved as much as it can keep. Delete saved photos that you no longer need with
`lps records delete <photoId> --remote`, or contact Lens Proof.

### `photo_not_found` from `--remote` (exit 5)

No photo with that id is saved. `lps records list --remote` shows the saved ids. A record made with
the id `local` has another id there. `lps records save` prints both.

### A large save stops with exit 6

Each copy is one request, and the API takes 300 a minute. The default `--timeout` of 5 minutes is too
short for many copies. What was saved stays saved. Run it again with more time, such as
`lps records save --timeout 1h`.

### `confirmation_needed` (exit 2)

`lps records delete` cannot be undone, so it asks first. It cannot ask with `--json` or without a
terminal. Nothing was deleted. Add `--yes` if you mean it.

## Validating

### `signingCredential.untrusted` in the failure codes

Expected for a file signed by a starter workspace: starter signatures use a test certificate
that is not publicly trusted.

### Exit 9: no Content Credentials (`no_credentials`)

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
certificates needs its root certificate in the system trust store. Behind a proxy lps cannot see
whether a request that got no answer reached the API, so it counts it as one that may have been
billed.

### `redirect_refused` (exit 5)

The API never redirects, so a redirect means `LPS_API_ORIGIN` is wrong or something in
between is answering. Unset `LPS_API_ORIGIN` to use the default.

## Every other code

| Code | Exit | What to do |
| --- | --- | --- |
| `usage`, `unknown_command` | 2 | The command or a flag is wrong. The message says which. Nothing was sent. |
| `invalid_origin` | 2 | `LPS_API_ORIGIN` is not an https origin. Fix it or unset it. |
| `no_key_entered` | 2 | `lps login` got no key. Run it again. |
| `customer_paused` | 4 | API access is not open for your organization. Contact Lens Proof. |
| `input_unreadable` | 5 | The file is missing, is not a regular file, or you cannot read it. |
| `output_unwritable` | 5 | The output folder is missing, you cannot write to it, or the output path is itself a folder. Nothing was sent. |
| `output_is_input` | 5 | The output path is the input file. Pick another path with `-o` or `--report`. |
| `unreadable_file` | 5 | The file is damaged, incomplete, or built in a way that the API cannot read. Export it again. In `lps trace`, a message about a reference is about a photo record kept here, and the hint names it. |
| `ai_disclosure_required` | 5 | Your API key needs an AI source. Add `--ai-source`. |
| `ai_disclosure_locked` | 5 | Your API key sets the AI values itself. Leave out `--ai-source` and `--ai-oversight`. |
| `invalid_ai_disclosure`, `invalid_idempotency_key` | 5 | The API did not accept the value of a flag. Check `lps help sign`. |
| `manifest_unreadable` | 5 | The file's Content Credentials are damaged, or in a form that the validator cannot read. |
| `remote_manifest_not_fetched` | 5 | The Content Credentials are stored elsewhere, and the API does not fetch them. |
| `report_too_large` | 5 | The validation report is over 16 MB. |
| `not_found` | 5 | This API host does not have that route. Check `LPS_API_ORIGIN`. |
| `rate_limited_per_minute`, `rate_limited_per_day`, `trial_daily_cap` | 6 | A limit was reached. Wait for the time it gives. |
| `idempotency_key_in_use` | 6 | An earlier request with this key is still running. Wait for the time it gives. |
| `server_busy`, `service_unavailable`, `signing_failed`, `validation_failed`, `validation_timeout` | 6 | The API could not finish the request. Run the command again later. |
| `unexpected_response` | 6 | The API answered, but not with something lps can use. Check `LPS_API_ORIGIN`, then run it again. |
| `deadline_exceeded` | 6 | `--timeout` ran out first. Pass a longer one. |
| `idempotency_key_stale` | 6 | 23 hours or more passed between lps taking the Idempotency-Key and sending it, usually because the computer slept. Nothing was sent. Run the command again. |
| `interrupted` | 6 | You stopped the command before the API answered. The request may still be billed, unless the hint says that lps could not connect to the API. |
| `internal_error` | 1 or 6 | Exit 1 is a fault in lps. Exit 6 is a fault in the API, so try again later. |
| `no_error_body` | 5 or 6 | The answer had no error code, so something other than the Sign API may have sent it. |
| `journal_error` | 1 | lps could not read, write or lock its Idempotency-Key file. Nothing was sent. If another lps is running, run the command again after it. If not, check `LPS_STATE_DIR`. |
| `unsupported_request`, `origin_not_allowed`, `method_not_allowed`, `unsupported_media_type`, `type_mismatch`, `invalid_photo_key`, `invalid_regions_header`, `invalid_form`, `invalid_copies` | 5 | lps should not cause these. Check `LPS_API_ORIGIN` and update lps. If it still happens, report it. |

An exit 6 code from `lps sign` or `lps copy` comes with exit 7 when the request may have been billed
and lps finds that the key belongs to a starter workspace. A rerun there can spend another starter
signature.

## Reporting a problem

Send `lps --version`, the command, the exit code, `error.code`, and the `requestId` from the
error. Never send the API key: lps prints it as `[redacted]` if it ever appears. Never send your
records key file or an unsealed trace record.
