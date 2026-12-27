export const title = "Making a marked copy for one person";
const names = { ready: "No copy yet", sending: "Making the copy", made: "Copy made, record not kept yet", recorded: "Record kept, file not written yet", written: "File written, not noted yet", stopped: "Stopped, may be billed", ask: "Asks before another copy", done: "Copy saved and traceable" };
export const state = (v) => names[v.phase];
export const group = (v) => ["ready", "done"].includes(v.phase) ? "Settled" : ["stopped", "ask"].includes(v.phase) ? "Needs you" : "Running";
export const colors = { Settled: "teal", Running: "blue", "Needs you": "yellow" };
export const step = (a, from) => ({
  YouAsk: "you run lps copy --for Dana", ApiRefuses: from.sent ? "no copy arrives, or the run is killed" : "the API refuses, nothing is billed",
  ApiSaysKeyUsed: "the free replay is already used", AnswerArrives: "the marked photo arrives", AnswerLost: "no copy arrives, or the run is killed",
  KeepRecord: "its trace record is kept", WriteFile: "the file is written", NoteDelivered: "lps notes it is delivered",
  StoppedOnTheWay: "the disk fails, or the run is killed", ADayPasses: "a day passes",
  YouRerun: from.old || from.ws === "starter" ? "you run it again [a day later, or a starter workspace]" : "you run it again, same key [approved, same day]",
  YouAskAgain: "you ask for the same copy again", YouSayNewCopy: "you add --new-copy", Finished: "nothing more" })[a];
