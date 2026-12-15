package cli

var rootHelp = `lps adds Content Credentials to PDFs, photos, and videos with the Lens Proof Sign API.

Usage:
  lps sign <file> [-o <path>] [flags]   Sign one file and write the signed copy.
  lps validate <file> [flags]           Get the validation report for one file.
  lps usage [flags]                     Show where the organization stands against its limits.
  lps formats [flags]                   List the accepted file types and size limits.
  lps login [--with-key]                Save your API key in the OS keychain.
  lps status [flags]                    Show which key is in use and check that it works.
  lps logout                            Remove the saved key.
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
                            At a terminal, sign prints the output path only in its summary.
  LPS_OUTPUT_DIR            Folder for signed copies when -o is not given. It must exist.
                            Default: next to the input.
  LPS_STATE_DIR             Where pending Idempotency-Keys are kept. Must be an absolute path.
                            Default: the user cache folder.

Exit codes:
` + exitCodesText() + ``

const signHelp = `Usage: lps sign <file> [flags]

Sends one file to POST /v1/sign and writes the signed copy. The file's contents decide its
type. Type, size, and the output path are checked before anything is sent, so a request the
API would refuse for those reasons is never sent.

Each file gets one Idempotency-Key, kept on disk for 23 hours from the first send. Running
the same command again after a lost answer, a crash, or a timeout sends the same key, so an
approved organization's billed signature is replayed free. A starter workspace bills every
request, so the CLI does not retry there. Signing a file again after its key's window, or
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

Reads GET /v1/usage: the organization's limits, what it has used, starter signatures left,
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
(LENS_PROOF_SIGN_API_KEY or the keychain), and checks it with the free GET /v1/usage.
Exit 0 means the key works. Exit 3 means there is no usable key.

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
