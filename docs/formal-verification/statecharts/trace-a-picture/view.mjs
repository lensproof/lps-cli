export const title = "Tracing a leaked picture";
const names = { start: "You have a picture", nothing: "No records to compare, picture not sent", fingerprint: "Finding look-alikes", compare: "Comparing with your closest photos", marks: "Reading the hidden mark", later: "Try again later, not billed", none: "None", lead: "Lead, unconfirmed", matched: "Matched" };
export const state = (v) => names[v.phase];
export const group = (v) => ["none", "lead", "matched"].includes(v.phase) ? "Answer" : ["later", "nothing"].includes(v.phase) ? "Needs you" : v.phase === "start" ? "Start" : "Running";
export const colors = { Answer: "teal", Running: "blue", "Needs you": "yellow", Start: "tan" };
export const step = (a, from, to) => ({
  YouTrace: from.records ? "you run lps trace" : "you run lps trace [no records here]",
  Shortlist: to.phase === "none" ? "nothing looks alike" : "some photos look alike",
  PhotoMatches: "one photo matches", NoPhotoMatches: from.lead ? "no other photo matches [a lead was found]" : "no photo matches",
  MarkMatches: "the secret mark matches one copy", OnlyPublicMark: to.phase === "compare" ? "not settled, other photos are left" : "only the public mark is read",
  NoMark: to.phase === "compare" ? "not settled, other photos are left" : to.phase === "lead" ? "no mark is read [a lead was found]" : "no mark is read",
  AnswerLost: "the answer is lost", YouRerun: "you run it again", Finished: "nothing more" })[a];
