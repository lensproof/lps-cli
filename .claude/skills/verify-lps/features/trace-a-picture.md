# Trace a picture

`lps trace FILE` says which kept copy a picture came from.

## Sub-features

- `matched`: a marked copy is traced to its person, with exit 0.
- `none`: a picture without a mark matches no copy, with exit 12.

## How to get to it (user POV)

- `lps trace FILE`, with `--report`.

## Driving it with verify

Preconditions: a new instance, `verify photo cat`, and `verify lps copy-1 -- copy CAT --for Dana`.

- **Matched.** `verify lps trace-1 -- trace "$VERIFY_DIR"/work/*_cat-copy-*.jpg` exits 0 and prints `For: Dana`.
- **None.** `verify lps trace-2 -- trace CAT` exits 12 and names no person.
- **Not billed.** `verify ledger` shows the same charges as before the traces.

## Gotchas

- The stand-in finds that every picture looks like the first kept photo. It says nothing about how well pictures compare.
- A lead (exit 11) cannot be made here. `internal/cli/trace_test.go` covers it.
