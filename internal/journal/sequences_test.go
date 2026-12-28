package journal

// Any sequence of lps copy for one photo, against an API that bills as the published rules say. The other
// tests check the sequences that someone thought of. This one checks what the user is promised on sequences
// that nobody chose, with the code itself and not the model TwoEntries of it:
//   - A run without --new-copy is not billed for a second copy for one person that nobody agreed to.
//   - A rerun that is free is not refused with a question about keys that lps saw beside each other.
//   - A copy that is there is named, and not asked about or made again.

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type way struct {
	name, who string
	copy      Copy
}

var ways = []way{
	{"dana", "dana", dana},
	{"dana from", "dana", danaFrom},
	{"dana k2", "dana", dana.with(testKey("k2"))},
	{"dana plain", "dana", dana.with(nil)},
	{"sam", "sam", Copy{Photo: "photo", Open: "open-sam", Key: testKey("k1")}},
	{"sam k2", "sam", Copy{Photo: "photo", Open: "open-sam", Key: testKey("k2")}},
}

func (w way) opens(o way) bool { return o.copy.Key == nil || w.copy.Key == o.copy.Key }

// sent is what the world knows of a key, which lps does not.
type sent struct {
	way    way      // that lps used last, whose records key opens the entry
	order  int      // of all keys, oldest first
	agreed bool     // to pay for it, with --new-copy. A refusal ends that
	maybe  bool     // a send of it may have been admitted, as far as lps can know
	sent   bool     // this lps gave it to a run, and seen is what it saw then
	seen   []string // every other key that had been sent
	billed bool
	at     time.Time // when it was billed. The API forgets it after a day
	kept   bool      // the copy was made, and its record is there
	known  bool      // and the journal of this lps says so
}

type flight struct {
	j       *Journal
	id, key string
	paid    []string // what was billed when the run started. Empty after --new-copy
}

type world struct {
	t       *testing.T
	rnd     *rand.Rand
	now     *Journal
	oldDir  string
	c       *clock
	keys    map[string]*sent
	flights []flight
	olds    int
	refuses int // how many of ten sends the API refuses
	story   []string
}

func (w *world) say(format string, args ...any) {
	w.story = append(w.story, fmt.Sprintf(format, args...))
}

func (w *world) fail(what string) {
	w.t.Helper()
	w.t.Fatalf("%s\n%s", what, strings.Join(w.story, "\n"))
}

func (w *world) name(key string) string {
	if k := w.keys[key]; k != nil {
		return "key " + strconv.Itoa(k.order)
	}
	return "no key"
}

// hasLabel stops at a record for the same person and at one that does not open, as lps copy does.
func (w *world) hasLabel(of way) bool {
	for _, k := range w.keys {
		if k.kept && (!of.opens(k.way) || k.way.who == of.who) {
			return true
		}
	}
	return false
}

func (w *world) start(of way, newCopy, old bool) {
	j, who := w.now, "lps"
	if old {
		var err error
		if j, err = Open(w.oldDir, w.c.Now); err != nil { // a move can have taken the folder away
			w.t.Fatal(err)
		}
		who = "old lps"
	} else {
		takeOver(w.t, w.now, w.oldDir)
	}
	flag := ""
	if newCopy {
		flag = " --new-copy"
	}
	var paid []string
	for key, k := range w.keys {
		if k.billed && !newCopy && !old { // an lps before v0.7.0 does not see what this one sent
			paid = append(paid, key)
		}
	}
	found, unlock, err := j.FindCopy(w.t.Context(), of.copy, func(string) bool { return true }, newCopy)
	defer unlock()
	if err == nil && !old {
		for _, o := range w.keys { // they share an entry, which is sealed for this run now
			if o.way.copy.Open == of.copy.Open && of.opens(o.way) {
				o.way = of
			}
		}
	}
	if !newCopy && !j.MaybeSent(found.ID) && w.hasLabel(of) {
		w.say("%s %s: a record says that a copy is there", who, of.name)
		return
	}
	var l Lease
	if err == nil {
		l, err = j.AcquireCopy(found, of.copy, newCopy)
	}
	var nk *NeedsNewKeyError
	if errors.As(err, &nk) {
		w.say("%s %s: refused, two keys %v, made %v, %s", who, of.name, nk.TwoKeys, nk.Delivered, w.name(nk.Key))
		if !old && nk.TwoKeys {
			w.question(of, nk.Key)
		}
		return
	}
	if err != nil {
		w.t.Fatal(err)
	}
	k := w.keys[l.Key]
	if k == nil {
		k = &sent{way: of, order: len(w.keys) + 1, agreed: newCopy}
		w.keys[l.Key] = k
	}
	w.say("%s %s%s: sends %s", who, of.name, flag, w.name(l.Key))
	if !old && !k.sent {
		k.seen = nil
		for key, o := range w.keys {
			if o != k && o.sent {
				k.seen = append(k.seen, key)
			}
		}
	}
	if !old && !newCopy {
		if made := w.madeSince(of, l.Key); made != "" {
			w.fail("the copy of " + w.name(made) + " is there, and lps sends " + w.name(l.Key))
		}
	}
	k.sent = true
	k.maybe = k.maybe || slices.ContainsFunc(w.flights, func(f flight) bool { return f.key == l.Key })
	w.flights = append(w.flights, flight{j, found.ID, l.Key, paid})
}

// madeSince is a copy for the same person that lps knows of, and that was made after key was first sent.
func (w *world) madeSince(of way, key string) string {
	for made, k := range w.keys {
		if k.known && k.way.who == of.who && of.opens(k.way) && k.order > w.keys[key].order && !slices.Contains(w.keys[key].seen, made) {
			return made
		}
	}
	return ""
}

func (w *world) question(of way, key string) {
	if made := w.madeSince(of, key); made != "" {
		w.fail("the copy of " + w.name(made) + " is there, and lps asks")
	}
	for other, o := range w.keys {
		maybeSame := o.way.who == of.who || !of.opens(o.way)
		if k := w.keys[key]; o != k && o.sent && maybeSame && !slices.Contains(k.seen, other) && !slices.Contains(o.seen, key) {
			return
		}
	}
	w.fail("lps asks about two keys, and it saw one beside the other")
}

func (w *world) agreed(a, b *sent) bool {
	if a.order > b.order {
		a, b = b, a
	}
	for _, k := range w.keys {
		if k.agreed && k.way.who == a.way.who && a.order < k.order && k.order <= b.order {
			return true
		}
	}
	return false
}

// land ends one of the sends that are on their way.
func (w *world) land() {
	i := w.rnd.IntN(len(w.flights))
	f := w.flights[i]
	w.flights = slices.Delete(w.flights, i, i+1)
	k := w.keys[f.key]
	how := 0
	if w.rnd.IntN(10) >= w.refuses {
		how = 1 + w.rnd.IntN(3)
	}
	w.say("%s: %s", w.name(f.key), []string{"refused", "never arrived", "billed, the answer is lost", "made"}[how])
	if how >= 2 && k.billed && w.c.now.Sub(k.at) >= 24*time.Hour {
		w.fail(w.name(f.key) + " was billed again after a day")
	}
	if how >= 2 && !k.billed {
		k.billed, k.at = true, w.c.now
		for _, p := range f.paid {
			if o := w.keys[p]; o.way.who == k.way.who && !w.agreed(o, k) {
				w.fail(w.name(f.key) + " was billed beside " + w.name(p) + ", and nobody was asked")
			}
		}
	}
	k.kept = k.kept || how == 3
	killed := w.rnd.IntN(8) == 0
	k.maybe = k.maybe || how > 0 || killed
	k.agreed = k.agreed && k.maybe
	if killed {
		w.say("  and the run was killed")
		return
	}
	var err error
	if how == 3 {
		e, _ := read(filepath.Join(f.j.dir, f.id+".json"))
		there := slices.ContainsFunc(e.all(), func(o entry) bool { return o.Key == f.key })
		err = f.j.DeliveredCopy(f.id, f.key, "c", "/"+f.key, false)
		k.known = k.known || there && f.j == w.now
	} else {
		err = f.j.Outcome(f.id, f.key, how != 0)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		w.t.Fatal(err)
	}
}

// rotate does what lps records rotate does to the journal and the records. Every command uses k2 from then on.
func (w *world) rotate(some []way) {
	w.say("lps records rotate")
	takeOver(w.t, w.now, w.oldDir)
	if _, err := w.now.Reseal(w.t.Context(), testKey("k1"), testKey("k2")); err != nil {
		w.t.Fatal(err)
	}
	for i := range some {
		some[i] = some[i].rotated()
	}
	for _, k := range w.keys {
		k.way = k.way.rotated()
	}
}

func (w way) rotated() way {
	if w.copy.Key == testKey("k1") {
		w.copy.Key = testKey("k2")
	}
	return w
}

func TestAnySequenceOfCopiesKeepsThePromises(t *testing.T) {
	runs, first := 150, uint64(1)
	if s := os.Getenv("LPS_SEQUENCES"); s != "" { // for a longer search
		from, to, _ := strings.Cut(s, "-")
		a, _ := strconv.ParseUint(from, 10, 64)
		b, _ := strconv.ParseUint(to, 10, 64)
		if a == 0 || b < a {
			t.Fatal("LPS_SEQUENCES is the first and the last sequence, such as 1-5000")
		}
		runs, first = int(b-a)+1, a
	}
	for i := range runs {
		seed := first + uint64(i)
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			w := &world{t: t, rnd: rand.New(rand.NewPCG(seed, 0)), keys: map[string]*sent{}}
			w.now, w.c, _ = open(t)
			_, w.oldDir = oldFolder(t, w.c)
			some := slices.Clone(ways)
			w.rnd.Shuffle(len(some), func(i, j int) { some[i], some[j] = some[j], some[i] })
			some = some[:1+w.rnd.IntN(3)]
			w.refuses = []int{2, 3, 8}[w.rnd.IntN(3)]
			steps, rotates := 14+w.rnd.IntN(10), w.rnd.IntN(40)
			for i := range steps {
				w.c.now = w.c.now.Add(time.Second)
				switch n := w.rnd.IntN(10); {
				case i == rotates && len(w.flights) == 0: // it waits for the copies that are being made
					w.rotate(some)
				case n == 9 && len(w.flights) == 0 && w.rnd.IntN(3) == 0:
					w.say("a day passes")
					w.c.now = w.c.now.Add(25 * time.Hour)
				case n < 4 && len(w.flights) > 0:
					w.land()
				case n < 5 && w.olds == 0:
					w.olds++
					w.start(some[w.rnd.IntN(len(some))], w.rnd.IntN(4) == 0, true)
				default:
					w.start(some[w.rnd.IntN(len(some))], w.rnd.IntN(3) == 0, false)
				}
			}
		})
	}
}
