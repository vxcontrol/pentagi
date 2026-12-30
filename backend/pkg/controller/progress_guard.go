package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// MaxIdenticalAttempts is how many times the same subtask objective may be
// dispatched within a single task run before the guard blocks it. This stops
// the class of infinite loop where a limited agent exhausts its iteration
// budget, the chain is terminated, and planning re-emits an equivalent subtask
// forever. State is kept per task run (a local map in taskWorker.Run), so it
// resets on resume and never leaks across tasks.
const MaxIdenticalAttempts = 2

// objectiveFingerprint returns a stable hash of a subtask objective, ignoring
// case and whitespace differences so semantically identical re-plans collide.
func objectiveFingerprint(title, desc string) string {
	norm := strings.ToLower(strings.Join(strings.Fields(title+"\n"+desc), " "))
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])
}

// resultDigest hashes a subtask's produced result so the guard can tell a run
// that made new progress (new evidence) from one that merely repeated itself.
func resultDigest(result string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(result)))
	return hex.EncodeToString(sum[:])
}
