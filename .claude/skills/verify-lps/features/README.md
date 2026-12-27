# lps verification map

Read this first, then use the file of the feature you changed.

| Feature | File |
|---|---|
| Sign a file, and run it again after a failure | [`sign-a-file.md`](sign-a-file.md) |
| Make a marked copy for one person | [`make-a-marked-copy.md`](make-a-marked-copy.md) |
| Trace a picture to a copy | [`trace-a-picture.md`](trace-a-picture.md) |

## Before each recipe

- Start a new instance with `verify up`, and require `ok` from `verify doctor`.
- Make the photo with `verify photo cat`. `CAT` below is `"$VERIFY_DIR/work/cat.jpg"`.
- Never point these commands at the real API.

## Proof

- Keep the evidence file of every run, and the ledger.
- Compare the charges in the ledger with the ones you expect. An exit code alone proves nothing about money.
- If a step cannot run, report the command and what was missing. Do not report it as checked through another path.
