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
- Idempotency-Keys, one small JSON file per file signed or copy made, in
  `~/Library/Application Support/lps/state` on macOS and `$XDG_STATE_HOME/lps` or
  `~/.local/state/lps` on Linux (`LPS_STATE_DIR` overrides it, and must be an absolute path). A
  backup of your home folder can include them. Before v0.7.0 they were in the user cache folder,
  and the first `lps sign`, `lps copy` or `lps records rotate` after the update moves them. It
  leaves the hidden `.entry-` files described below in the cache folder. A folder the CLI creates is mode
  0700, and each file is 0600. An existing folder that group or others can write is refused; one
  that others can only read keeps its permissions, so they can list the file names but not read
  the files. A signed file's entry is named by the SHA-256 of the API origin and the input. A
  copy's entry is named by the SHA-256 of the origin and the photo, and a random part, so
  someone who has the exact photo can see that copies of it were made. An entry holds the
  Idempotency-Key, when it was sent, whether it was delivered, the copy's id and the output
  path, unsealed. A copy's entry also lists the Idempotency-Keys of the other copies of that
  photo that were sent before it, whoever they are for. After `--new-copy` it can still hold the
  key, times, copy's id and output path of a copy that it replaced. A signed file's entry can hold the
  same of an earlier signature after `--new-key` or `--idempotency-key`, and the keys before those with
  the time of their first send. A copy's path holds the photo's file
  name unless you chose another with `--output`, so do not put who the copy is for in that
  path if it matters to you. Which copy the entry is for, and so who it is for, is sealed to
  your records key. With `--plain-record` it is a SHA-256 instead, which someone who has the
  photo and can read the file can check a guess against. An entry that an lps before v0.5.0
  left has such a hash as its name, until the same `lps copy` runs again or it is removed.
  The empty file `copies.lock` keeps two runs apart. A write that is cut off can leave such
  an entry behind as a hidden `.entry-` file, which nothing removes.
- One marker per API origin and key, named by the SHA-256 of the origin and the key's public
  ID (never the secret), saying usage answered "approved" and when. It lets a batch skip
  repeated usage calls and counts for 24 hours.
- Entries and markers, readable or not, are removed by the first `lps sign` or `lps copy` that runs
  more than 30 days after their last use while no other run is writing an entry. Nothing removes
  them when lps does not run, and `lps records delete` does not touch them.
- Trace records of the marked copies, until you delete them, in the lps folder of your user data
  folder (`LPS_RECORDS_DIR` overrides it). A record holds a small picture of the photo, its
  fingerprint, and the secret key and name that trace its copies. Beside each record are who the
  copy is for, the photo's file name, the copy's absolute path, its manifest ID and the time. All
  of it is sealed to your records key. With `--plain-record` none of it is sealed, and the files
  are readable by your user only. The folder's `index` and `locks` have the SHA-256 of each photo
  as a name, unsealed, so someone who has a photo can see that it has records here.
- One file for each records key that `lps records rotate` replaced, in the records folder's `replaced`
  folder. Its name is the id of the old key and it holds the id of the new one, unsealed. A key id is
  a hash of the public key and opens nothing. Rotating back to a key removes its file.
  `lps records delete` does not.
- Your records key, a private key in the file that you named in `lps records key new`. It is not
  encrypted. lps writes it with mode 0600, never sends it and never replaces it. Anyone who has it
  can open your sealed records.
- A signed copy keeps the input's permission bits, minus what your umask removes.
- The files you ask for, such as a report from `lps trace --report` or an export of the records.
  A report is not sealed and names who the copy is for.
- A file named `.tmp-` and some digits, when lps was killed while it was writing. It can be in the
  records folder or a folder inside it, or in the folder of the file that `lps records open`,
  `seal`, `export` or `key new` was writing. It can hold an unsealed record or a private key, and
  only your user can read it. You can delete it. A killed `lps sign`, `lps copy` or
  `lps trace --report` can leave a `.lps-` file ending in `.tmp` beside its output, which you can
  delete too.
- Nothing else. The CLI sends no telemetry and checks for no updates.

## Records you import

Import records only from someone you trust. `lps records import` checks that a record is well
formed and, when it is sealed, that it opens with your records key. It cannot know who made it.

- The sender decides who a copy is said to be for. With a wrong name on a copy of your own, and its
  records gone from here, `lps copy` can miss that the copy was made and bill it again.
- The photo name, the time, the path and the manifest ID beside a label come from the sender too.
  `lps trace` shows them, and looks whether there is a file at that path. It does not open it.
- Someone who has your public records key can seal a label for a copy that has none.
- Imported records are compared in every later `lps trace`, and can push your own out of the five
  that are compared.
- `lps records save` also saves the sealed records that you imported.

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
