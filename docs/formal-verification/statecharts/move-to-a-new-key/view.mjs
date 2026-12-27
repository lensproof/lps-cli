export const title = "Moving your records to a new key";
const names = { idle: "Everything on the old key", waiting: "Waiting for another lps run", busy: "Gave up waiting, nothing changed", records: "Moving records", copies: "Moving unfinished copies", partly: "Stopped part way, every file still opens", skipped: "Moved, except files that do not open", done: "Everything on the new key" };
export const state = (v) => names[v.phase];
export const group = (v) => ["idle", "done"].includes(v.phase) ? "Settled" : ["busy", "partly", "skipped"].includes(v.phase) ? "Needs you" : "Running";
export const colors = { Settled: "teal", Running: "blue", "Needs you": "yellow" };
export const step = (a, from) => ({
  YouRotate: from.otherRun ? "you run rotate [another run is using the records]" : "you run rotate",
  OtherRunEnds: "the other run ends", TimeRunsOut: "the time limit runs out", SealOne: "one file moves", AllTried: "every record has been tried",
  StoppedOnTheWay: "the disk fails, or the run is stopped", MoveCopies: from.bad.length ? "copies move [a file did not open]" : "copies move [every file opened]", Finished: "nothing more" })[a];
