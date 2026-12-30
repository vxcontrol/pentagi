package controller

import (
	"fmt"
	"testing"
)

// runsUntilBlocked counts how many runs the guard lets through.
func runsUntilBlocked(result func(run int) string) int {
	guard := newProgressGuard()
	for run := 0; run < 50; run++ {
		if blocked, _ := guard.blocked("objective"); blocked {
			return run
		}
		guard.record("objective", result(run))
	}
	return 50
}

func TestProgressGuard_StopsRepeatedObjective(t *testing.T) {
	tests := []struct {
		name   string
		result func(run int) string
		want   int
	}{
		{"same result", func(int) string { return "nothing found" }, 1 + MaxIdenticalAttempts},
		{"empty result", func(int) string { return "" }, 1 + MaxIdenticalAttempts},
		{"reworded every time", func(run int) string { return fmt.Sprintf("nothing found, try %d", run) }, MaxObjectiveRuns},
		{"alternating", func(run int) string { return fmt.Sprint(run % 2) }, MaxObjectiveRuns},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := runsUntilBlocked(tt.result); got != tt.want {
				t.Errorf("guard allowed %d runs, want %d", got, tt.want)
			}
		})
	}
}

func TestProgressGuard_ObjectivesAreIndependent(t *testing.T) {
	guard := newProgressGuard()
	for range MaxObjectiveRuns {
		guard.record("a", "same")
	}
	if blocked, _ := guard.blocked("a"); !blocked {
		t.Error("exhausted objective is not blocked")
	}
	if blocked, runs := guard.blocked("b"); blocked || runs != 0 {
		t.Errorf("untouched objective: blocked=%v runs=%d", blocked, runs)
	}
}

func TestObjectiveFingerprint_IgnoresCaseAndWhitespace(t *testing.T) {
	if objectiveFingerprint("Map  Hosts", "Find\nall") != objectiveFingerprint("map hosts", " find all ") {
		t.Error("equivalent objectives have different fingerprints")
	}
	if objectiveFingerprint("Map hosts", "a") == objectiveFingerprint("Map hosts", "b") {
		t.Error("different objectives share a fingerprint")
	}
}
