# Make a marked copy

`lps copy FILE --for PERSON` makes a copy that can be traced to that person, and keeps the record that this needs.

## Sub-features

- `copy`: the copy and its trace record are written.
- `again`: the same copy is not made twice.
- `killed`: a killed run and its rerun are one charge.

## How to get to it (user POV)

- `lps copy FILE --for PERSON`, with `--new-copy`.
- `lps records list` shows what is kept.

## Driving it with verify

Preconditions: a new instance, and `verify photo cat`.

- **Make one.** `verify lps copy-1 -- copy CAT --for Dana` exits 0. `verify lps list-1 -- records list` shows one copy
  with the label Dana. The ledger has 1 charge.
- **Ask again.** `verify lps copy-2 -- copy CAT --for Dana` exits 7, says that the copy exists, and sends nothing.
- **Killed.** `verify api next hold`, `verify start copy-3 -- copy CAT --for Eli`, `verify arrived`,
  `verify kill copy-3`. Then `verify lps copy-4 -- copy CAT --for Eli` exits 0. The ledger has 1 more charge and 1 free
  replay, and `records list` shows Eli once.

## Gotchas

- The stand-in writes the copy's name into a JPEG comment. A real mark is in the picture itself.
- The record is sealed under a local id, because the stand-in knows no organization. lps says so.
