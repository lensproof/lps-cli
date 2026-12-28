# lps, the Lens Proof Sign CLI

`lps` adds Content Credentials to PDFs, photos, and videos with the Lens Proof Sign API, and
reads validation reports and usage. It also makes a marked copy of a photo for each person who
gets it, and says which copy a leaked picture came from. It is built for people at a shell and
for AI agents that run shell commands. It has no dependencies outside the Go standard library.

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

## Marked copies and tracing

```sh
lps records key new ~/records-key.pem      # once: make your records key, and back it up
export LPS_RECORDS_KEY=~/records-key.pem   # the path of the file, never the key itself
lps copy photo.jpg --for "Dana Lee"        # writes 2026-12-25_photo-copy-1a2b3c4d.jpg
lps copy photo.jpg --for "Sam Roe"         # another copy of the same photo, billed again
lps trace found.jpg                        # says which copy this picture came from
lps records list                           # the copies made here, and who each one is for
```

`lps copy` hides a mark in the photo and signs the copy. It writes the copy's trace record on this
computer first, and then the copy. Without its record, a copy can never be traced. Once a copy is
made, the same photo and label again sends nothing and exits `7`. Add `--new-copy` to make and pay
for another copy. [Marked copies](https://sign.lensproof.app/docs/copies) says what changes in the
photo.

`lps copy` also keeps the photo's file name, the signed copy's path and manifest ID, and the time,
beside who the copy is for. `lps trace` shows them, and says when no file is at that path any more.
A copy made by an earlier version of `lps` has no manifest ID, and one made by `lps` 0.2 or earlier
has none of these. They are sealed like the label. The copy's path is also in the small unsealed
file that stops a second charge. The first `lps copy` or `lps sign` that runs more than 30 days after
the last use of that file removes it. `lps records delete` does not.

The manifest ID names the Content Credentials of the signed copy, such as
`urn:c2pa:6f1f0c52-6a0e-4d0b-9a53-2f8d1a7f3b10`. The Mac app shows it as Manifest ID, and
`lps trace` as `Signed copy's manifest ID`. It belongs to the signed copy that `lps copy` made, not
to the picture you trace, which can hold another ID or none. `lps` reads it from the signed copy and
does not check the signature. When it cannot be read, the copy is made all the same.

`lps trace` compares a picture with those records. It has three answers:

| Answer | Exit | What it means |
| --- | --- | --- |
| matched | 0 | This copy's mark was found in the picture. That does not say who shared it, and it is not proof. |
| lead | 11 | Unconfirmed. Only the public mark was read, and anyone can forge that. It is not evidence against anyone. |
| none | 12 | No mark was found. The picture can still be one of your copies, because a mark can be lost. |

A none also says why. With `--json`, `reason` is one of these:

- `no_mark`: the picture looks like one of your photos, but no copy's mark could be read. `lps` names
  that photo. It is not a match. A larger or less cropped version of the picture may still have the
  mark.
- `no_lookalike`: none of the photos compared looks like the picture.
- `not_compared`: not everything was compared. Either none of the records could be compared with
  the picture, because each one that `lps` could open was made with another fingerprint model. Or
  more photos looked like the picture than the five `lps` compares. A photo kept with two pictures
  takes two of the five.

When the answer is not a match and photos that looked like the picture were left out, `lps` says how
many (`photosNotCompared` with `--json`).

A match says who the copy is for when its label is here and opens. When a label is here that `lps`
did not read, because it is sealed to another key or you gave no records key, the answer says so
(`labelNotOpened` with `--json`).

`lps trace found.jpg --report result.txt` also writes the answer to a small text file, to keep or
to hand to someone. The report names who the copy is for, so share it with care. It has the
picture's SHA-256, the file names of your photo, the signed copy and the picture, and the signed
copy's manifest ID, never their folders, the copy's name or a key. When the answer is none, it can
still name your photo. Only your user can read the file that `lps` writes, and `--force` replaces a
report that is already there.

### Copies made in the console or on another computer

`lps trace` can use a copy only when its record is here. `lps records import` reads record files
into the records folder:

```sh
lps records import "2026-12-26_harbour--Dana Reyes-trace.json"   # a record saved in the Sign console
lps records import records-export.json                           # from lps records export
```

It takes two kinds of file and tells them apart by what they hold, not by their name:

- **A trace record**, as the Sign console saves it and `lps records open` writes it. It is sealed to
  your records key, or kept unsealed with `--plain-record`. The copy's label is `--for <label>`, or
  else the person in a console file name. The file has no source photo, so `lps trace` shows who the
  copy is for, and no photo name, date or path. The file still holds its secrets unsealed, so keep it
  somewhere safe or delete it.
- **An export** from `lps records export`, with or without `--remote`. It needs the records key that
  its records were sealed to. Records and labels are kept as they are. `--for` and `--plain-record`
  do not apply to it.

It sends nothing, needs no API key and is not billed. It never changes the files you give it, and it
never reads a file named `.pem`. A copy that is here already stays as it is, and gets the label when
it has none. The label of a copy that is kept unsealed is unsealed too, also with a records key. A
file or a record that it cannot use is named and skipped, the rest are kept, and it exits `5`.
Running the same command again is safe.

A trace record can have the photo key of a photo here and another picture or fingerprint. It is then
kept beside it under another photo id, and `lps trace` compares both. `lps copy` does the same. A
photo of an export cannot move to another id, so it is skipped with its copies, with
`photo_key_conflict`. When an export holds a photo and none of its copies, the photo is kept and
import says so.

Import takes a records key that `lps records rotate` has replaced, because old exports open only with
it. It then says that what it keeps does not trace with the new key, and which rotate moves it.

After `lps records delete`, lps no longer knows which file the photo was, also when you import its
records again. To copy that file again, add `--photo-key-from` with a record of it, such as
`photo.json` in its folder under the records folder. Without it the copy gets a new photo key, and it
can be billed again. For 30 days after the last use, `lps copy` still knows that it made a copy of the
file for that person with the same `--ai-source` and `--ai-oversight`. It then stops and asks for
`--new-copy`.

Import records only from someone you trust. The sender decides who a copy is said to be for, and
someone with your public records key can seal a label for a copy that has none. Imported records are
compared in every later `lps trace` and can push your own out of the five that are compared.
`lps records save` also saves the sealed ones you imported.

What each command sends, and what is billed:

| Command | Sends | Billed |
| --- | --- | --- |
| `lps copy` | The photo, the photo's own key when one is kept here, and the AI values you pass. | One signature for each copy. |
| `lps trace` | The picture. For at most five photos that look like it, their small reference pictures. For each of those that matches, the photo's key and its copy names. | No. |
| `lps records save` | Your sealed records, one request for each copy (and a usage read for records sealed locally when `--org` is omitted). | No. |
| `lps records list`, `export` and `delete` with `--remote` | A request to list, or a photo id. | No. |
| `lps trace --remote` | The same as `lps trace`, and requests to list and read the saved records. | No. |
| `lps records import` | Nothing. | No. |
| Every other `lps records` action | Nothing. | No. |

- **The label stays here.** `--for` is never sent, and never put in a file name. The file name of
  the photo, and the path and manifest ID of the signed copy, are not sent either.
- **The records key file holds your private key.** That is `~/records-key.pem` above. `lps` reads
  it on this computer. It never sends, prints, or copies it, and it refuses a key file that other
  users can read. Lose the file and nobody can open your sealed records, Lens Proof included.
- **Records are sealed.** They are in `~/Library/Application Support/lps/records` on macOS and
  `~/.local/share/lps/records` on Linux. `LPS_RECORDS_DIR` names another folder. Back up this
  folder and the key file.
- **`--plain-record` keeps the record and the label unsealed**, for use without a records key.
  The photo's file name and the copy's path and manifest ID are unsealed with them. Only your user
  can read the files, but anyone who gets them can trace the photo's copies and see who each copy is
  for. `lps records save` and `lps records export` leave them out.

To save your records with Lens Proof as well, an organization admin first adds your public key and
turns storage on in the [developer console](https://sign.lensproof.app/developers). Only approved
organizations can turn it on. Add the key before the first copy of a photo. Then its records come
back sealed for your organization.

```sh
lps records save                           # saves the records here, still sealed; safe to repeat
lps records save --timeout 1h              # give a large save more time (add --org <id> to override)
lps trace found.jpg --remote               # also compares the saved records
```

`lps status` and `lps usage` show your organization id, and `lps records save` picks it up
automatically for records made before the key was added (pass `--org <id>` to override, or against
an older API). The developer console also shows the organization id under Saved records, in the
Sealing key card. Saving takes one request for each copy, and the API takes 300 a minute, so give
a large save a longer `--timeout`. When the API refuses one photo, `lps` names it and goes on with
the rest. It does the same, and sends nothing, for a photo whose records here have different pictures
or fingerprints, unless `lps` can tell that `lps copy` made them all on this computer.

### Changing the records key

`lps records rotate` seals every photo record and label on this computer to a new key, in place, and
moves the entries of unfinished copies in the state folder to it. It sends nothing. A label moves
with the file name and path kept beside it. The photo ids, the copy ids and your plain records stay
as they are.

```sh
lps records key new ~/records-key-new.pem  # make the new key, and back it up
export LPS_RECORDS_KEY=~/records-key-new.pem
lps records rotate --key-file ~/records-key.pem --to-key ~/records-key-new.pem
```

1. Copy the records folder and both key files to a safe place first. Update every `lps` that uses this
   folder to v0.2.2 or later: older versions do not wait for a rotation. v0.2.2 cannot rotate a label
   that has a file name and path beside it. It leaves that label on the old key and exits `5`.
2. If your organization uses the console's Sealing key, an admin replaces it there before you rotate.
   `lps records key answer` with `--key-file ~/records-key-new.pem` answers its check.
3. Point `LPS_RECORDS_KEY` at the new file everywhere you use `lps`, and then rotate. When a run
   ends and has left no record or label here on the old key, `lps copy` refuses that key before it sends
   anything (`records_key_replaced`). That is so after exit `0`, and also when all that the run left is
   sealed to a third key. If a run was stopped, run it again until it ends, before you rotate to one
   more key. An `lps` before v0.7.0 does not refuse it: the record of its copy goes to the old
   key, and the same rotate command, run again, moves it.
4. If you save records with Lens Proof, run `lps records save`. It can now save the photos that were
   refused with `sealing_key_changed`.

Each file is replaced only after its new form was written and opened again with the new key. If the run
stops, run the same command again and it goes on from there. Exit `0` means that every sealed photo
record and label in the folder opens with the new key.

Keep the old key file:

- **Photos already saved with Lens Proof stay sealed to the old key.** Saving them again does not replace
  them. `lps records list --remote` shows the key id of each one. `lps trace --remote` still works with
  the new key for the saved photos that are also on this computer. The others need the old key file.
- **Old exports and backups** open only with the old key.

To move a saved photo to the new key, delete it with `lps records delete <photoId> --remote` and save it
again. That delete also removes copies that were made on another computer, and `lps` can save them again
only when their records are here. So first check that each copy id it names is in `lps records list` here.
`lps records import` reads in records from the other computer.

A new key does not undo a leak. Someone who had the old key file and your old records can still read what
was in them. That includes the photos' own keys, which do not change.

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
  billed. Starter workspaces ignore the key and bill every request, so there the CLI retries
  only a request that cannot have been billed, and before it resends a key that may already be
  billed it asks `/v1/usage` which kind of workspace this is. If usage cannot answer, it sends
  nothing (exit `6`). Your own `--idempotency-key` gets the same check before every send and is
  refused for a starter workspace. lps saves it when it sends it, so a later run knows of that
  signature. A key that lps had not seen can be older than lps knows, so a later run without the flag
  exits `7` and names it, and does not send it by itself. When the API does not count the request, the
  file's key stays as it was. An "approved" answer is remembered for 24 hours per API origin and
  key ID, so a batch makes about one usage call; a starter answer is never remembered. The marker
  lives in the state folder, so without a writable one every caller-key send asks usage, which allows
  30 reads a minute.
- **The saved keys are in the state folder.** It is `~/Library/Application Support/lps/state` on
  macOS and `$XDG_STATE_HOME/lps` or `~/.local/state/lps` on Linux, and `LPS_STATE_DIR` names
  another one. Do not empty it while an answer is lost: without the key, a rerun is billed again.
  Before v0.7.0 it was in the cache folder, which cleaner apps empty. The first run after the update
  moves the keys, and sends nothing if it cannot. An earlier `lps` does not find them there, so do
  not go back to one while an answer is lost. If a CI job or a container keeps only the cache
  folder between runs, set `LPS_STATE_DIR` to a folder that it keeps, and move the old files there
  before you update.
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
  and moved into place. The input is never overwritten. `lps sign` replaces an existing output
  only with `--force`, and `lps copy` never replaces one.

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
- Exit `6` means "run the same command again later". When the hint says to leave out `--new-key` or
  `--new-copy`, do so: with it, the rerun is a new, billed request. Exit `7` means signing or copying the file
  again would be billed, so ask the person before you pass `--new-key` or `--new-copy`.
- Exit `11` is an unconfirmed lead from `lps trace`, and `12` means it found no mark. Neither is a
  match. Report a match as "this copy", never as "this person leaked it".
- A validation report with no failure codes says nothing about whether the content is true.
  Report the codes. Do not summarize them as "verified".
- Never ask a person to paste the API key into a chat. Ask them to set the variable, or use a
  secret manager such as `op run`.
- Never open, print, move, or commit the records key file. The person runs the commands that make
  it or use it, `lps records rotate` included.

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
