package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const (
	// MaxIdenticalAttempts is how many runs of one objective may repeat an
	// already seen result before the guard blocks it.
	MaxIdenticalAttempts = 2

	// MaxObjectiveRuns caps the runs of one objective whatever they return.
	// Model output is rarely byte-identical between runs, so a changed result
	// alone is not proof of progress and must not extend an objective forever.
	MaxObjectiveRuns = 4
)

// progressGuard stops a task from re-running one objective without progress,
// as happens when an agent exhausts its iteration budget and planning re-emits
// an equivalent subtask. It lives for one taskWorker.Run call, so it resets on
// resume. It is not safe for concurrent use.
type progressGuard struct {
	objectives map[string]*objectiveProgress
}

type objectiveProgress struct {
	runs    int
	repeats int
	seen    map[string]struct{}
}

func newProgressGuard() *progressGuard {
	return &progressGuard{objectives: make(map[string]*objectiveProgress)}
}

// blocked reports whether the objective must not run again, and how many times
// it has already run.
func (g *progressGuard) blocked(objective string) (bool, int) {
	p, ok := g.objectives[objective]
	if !ok {
		return false, 0
	}
	return p.repeats >= MaxIdenticalAttempts || p.runs >= MaxObjectiveRuns, p.runs
}

// record accounts for a completed run. Comparing with every earlier result,
// not only the last, keeps alternating results from passing as progress.
func (g *progressGuard) record(objective, result string) {
	p, ok := g.objectives[objective]
	if !ok {
		p = &objectiveProgress{seen: make(map[string]struct{})}
		g.objectives[objective] = p
	}

	p.runs++
	digest := normalizedDigest(result)
	if _, ok := p.seen[digest]; ok {
		p.repeats++
		return
	}
	p.seen[digest] = struct{}{}
	p.repeats = 0
}

// objectiveFingerprint identifies a subtask objective, ignoring case and
// whitespace differences.
func objectiveFingerprint(title, desc string) string {
	return normalizedDigest(title + "\n" + desc)
}

func normalizedDigest(text string) string {
	norm := strings.ToLower(strings.Join(strings.Fields(text), " "))
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])
}
