export const title = "Signing a file when the answer is lost";
const names = { ready: "Not signed", sending: "Signing", retrying: "Answer lost, about to retry", unsure: "Stopped, may be billed", ask: "Asks before signing again", done: "Signed" };
export const state = (v) => (v.charges > 1 + v.yeses ? "Billed twice" : names[v.phase]);
export const group = (v) => (v.charges > 1 + v.yeses ? "Wrong" : v.phase === "done" || v.phase === "ready" ? "Settled" : v.phase === "sending" || v.phase === "retrying" ? "Running" : "Needs you");
export const colors = { Settled: "teal", Running: "blue", "Needs you": "yellow", Wrong: "pink" };
export const step = (a, from) => ({
  YouSign: "you run lps sign", ApiRefuses: from.exposed ? "the API refuses this try" : "the API refuses, nothing is billed",
  ApiSaysKeyUsed: "the free replay is already used", AnswerArrives: "the signed file arrives", AnswerLost: "the answer is lost",
  RetryByItself: from.old ? "lps retries with the same key [a day later]" : "lps retries with the same key [approved, same day]", RunEnds: "retries end, or the run is stopped",
  ADayPasses: "a day passes", YouRerun: from.old || from.ws === "starter" ? "you run it again [a day later, or a starter workspace]" : "you run it again, same key [approved, same day]",
  YouSayNewKey: "you add --new-key", Finished: "nothing more" })[a];
