# User flows as statecharts

Each folder holds one flow: `chart.mmd` (Mermaid), `chart.svg` (the picture) and `report.md` (the rules that were
checked). They are made from the `.tla` file, `chart.cfg` and `view.mjs` (the words) beside them. To draw one again, give
those three to the pstack `/statechart` skill.

These models are for reading: one run at a time, in the user's words. The models in `../models` check the code.

| Flow | What it leaves out |
|---|---|
| `sign-a-file` | `--idempotency-key`, two runs at once, a damaged journal |
| `make-a-marked-copy` | `--photo-key-from`, `--plain-record`, two runs at once |
| `move-to-a-new-key` | plain records, copies made with the old key after the move |
| `trace-a-picture` | which photos are compared, `--remote`, a wrong records key |

No chart hides an arrow. Each `report.md` says how many steps stay inside one state.
