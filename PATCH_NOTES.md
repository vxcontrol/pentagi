# No-progress guard — structural anti-loop fix

## Problem
Limited agents (enricher/searcher/memorist) cap at 20 tool calls. On a large
corpus they exhausted the cap, the reflector terminated the chain, and planning
re-emitted an equivalent subtask forever (observed: ~2h recon loop on flow 1).
Raising the cap (MAX_LIMITED_AGENT_TOOL_CALLS) only delays it.

## Changes
- backend/pkg/providers/performer.go: new `ErrAgentIterationLimit` (distinct from
  `ErrAgentModelCall`). The iteration-cap return now uses it, so budget
  exhaustion is no longer conflated with model/transport failure.
- backend/pkg/controller/subtasks.go: RefineSubtasks advisory-continue path now
  also tolerates `ErrAgentIterationLimit` (a refiner hitting its budget must not
  strand the task) — preserves prior behavior for the new error type.
- backend/pkg/controller/progress_guard.go (new): `objectiveFingerprint()`
  (sha256 of normalized title+desc) and `MaxIdenticalAttempts = 2`.
- backend/pkg/controller/task.go: taskWorker.Run keeps a per-run map of objective
  fingerprints. When the same objective is dispatched > MaxIdenticalAttempts
  times, it marks the subtask Failed with a "blocked: repeated without progress"
  result and continues, so the task converges to writeResult instead of looping.
  State is per-run (resets on resume), no globals, no cross-task leakage.
- backend/pkg/controller/task_test.go: subtask fakes (resumeFakeSubtask,
  closingSubtask) now implement GetTitle/GetDescription (now exercised by Run).

## Tests
- go build ./... OK
- go test ./pkg/controller/ ./pkg/providers/ OK

## Follow-up (not done)
- Add a dedicated unit test asserting a repeated objective is blocked after 2
  attempts.
- Optionally surface a "blocked: repeated objective" status to the UI distinct
  from a normal subtask failure.
- Consider giving the reflector a reserved shutdown budget (FINDINGS.md #3).
