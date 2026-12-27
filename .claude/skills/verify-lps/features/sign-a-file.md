# Sign a file

`lps sign` sends a file, writes the signed one beside it, and never charges twice for it without asking.

## Sub-features

- `sign`: a file is signed and written.
- `killed`: a run is killed while the API works, and the rerun is a free replay.
- `lost`: the answer is lost, and lps retries by itself with the same key.
- `used`: the free replay is spent, and lps asks.
- `starter`: a starter workspace is never sent the file again without asking.

## How to get to it (user POV)

- `lps sign FILE`, with `-o`, `--force`, `--new-key` or `--idempotency-key`.

## Driving it with verify

Preconditions: a new instance, and `verify photo cat`.

- **Killed, then run again.** `verify api next hold`, `verify start sign-1 -- sign CAT`, `verify arrived`,
  `verify kill sign-1` ends with exit 137. `verify lps sign-2 -- sign CAT` says that it reuses the key and exits 0. The
  ledger has 1 charge and 1 free replay.
- **Replay spent.** `verify lps sign-3 -- sign CAT --force` exits 7 with `idempotency_key_used`. Still 1 charge.
- **Lost answer.** `verify photo dog`, `verify api next lose`, `verify lps sign-4 -- sign "$VERIFY_DIR/work/dog.jpg"`
  retries after about 2 seconds and exits 0. The ledger has 1 more charge and 1 more free replay.
- **Starter.** In a new instance: `verify api workspace starter`, `verify photo cat`, `verify api next lose`.
  `verify lps starter-1 -- sign CAT` does not retry and exits 7. `verify lps starter-2 -- sign CAT` exits 7 and sends
  nothing. The ledger has 1 charge.

## Gotchas

- lps remembers for 24 hours that a key's workspace is approved. If you switch an instance to `starter` after a run, lps
  retries and the ledger shows 2 charges. That is the switch, not a bug. Switch right after `up`.
- Without `--force`, a second successful run stops at the output file and sends nothing.
