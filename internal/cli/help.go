package cli

var rootHelp = `lps adds Content Credentials to PDFs, photos, and videos with the Lens Proof Sign API.
It also makes marked copies of a photo, and says which copy a picture came from.

Usage:
  lps sign <file> [-o <path>] [flags]   Sign one file and write the signed copy.
  lps copy <photo> --for <label>        Make one marked copy of a photo for one recipient.
                                        Billed as one signature.
  lps trace <picture>                   Say which copy a picture came from. Not billed. Exit 0
                                        matched, 11 lead, 12 none.
  lps validate <file> [flags]           Get the validation report for one file.
  lps usage [flags]                     Show where the organization stands against its limits.
  lps formats [flags]                   List the accepted file types and size limits.
  lps login [--with-key]                Save your API key in the OS keychain.
  lps status [flags]                    Show which key is in use and check that it works.
  lps logout                            Remove the saved key.
  lps records <action>                  Manage the records key file and your trace records,
                                        here and saved with Lens Proof.
  lps help <command>                    Show help for one command.
  lps help agents                       Print the guide for coding agents (SKILL.md).
  lps help troubleshooting              What each error means and what to do.
  lps --version

Every command takes --json and --timeout. --json prints one JSON object on stdout and
nothing on stderr; progress and caveats go in its "notices" field. --timeout (default 5m)
is the most time a command spends, retries included. lps help, lps <command> --help, and
lps help agents print text, even with --json. lps --version --json prints one JSON object.

Environment:
  LENS_PROOF_SIGN_API_KEY   Your API key, lps_live_... Wins over a key saved by lps login.
                            Create one at https://sign.lensproof.app/developers. Keep it in a
                            secret manager. The CLI never takes a key as a flag and never prints it.
  LPS_API_ORIGIN            Another API origin: https, or http to localhost for testing.
                            Default https://sign-api.lensproof.app.
  NO_COLOR                  Set to turn color off. Color and the progress line appear only at a
                            terminal, never with --json, in a pipe, with TERM=dumb, or in CI.
                            At a terminal, sign and copy print the output path only in their
                            summary.
  LPS_OUTPUT_DIR            Folder for what lps sign and lps copy write when -o is not given. It
                            must exist. Default: next to the input.
  LPS_RECORDS_KEY           Path of your records key file, for lps copy, lps trace and
                            lps records. Never the key itself. The file holds a private key. lps
                            reads it on this computer and never sends or prints it.
  LPS_RECORDS_DIR           Where trace records are kept. Must be an absolute path. Default:
                            ~/Library/Application Support/lps/records on macOS, and
                            $XDG_DATA_HOME/lps/records or ~/.local/share/lps/records on Linux.
  LPS_STATE_DIR             Where pending Idempotency-Keys are kept. Must be an absolute path.
                            Default: ~/Library/Application Support/lps/state on macOS, and
                            $XDG_STATE_HOME/lps or ~/.local/state/lps on Linux.

Exit codes:
` + exitCodesText() + ``

const copyHelp = `Usage: lps copy <photo> --for <label> [flags]

Make one marked copy of a JPEG or PNG photo, up to 10 MB, for one recipient. The mark is
hidden in the picture, so that lps trace can say which copy a leaked picture came from. A mark
can be lost, so no copy is sure to be traced. Each copy counts as one signature and is billed
like one.

It sends the photo to POST /v1/copies, and the photo's own key when one is kept here. It never
sends the label, the file name, the copy's path or manifest ID, or your records key.

The trace record is written first, and then the copy. The record is a secret, and without it
the copy can never be traced. It is sealed to your records key, a file that holds a private key
and stays on this computer. Make one with lps records key new <file>, and back it up.

With the label, lps keeps the photo's file name, the signed copy's absolute path and manifest
ID, and the time, sealed like the label, so that lps trace can show them. A copy made by an
earlier version of lps has no manifest ID, and one made by lps 0.2 or earlier has none of these.
The path is also in a small unsealed file in the state folder, which stops a second charge. The
first lps copy or lps sign that runs more than 30 days after the last use of that file removes it.

The manifest ID names the Content Credentials of the signed copy. The Mac app shows it as
Manifest ID. lps reads it from the signed copy that it was given, and does not check the
signature. When it cannot be read, the copy is made all the same, with no ID.

Flags:
  --for <label>            Who the copy is for. Required. It stays on this computer, sealed
                           to your records key, and is never sent or put in a file name.
  -o, --output <path>      Where to write the copy, or a folder. Default: next to the photo,
                           or in LPS_OUTPUT_DIR, as YYYY-MM-DD_<name>-copy-<id>.<ext>, with
                           the first 8 characters of the copy id. No file is ever replaced.
  --key-file <file>        Your records key file. Default: the path in LPS_RECORDS_KEY.
  --plain-record           Keep the record, the label, the file name, the path, the manifest ID
                           and the time unsealed, in files only you can read. Anyone who reads
                           them can trace the photo's copies and see who each is for. lps
                           records save and export leave them out.
  --new-copy               Make another copy for a label that already has one. Billed.
  --photo-key-from <file>  Use the photo key of this record, for a photo whose file changed.
                           Never use it for a different photo.
  --ai-source <value>      trained_algorithmic_media or composite_with_trained_algorithmic_media.
  --ai-oversight <value>   fully_autonomous, prompt_guided, or human_validated. Needs --ai-source.
  --json                   Print one JSON object on stdout. "output" is the copy, "photoId" and
                           "copyId" name it, "manifestId" is its manifest ID when one could be
                           read, and "record" says how the record is kept: "sealed" for your
                           organization, "local" (sealed; lps records save seals it for your
                           organization), or "plain".
  --timeout <duration>     Most time to spend, retries included. Default 5m.

The same photo and label twice is a rerun. After a lost answer it sends the same Idempotency-Key
for 23 hours, so an approved organization is not billed twice. After a copy was made it sends
nothing and exits 7. A starter workspace bills every request, so there a rerun that could be
billed exits 7 too, until you add --new-copy.
`

const traceHelp = `Usage: lps trace <picture> [flags]

Say which of your marked copies a JPEG or PNG picture came from, up to 10 MB, such as a photo
found on a web page or a screenshot of one. It compares the picture with the trace records on
this computer, and with --remote also with those saved with Lens Proof. None of it counts as a
signature, and none of it is billed.

It sends the picture to get its fingerprint. When photos of yours look like it, it sends the
picture again with the small reference pictures of at most five of them. When one of those
matches, it sends that photo's key and copy names too. Until a mark matches, it goes on to
the next of the five. Labels, file names, paths, manifest IDs and your records key are never
sent. For a copy made in the Sign console or on another computer, lps records import reads its
record file first.

  matched    A copy's mark was found. It says which copy, not who shared it, and it is not proof.
  lead       Unconfirmed. Only the public mark was read, which anyone can forge. It is not
             evidence against anyone.
  none       No mark was found. The picture can still be one of your copies. The answer says
             why. The picture looks like one of your photos and no mark could be read, or none
             of the photos compared looks like it, or not everything was compared. Either no
             record could be, or more photos looked like it than the five lps compares. A photo
             kept with two pictures takes two of the five.

The answer shows who the copy is for when this computer has its label, and the copy's name
when it does not. The name is part of the trace record, so keep it private.

With the label it shows what lps copy kept: the photo's file name (Photo), the day of the copy
on this computer's clock (Made), the signed copy's path (Signed copy), with "(not there now)"
when no file is there, and that copy's manifest ID (Signed copy's manifest ID). lps only looks
for a file at the path, and never opens it. A copy made by an earlier version of lps has no
manifest ID, and one made by lps 0.2 or earlier has none of these. Neither has a copy known
only from --remote.

The manifest ID is that of the signed copy lps copy made. It is not read from the picture you
trace, which can hold another ID or none. lps does not check the signature.

Flags:
  --remote              Also compare the records saved with Lens Proof, such as those of
                        copies made on another computer. Needs your records key. A copy that
                        is both here and saved is counted once, with the label kept here.
  --key-file <file>     Your records key file. Default: the path in LPS_RECORDS_KEY. Without
                        it, only unsealed records are compared.
  --report <path>       Also write the answer to a small text file, to keep or to hand on. It
                        names who the copy is for, so share it with care. It has the file
                        names of your photo, the signed copy and the picture, and the signed
                        copy's manifest ID, never their folders or the copy's name. A none can
                        name your photo too. A trace that fails writes nothing.
  --force               Replace the report file if it exists. The picture is never replaced.
  --json                Print one JSON object on stdout. "verdict" is matched, lead or none.
                        "photoId", "copyId" and "label" say which copy. Its name is in "name"
                        for a match and "unconfirmedName" for a lead. "photoName",
                        "madeAt", "copyPath", "copyPathFound" and "manifestId", which is the
                        signed copy's, are there when lps copy kept them. A none has
                        "reason": no_mark, no_lookalike or not_compared. With no_mark,
                        "photoId" says which photo looks like the picture, and "photoName"
                        is there when lps copy kept it. That photo is not a match, so read
                        "verdict". "photosNotCompared" is there when more photos looked like
                        the picture than lps compares and the answer is not a match.
                        "copiesChecked", "recordsNotOpened" and "recordsSkippedForModel" say
                        how much was compared. With --report, "reportPath" is the file
                        written.
  --timeout <duration>  Most time to spend, retries included. Default 5m.

Exit codes: 0 matched, 11 lead, 12 none. The others are in lps help.
`

const signHelp = `Usage: lps sign <file> [flags]

Sends one file to POST /v1/sign and writes the signed copy. The file's contents decide its
type. Type, size, and the output path are checked before anything is sent, so a request the
API would refuse for those reasons is never sent.

Each file gets one Idempotency-Key, kept on disk for 23 hours from the first send. Running
the same command again after a lost answer, a crash, or a timeout sends the same key, so an
approved organization's billed signature is replayed free. A starter workspace bills every
request, so there the CLI retries only what cannot have been billed. Signing a file again after its key's window, or
after a starter signature was delivered, exits 7 until you add --new-key. The API accepts
no title, author, or other metadata, so the CLI has no flags for them.

Flags:
  -o, --output <path>       Where to write the signed file. A folder keeps the default name.
                            Default: YYYY-MM-DD_<name>-signed.<ext> in LPS_OUTPUT_DIR if
                            set, otherwise next to the input.
  --force                   Replace the output if it exists. The input is never replaced.
  --dry-run                 Check the file and the output path, then stop. Needs no key.
  --ai-source <value>       trained_algorithmic_media or composite_with_trained_algorithmic_media.
  --ai-oversight <value>    fully_autonomous, prompt_guided, or human_validated. Needs --ai-source.
  --idempotency-key <key>   Use your own key, such as a job id, instead of the CLI's. lps asks
                            /v1/usage first, and refuses it for a starter workspace, which
                            ignores the key and bills every request.
  --new-key                 Sign again with a new key. This is a new signature and is billed.
  --json                    Print one JSON object on stdout.
  --timeout <duration>      Most time to spend, retries included. Default 5m.

stdout is the output path (when stdout or stderr is not a terminal), or the JSON object.
Progress and messages go to stderr.
`

const validateHelp = `Usage: lps validate <file> [flags]

Sends one file to POST /v1/validate and prints the status codes from its Content Credentials
report. Validation never signs and never counts against signing limits. A report with no
failure codes is not a statement that the content is true, and a report with failure codes
(for example a test certificate that is not on the trust list) still exits 0 unless you ask
otherwise.

Flags:
  --report <path>       Write the full crJSON report to a file.
  --force               Replace the report file if it exists.
  --fail-on-failure     Exit 10 when any manifest has a failure code.
  --full                Add the full crJSON report under "report" in --json output. It is large.
  --json                Print one JSON object on stdout: the codes for each manifest.
  --timeout <duration>  Most time to spend, retries included. Default 5m.
`

const usageHelp = `Usage: lps usage [flags]

Reads GET /v1/usage: the organization id, limits, what it has used, starter signatures left,
holds, and warnings. Reading usage spends nothing.

Flags:
  --json                Print one JSON object on stdout, with the API's answer under "usage".
  --timeout <duration>  Most time to spend, retries included. Default 5m.
`

const formatsHelp = `Usage: lps formats [flags]

Lists the file types Lens Proof Sign accepts, with the size limit for signing and for
validation. Works offline.

Flags:
  --json   Print one JSON object on stdout.
`

const loginHelp = `Usage: lps login [--with-key] [flags]

Saves your API key in the OS keychain (macOS keychain, or the Secret Service keyring on
Linux) for the API origin in use, after checking it with the free GET /v1/usage. Running
it again replaces the saved key. lps never writes a key to a plain file.

  lps login                    Paste the key at a hidden prompt. Needs a terminal.
  op read <ref> | lps login --with-key
                               Read the key from stdin, from a secret manager on a
                               workstation with a keychain. In CI, set
                               LENS_PROOF_SIGN_API_KEY instead.

Without a terminal and without --with-key, lps login refuses: an agent asks the person to
run it. The key is never an argument. If LENS_PROOF_SIGN_API_KEY is set, it wins over the
saved key until you unset it.

Create a key in the developer console: https://sign.lensproof.app/developers

Flags:
  --with-key       Read the key from stdin instead of a prompt.
  --json           Print one JSON object on stdout.
  --timeout <d>    Most time the check may take. Default 5m.
`

const statusHelp = `Usage: lps status [flags]

Shows the API origin, which key is in use (its public start only), where it came from
(LENS_PROOF_SIGN_API_KEY or the keychain), the organization id, and checks the key with the
free GET /v1/usage. Exit 0 means the key works. Exit 3 means there is no usable key.

Flags:
  --json           Print one JSON object on stdout.
  --timeout <d>    Most time the check may take. Default 5m.
`

const logoutHelp = `Usage: lps logout [flags]

Removes the key that lps login saved for the API origin in use. Running it when nothing is
saved is not an error. The key keeps working until it is revoked in the developer console,
https://sign.lensproof.app/developers. LENS_PROOF_SIGN_API_KEY, if set, still applies.

Flags:
  --json           Print one JSON object on stdout.
`

const recordsHelp = `Usage: lps records <action> [flags]

A trace record is what it takes to trace one marked copy. These actions work on the records
key file and on the records kept on this computer. Only save and --remote send anything: the
sealed records, or a photo id, and never a label, a file name, a path or a plain record.
Nothing here is billed.
None prints a photo key, a private key, or a copy's name.

  lps records key new <file>                             Make a key pair. Writes the private key
                                                         to a new file and prints the public key
                                                         for the developer console.
  lps records key answer <orgId> <keyId> <challenge>     Answer the console's key check.
  lps records seal <file> -o <new file>                  Seal a trace record, or seal a sealed one
                                                         again, for --org.
  lps records open <file> -o <new file>                  Open one sealed record into a trace
                                                         record. The result is a secret.
  lps records list                                       List the copies on this computer.
                                                         --remote lists the saved photos.
  lps records import <file>...                           Read record files into the records here, to
                                                         trace copies made in the Sign console or on
                                                         another computer.
  lps records save --org <orgId> --key-file <file>       Save the records here with Lens Proof.
                                                         Safe to run again.
  lps records export -o <new file>                       Write every sealed record and label to
                                                         one file, each label with the file name
                                                         and path kept beside it. Plain records
                                                         are left out. --remote writes the saved
                                                         records.
  lps records delete <photoId>                           Delete one photo's records on this
                                                         computer. --remote deletes the saved
                                                         ones instead. Asks first. The copies'
                                                         paths stay in the state folder for a
                                                         time: see lps help copy.
  lps records rotate --to-key <new key file>             Seal the records here again, from your
                                                         old key to a new one. Safe to run again.

The key file holds your private key. It is never sent. Lose it and nobody can open your sealed
records, Lens Proof included, so back it up. No key file is ever replaced.

import takes a trace record, as the console saves it and lps records open writes it, or a file of
lps records export, and it tells them apart by what they hold. It sends nothing, needs no API key,
and nothing is billed. It never changes or deletes a file, and it never reads a file named .pem.
A trace record is sealed to your records key, or kept unsealed with --plain-record. An export needs
your records key, and takes neither --for nor --plain-record. A copy that is here already stays as
it is, and gets the label when it has none. The label of a copy that is kept unsealed is unsealed
too, also with a records key. What import cannot use it names and skips, keeps the rest, and exits
5. A trace record file still holds its secrets unsealed, so keep it safe or delete it.

A trace record can have the photo key of a photo here and another picture or fingerprint. It is
then kept beside it under another photo id, and lps trace compares both. lps copy does the same.
A photo of an export cannot move to another id, so it is skipped with its copies, with
photo_key_conflict.

Import records only from someone you trust. The sender decides who a copy is said to be for, and
someone with your public records key can seal a label for a copy that has none. Imported records
are compared in every later trace and can push your own out of the five that are compared. lps
records save also saves the sealed ones you imported.

rotate sends nothing. It replaces each sealed photo record and label here, one at a time, and only
once the new file opens with the new key. It exits 0 only when all of them do. A label moves with
the file name and path kept beside it. Photos already saved with Lens Proof stay on the old key,
so keep the old key file.

Saving needs your organization to have storage turned on in the developer console. A record
sealed with the organization id "local", or one that begins "local-", is sealed again for your
organization as it is saved, so it gets another photo id there, which save prints. The record
here does not change. Without --org, save reads the organization id from GET /v1/usage; pass --org
to override it or when talking to an older server. When the API refuses one photo, save names it,
goes on with the rest, and exits 5. It does the same, and sends nothing, for a photo whose records
here have different pictures or fingerprints, unless lps can tell that lps copy made them all on
this computer. Each copy is one request and the API takes 300 a minute, so give a large save more
time, such as --timeout 1h.

Flags:
  --key-file <file>     The records key file. Default: the path in LPS_RECORDS_KEY. key answer,
                        seal and open need it, save for "local" records, and import unless
                        --plain-record. list uses it to show who each copy is for. For rotate:
                        the old key file.
  --to-key <file>       For rotate: the new key file.
  -o, --output <file>   A new file for seal, open and export.
  --org <id>            Your organization id. For save: overrides the id from GET /v1/usage
                        for "local" records (and is needed against an older server). For seal:
                        the id to seal for. Default "local", which opens and traces the same.
  --remote              For list, export and delete: work on the records saved with Lens Proof.
  --key-id <id>         For seal: refuse unless the key file has this key id.
  --yes                 For delete: do not ask. Needed with --json, or when there is no terminal.
  --for <label>         For import: who the copies are for, for every trace record in the command.
                        Default: the person in the file name, as the console writes it. It stays on
                        this computer.
  --plain-record        For import: keep trace records and labels unsealed, as lps copy
                        --plain-record does.
  --json                Print one JSON object on stdout. For save, "photos" lists what is saved,
                        "skipped" the photos the API refused, each with its "code", and
                        "plainLeftOut" counts the plain records that stayed here. For rotate,
                        "skipped" lists what it could not seal again, and it then exits 5, and
                        "copiesMoved" counts the copies in the state folder it moved. For
                        import, "copies" lists each copy with its "photoId", "copyId", "label" and
                        "file", "copiesKept", "alreadyHere" and "labelsKept" count them, and
                        "skipped" names each file it could not use, with its "code". It
                        lists at most 100 things, and "skippedCount" counts them all.
                        "photosWithoutCopies" counts the photos of an export that were
                        left out because they have no marked copies to trace, and
                        "photosKeptWithoutCopies" those kept from a file that held none
                        of their copies.
  --timeout <duration>  Most time to spend, retries included. Default 5m.
`
