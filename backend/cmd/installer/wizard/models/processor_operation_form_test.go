package models

import (
	"context"
	"errors"
	"strings"
	"testing"

	"pentagi/cmd/installer/checker"
	"pentagi/cmd/installer/processor"
	"pentagi/cmd/installer/wizard/styles"
	"pentagi/cmd/installer/wizard/window"

	tea "github.com/charmbracelet/bubbletea"
)

func TestProcessorOperationForm_Update_CountsWhatItDeletesBeforeAskingToConfirm(t *testing.T) {
	counted := &processor.FactoryResetPlan{
		WorkerContainers: 3, WorkerVolumes: 3, DataFlows: 12, DataEntries: 3,
		DataForeign: []string{"backups", "notes.txt"}, DataHostDir: "/srv/pentagi/data", WorkDirKept: true,
	}
	for _, tc := range []struct {
		name      string
		stack     processor.ProductStack
		operation processor.ProcessorOperation
		plan      *processor.FactoryResetPlan
		planErr   error
		answer    string
		counting  string   // shown while the count runs
		want      []string // shown before the answer
		unwanted  []string
		wantAfter string // shown after the answer
		wantRun   string
	}{
		{name: "a factory reset shows the counts and runs on yes",
			stack: processor.ProductStackAll, operation: processor.ProcessorOperationFactoryReset, plan: counted, answer: "y",
			counting: "Counting what the factory reset deletes…",
			want: []string{"Factory reset deletes:",
				"• PentAGI's files in the data directory (host directory /srv/pentagi/data): 12 flows and 3 other entries",
				"3 worker containers and 3 worker data volumes", "It keeps the license key, the installation ID",
				"2 entries in the data directory are not PentAGI's and stay: backups, notes.txt",
				"DOCKER_WORK_DIR stay", "Press Y to confirm, N to cancel"},
			wantRun: "FactoryReset"},
		{name: "a factory reset names one entry that stays",
			stack: processor.ProductStackAll, operation: processor.ProcessorOperationFactoryReset,
			plan: &processor.FactoryResetPlan{WorkerContainers: 0, WorkerVolumes: 0, DataFlows: 1, DataEntries: 1,
				DataForeign: []string{"backups"}, DataHostDir: "/srv"},
			want: []string{"1 entry in the data directory is not PentAGI's and stays: backups"}},
		{name: "a factory reset names five entries that stay and counts the rest",
			stack: processor.ProductStackAll, operation: processor.ProcessorOperationFactoryReset,
			plan: &processor.FactoryResetPlan{WorkerContainers: 0, WorkerVolumes: 0, DataFlows: 1, DataEntries: 1,
				DataForeign: []string{"a", "b", "c", "d", "e", "f", "g"}, DataHostDir: "/srv"},
			want:     []string{"7 entries in the data directory are not PentAGI's and stay: a, b, c, d, e and 2 more"},
			unwanted: []string{"e, f"}},
		{name: "a factory reset answered no runs nothing",
			stack: processor.ProductStackAll, operation: processor.ProcessorOperationFactoryReset, plan: counted, answer: "n",
			want: []string{"Factory reset deletes:"}, wantAfter: "Operation cancelled"},
		{name: "a purge of everything shows the same counts and runs on yes",
			stack: processor.ProductStackAll, operation: processor.ProcessorOperationPurge,
			plan:     &processor.FactoryResetPlan{WorkerContainers: 1, WorkerVolumes: 1, DataFlows: 1, DataEntries: 0},
			answer:   "y",
			counting: "Counting what the purge deletes…",
			want: []string{"Purge deletes:", "the data directory (volume): 1 flow and 0 other entries",
				"1 worker container and 1 worker data volume, and the worker images", "It keeps .env"},
			unwanted: []string{"license key", "not PentAGI's"},
			wantRun:  "Purge"},
		{name: "a plan that could not be taken still asks",
			stack: processor.ProductStackAll, operation: processor.ProcessorOperationFactoryReset,
			planErr: errors.New("the Docker API is not accessible"),
			want: []string{"the data directory (not counted: the Docker API is not accessible)",
				"nothing on the worker Docker daemon, which does not answer", "Press Y to confirm"}},
		{name: "pending changes refuse without asking",
			stack: processor.ProductStackAll, operation: processor.ProcessorOperationFactoryReset,
			planErr: processor.ErrChangesPending, answer: "y",
			want:     []string{"apply or reset the pending changes first"},
			unwanted: []string{"Press Y to confirm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := &recordingProcessorModel{plan: tc.plan, planErr: tc.planErr}
			term := &recordingTerminal{}
			c := controllerOver(t, exampleEnv(t), checker.CheckResult{PentagiInstalled: true})
			w := window.New()
			w.SetWindowSize(200, 60)
			m := NewProcessorOperationFormModel(c, styles.New(), w, pm, tc.stack, tc.operation)
			m.terminal = term
			m.BuildForm()

			_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
			if cmd == nil {
				t.Fatal("enter took no count of what the operation deletes")
			}
			if len(pm.ran) != 0 {
				t.Fatalf("%v ran before the confirmation", pm.ran)
			}
			if tc.counting != "" {
				contains(t, strings.Join(term.lines, "\n"), tc.counting, tc.name)
			}
			m.Update(cmd())
			document := strings.Join(term.lines, "\n")
			for _, want := range tc.want {
				contains(t, document, want, tc.name)
			}
			for _, unwanted := range tc.unwanted {
				absent(t, document, unwanted, tc.name)
			}

			if tc.answer != "" {
				m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(tc.answer)})
			}
			if tc.wantAfter != "" {
				contains(t, strings.Join(term.lines, "\n"), tc.wantAfter, tc.name)
			}
			if got := strings.Join(pm.ran, ","); got != tc.wantRun {
				t.Errorf("ran %q, want %q", got, tc.wantRun)
			}
		})
	}
}

// recordingProcessorModel answers FactoryResetPlan with plan and planErr and records the
// operations it was asked to run.
type recordingProcessorModel struct {
	plan    *processor.FactoryResetPlan
	planErr error
	ran     []string
}

func (r *recordingProcessorModel) record(name string) tea.Cmd {
	r.ran = append(r.ran, name)
	return nil
}

func (r *recordingProcessorModel) ApplyChanges(context.Context, ...processor.OperationOption) tea.Cmd {
	return r.record("ApplyChanges")
}
func (r *recordingProcessorModel) CheckFiles(context.Context, processor.ProductStack, ...processor.OperationOption) tea.Cmd {
	return r.record("CheckFiles")
}
func (r *recordingProcessorModel) FactoryReset(context.Context, ...processor.OperationOption) tea.Cmd {
	return r.record("FactoryReset")
}
func (r *recordingProcessorModel) Install(context.Context, ...processor.OperationOption) tea.Cmd {
	return r.record("Install")
}
func (r *recordingProcessorModel) Update(context.Context, processor.ProductStack, ...processor.OperationOption) tea.Cmd {
	return r.record("Update")
}
func (r *recordingProcessorModel) Download(context.Context, processor.ProductStack, ...processor.OperationOption) tea.Cmd {
	return r.record("Download")
}
func (r *recordingProcessorModel) Remove(context.Context, processor.ProductStack, ...processor.OperationOption) tea.Cmd {
	return r.record("Remove")
}
func (r *recordingProcessorModel) Purge(context.Context, processor.ProductStack, ...processor.OperationOption) tea.Cmd {
	return r.record("Purge")
}
func (r *recordingProcessorModel) Start(context.Context, processor.ProductStack, ...processor.OperationOption) tea.Cmd {
	return r.record("Start")
}
func (r *recordingProcessorModel) Stop(context.Context, processor.ProductStack, ...processor.OperationOption) tea.Cmd {
	return r.record("Stop")
}
func (r *recordingProcessorModel) Restart(context.Context, processor.ProductStack, ...processor.OperationOption) tea.Cmd {
	return r.record("Restart")
}
func (r *recordingProcessorModel) ResetPassword(context.Context, processor.ProductStack, ...processor.OperationOption) tea.Cmd {
	return r.record("ResetPassword")
}
func (r *recordingProcessorModel) HandleMsg(tea.Msg) tea.Cmd { return nil }
func (r *recordingProcessorModel) InstallerPackage(context.Context) (*processor.InstallerPackage, error) {
	return nil, errors.New("not offered")
}
func (r *recordingProcessorModel) FactoryResetPlan(context.Context) (*processor.FactoryResetPlan, error) {
	return r.plan, r.planErr
}
