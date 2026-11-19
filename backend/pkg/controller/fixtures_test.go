package controller

import (
	"archive/tar"
	"context"
	"database/sql"
	"errors"
	"io"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pentagi/pkg/config"
	"pentagi/pkg/database"
	"pentagi/pkg/docker"
	"pentagi/pkg/graph/model"
	"pentagi/pkg/graph/subscriptions"
	"pentagi/pkg/graphiti"
	"pentagi/pkg/providers"
	"pentagi/pkg/providers/embeddings"
	"pentagi/pkg/providers/provider"
	"pentagi/pkg/templates"
	"pentagi/pkg/tools"

	"github.com/moby/moby/client"
	"github.com/sirupsen/logrus"
)

// controllerReceive fails the test instead of hanging when ch stays silent.
func controllerReceive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()

	return controllerReceiveWithin(t, ch, 10*time.Second, what)
}

// controllerReceiveWithin takes the limit of a wait that the clock of a synctest bubble measures.
func controllerReceiveWithin[T any](t *testing.T, ch <-chan T, limit time.Duration, what string) T {
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(limit):
		t.Fatalf("timed out waiting for %s", what)
	}

	var zero T

	return zero
}

type noopFlowWorker struct {
	flowID int64
}

func (w *noopFlowWorker) GetFlowID() int64         { return w.flowID }
func (w *noopFlowWorker) GetUserID() int64         { return 1 }
func (w *noopFlowWorker) GetTitle() string         { return "noop" }
func (w *noopFlowWorker) GetContext() *FlowContext { return nil }
func (w *noopFlowWorker) GetStatus(context.Context) (database.FlowStatus, error) {
	return database.FlowStatusRunning, nil
}
func (w *noopFlowWorker) SetStatus(context.Context, database.FlowStatus) error { return nil }
func (w *noopFlowWorker) AddAssistant(context.Context, AssistantWorker) error  { return nil }
func (w *noopFlowWorker) GetAssistant(context.Context, int64) (AssistantWorker, error) {
	return nil, nil
}
func (w *noopFlowWorker) DeleteAssistant(context.Context, int64) error     { return nil }
func (w *noopFlowWorker) ListAssistants(context.Context) []AssistantWorker { return nil }
func (w *noopFlowWorker) ListTasks(context.Context) []TaskWorker           { return nil }
func (w *noopFlowWorker) PutInput(context.Context, string, provider.Provider, []database.UserResource) error {
	return nil
}
func (w *noopFlowWorker) PutResources(context.Context, []database.UserResource) error { return nil }
func (w *noopFlowWorker) Finish(context.Context) error                                { return nil }
func (w *noopFlowWorker) Stop(context.Context) error                                  { return nil }
func (w *noopFlowWorker) Rename(context.Context, string) error                        { return nil }
func (w *noopFlowWorker) Report(context.Context, time.Duration) error                 { return nil }
func (w *noopFlowWorker) WaitTaskCompletion(context.Context) error                    { return nil }
func (w *noopFlowWorker) InvalidateTaskSubtasks(context.Context, int64, []int64)      {}

var _ FlowWorker = (*noopFlowWorker)(nil)

// finishRecordingWorker records its Finish and the context it was handed, and answers err; SetStatus answers statusErr.
type finishRecordingWorker struct {
	noopFlowWorker

	finished  atomic.Bool
	seen      chan error
	err       error
	statusErr error
}

func (w *finishRecordingWorker) SetStatus(context.Context, database.FlowStatus) error {
	return w.statusErr
}

func (w *finishRecordingWorker) Finish(ctx context.Context) error {
	w.finished.Store(true)
	if w.seen != nil {
		w.seen <- ctx.Err()
	}

	return w.err
}

type cascadeFakePublisher struct {
	subscriptions.FlowPublisher

	mx               sync.Mutex
	flowCreated      []database.Flow
	assistantCreated []database.Assistant
	flowUpdated      []database.Flow
	flowTerms        [][]database.Container
	assistantUpdated []database.Assistant
	taskUpdated      []database.Task
	taskSubtasks     [][]database.Subtask
	filesAdded       []string
}

func (p *cascadeFakePublisher) FlowFileAdded(ctx context.Context, file *model.FlowFile) {
	if ctx.Err() != nil {
		return
	}
	p.mx.Lock()
	defer p.mx.Unlock()
	p.filesAdded = append(p.filesAdded, file.Path)
}

func (p *cascadeFakePublisher) addedFiles() []string {
	p.mx.Lock()
	defer p.mx.Unlock()

	return slices.Clone(p.filesAdded)
}

type pushRecordingDocker struct {
	docker.DockerClient

	held chan struct{}

	mx     sync.Mutex
	pushed []string
}

func (d *pushRecordingDocker) IsContainerRunning(ctx context.Context, _ string) (bool, error) {
	return ctx.Err() == nil, ctx.Err()
}

func (d *pushRecordingDocker) CopyToContainer(
	ctx context.Context, _, _ string, content io.Reader, _ client.CopyToContainerOptions,
) error {
	if d.held != nil {
		select {
		case <-d.held:
		case <-ctx.Done():
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	archive := tar.NewReader(content)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if header.Typeflag == tar.TypeReg {
			d.mx.Lock()
			d.pushed = append(d.pushed, header.Name)
			d.mx.Unlock()
		}
	}
}

func (d *pushRecordingDocker) pushedFiles() []string {
	d.mx.Lock()
	defer d.mx.Unlock()

	return slices.Clone(d.pushed)
}

func (p *cascadeFakePublisher) FlowCreated(_ context.Context, flow database.Flow, _ []database.Container) {
	p.mx.Lock()
	defer p.mx.Unlock()
	p.flowCreated = append(p.flowCreated, flow)
}

func (p *cascadeFakePublisher) lastFlowUpdate() database.FlowStatus {
	p.mx.Lock()
	defer p.mx.Unlock()

	if len(p.flowUpdated) == 0 {
		return ""
	}

	return p.flowUpdated[len(p.flowUpdated)-1].Status
}

func (p *cascadeFakePublisher) created() []database.Flow {
	p.mx.Lock()
	defer p.mx.Unlock()

	return slices.Clone(p.flowCreated)
}

func (p *cascadeFakePublisher) MessageLogAdded(context.Context, database.Msglog)               {}
func (p *cascadeFakePublisher) AssistantLogAdded(context.Context, database.Assistantlog)       {}
func (p *cascadeFakePublisher) TerminalLogAdded(context.Context, database.Termlog)             {}
func (p *cascadeFakePublisher) TaskCreated(context.Context, database.Task, []database.Subtask) {}
func (p *cascadeFakePublisher) AssistantDeleted(context.Context, database.Assistant)           {}

func (p *cascadeFakePublisher) AssistantCreated(_ context.Context, assistant database.Assistant) {
	p.mx.Lock()
	defer p.mx.Unlock()
	p.assistantCreated = append(p.assistantCreated, assistant)
}

func (p *cascadeFakePublisher) assistants() ([]database.Assistant, []database.Assistant) {
	p.mx.Lock()
	defer p.mx.Unlock()

	return slices.Clone(p.assistantCreated), slices.Clone(p.assistantUpdated)
}

func (p *cascadeFakePublisher) FlowUpdated(_ context.Context, flow database.Flow, terms []database.Container) {
	p.mx.Lock()
	defer p.mx.Unlock()
	p.flowUpdated = append(p.flowUpdated, flow)
	p.flowTerms = append(p.flowTerms, terms)
}

func (p *cascadeFakePublisher) TaskUpdated(_ context.Context, task database.Task, subtasks []database.Subtask) {
	p.mx.Lock()
	defer p.mx.Unlock()
	p.taskUpdated = append(p.taskUpdated, task)
	p.taskSubtasks = append(p.taskSubtasks, subtasks)
}

func (p *cascadeFakePublisher) AssistantUpdated(_ context.Context, assistant database.Assistant) {
	p.mx.Lock()
	defer p.mx.Unlock()
	p.assistantUpdated = append(p.assistantUpdated, assistant)
}

// cascadeFakeSubscriptions hands every flow the same publisher, so a test reads one place.
type cascadeFakeSubscriptions struct {
	subscriptions.SubscriptionsController

	pub *cascadeFakePublisher
}

func (s *cascadeFakeSubscriptions) NewFlowPublisher(int64, int64) subscriptions.FlowPublisher {
	return s.pub
}

// finishFakeQuerier fails its calls once the context is done, the way pgx does.
type finishFakeQuerier struct {
	database.Querier

	flow     database.Flow
	flowErr  error
	tasks    []database.Task
	tasksErr error
	subtasks map[int64][]database.Subtask

	assistants        []database.Assistant
	containers        []database.Container
	containersErr     error
	containersErrOnce bool

	flowStatus         []database.UpdateFlowStatusParams
	taskStatus         []database.UpdateTaskStatusParams
	subtaskStatus      []database.UpdateSubtaskStatusParams
	assistantStatus    []database.UpdateAssistantStatusParams
	assistantStatusErr error
}

func (f *finishFakeQuerier) GetFlow(ctx context.Context, _ int64) (database.Flow, error) {
	if err := ctx.Err(); err != nil {
		return database.Flow{}, err
	}
	if f.flowErr != nil {
		return database.Flow{}, f.flowErr
	}

	return f.flow, nil
}

func (f *finishFakeQuerier) GetFlowTasks(ctx context.Context, _ int64) ([]database.Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.tasksErr != nil {
		return nil, f.tasksErr
	}

	return f.tasks, nil
}

func (f *finishFakeQuerier) GetTaskSubtasks(ctx context.Context, taskID int64) ([]database.Subtask, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return slices.Clone(f.subtasks[taskID]), nil
}

func (f *finishFakeQuerier) UpdateFlowStatus(
	ctx context.Context, arg database.UpdateFlowStatusParams,
) (database.Flow, error) {
	if err := ctx.Err(); err != nil {
		return database.Flow{}, err
	}
	f.flowStatus = append(f.flowStatus, arg)
	updated := f.flow
	updated.Status = arg.Status

	return updated, nil
}

func (f *finishFakeQuerier) UpdateTaskStatus(
	ctx context.Context, arg database.UpdateTaskStatusParams,
) (database.Task, error) {
	if err := ctx.Err(); err != nil {
		return database.Task{}, err
	}
	f.taskStatus = append(f.taskStatus, arg)

	return database.Task{ID: arg.ID, Status: arg.Status}, nil
}

func (f *finishFakeQuerier) UpdateSubtaskStatus(
	ctx context.Context, arg database.UpdateSubtaskStatusParams,
) (database.Subtask, error) {
	if err := ctx.Err(); err != nil {
		return database.Subtask{}, err
	}
	f.subtaskStatus = append(f.subtaskStatus, arg)
	for _, subtasks := range f.subtasks {
		for i := range subtasks {
			if subtasks[i].ID == arg.ID {
				subtasks[i].Status = arg.Status
			}
		}
	}

	return database.Subtask{ID: arg.ID, Status: arg.Status}, nil
}

func (f *finishFakeQuerier) GetFlowContainers(ctx context.Context, _ int64) ([]database.Container, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.containersErr; err != nil {
		if f.containersErrOnce {
			f.containersErr = nil
		}
		return nil, err
	}

	return f.containers, nil
}

func (f *finishFakeQuerier) GetFlowAssistants(ctx context.Context, _ int64) ([]database.Assistant, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return f.assistants, nil
}

func (f *finishFakeQuerier) CreateAssistant(
	ctx context.Context, arg database.CreateAssistantParams,
) (database.Assistant, error) {
	if err := ctx.Err(); err != nil {
		return database.Assistant{}, err
	}

	return database.Assistant{ID: reservedAssistantID, FlowID: arg.FlowID, Status: arg.Status}, nil
}

func (f *finishFakeQuerier) UpdateAssistantStatus(
	ctx context.Context, arg database.UpdateAssistantStatusParams,
) (database.Assistant, error) {
	if err := ctx.Err(); err != nil {
		return database.Assistant{}, err
	}
	f.assistantStatus = append(f.assistantStatus, arg)
	if f.assistantStatusErr != nil {
		return database.Assistant{}, f.assistantStatusErr
	}

	return database.Assistant{ID: arg.ID, Status: arg.Status}, nil
}

type finishFakeDocker struct {
	docker.DockerClient

	removed []string
	err     error
}

func (d *finishFakeDocker) RemoveContainer(ctx context.Context, containerID string, _ int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.err != nil {
		return d.err
	}
	d.removed = append(d.removed, containerID)

	return nil
}

func newFinishController(q database.Querier) (*flowController, *cascadeFakePublisher, *finishFakeDocker) {
	pub := &cascadeFakePublisher{}
	dkr := &finishFakeDocker{}

	return &flowController{
		db:     q,
		mx:     &sync.Mutex{},
		flows:  map[int64]*flowEntry{},
		subs:   &cascadeFakeSubscriptions{pub: pub},
		docker: dkr,
	}, pub, dkr
}

type callerFakeExecutor struct {
	tools.FlowToolsExecutor

	err      error
	released bool
	releases int
}

func (e *callerFakeExecutor) Release(ctx context.Context) error {
	e.releases++
	if err := ctx.Err(); err != nil {
		return err
	}
	e.released = true

	return e.err
}

func newFinishableWorker(q database.Querier, ex tools.FlowToolsExecutor) *flowWorker {
	ctx, cancel := context.WithCancel(context.Background())
	flowCtx := &FlowContext{
		FlowID:    42,
		DB:        q,
		Executor:  ex,
		Publisher: &cascadeFakePublisher{},
	}

	return &flowWorker{
		wg:      &sync.WaitGroup{},
		ctx:     ctx,
		cancel:  cancel,
		aws:     map[int64]AssistantWorker{},
		awsMX:   &sync.Mutex{},
		tc:      NewTaskController(flowCtx),
		flowCtx: flowCtx,
		logger:  logrus.WithField("component", "test"),
	}
}

const (
	reservedFlowID      = int64(42)
	reservedAssistantID = int64(43)
)

// createFakeQuerier fails its writes once the context is done, the way pgx does.
type createFakeQuerier struct {
	database.Querier

	mx        sync.Mutex
	flow      database.Flow
	createErr error
	statuses  []database.FlowStatus
	messages  []database.CreateMsgLogParams
	results   []database.CreateResultMsgLogParams

	readDelay         time.Duration
	assistant         database.Assistant
	assistantErr      error
	assistantStatuses []database.AssistantStatus
	containers        []database.Container
	runningGate       chan struct{}
}

func (f *createFakeQuerier) CreateFlow(ctx context.Context, arg database.CreateFlowParams) (database.Flow, error) {
	f.mx.Lock()
	defer f.mx.Unlock()

	if err := ctx.Err(); err != nil {
		return database.Flow{}, err
	}
	if f.createErr != nil {
		return database.Flow{}, f.createErr
	}
	f.flow = database.Flow{ID: reservedFlowID, UserID: arg.UserID, Status: arg.Status, Title: arg.Title}

	return f.flow, nil
}

func (f *createFakeQuerier) GetFlow(context.Context, int64) (database.Flow, error) {
	f.mx.Lock()
	delay, flow := f.readDelay, f.flow
	f.mx.Unlock()

	// The round trip is the window two callers can both walk through.
	time.Sleep(delay)

	return flow, nil
}

func (f *createFakeQuerier) GetUserFlow(ctx context.Context, _ database.GetUserFlowParams) (database.Flow, error) {
	f.mx.Lock()
	defer f.mx.Unlock()

	return f.flow, ctx.Err()
}

func (f *createFakeQuerier) UpdateFlowStatus(
	ctx context.Context, arg database.UpdateFlowStatusParams,
) (database.Flow, error) {
	f.mx.Lock()
	gate := f.runningGate
	f.mx.Unlock()
	if gate != nil && arg.Status == database.FlowStatusRunning {
		select {
		case <-gate:
		case <-ctx.Done():
			return database.Flow{}, ctx.Err()
		}
	}

	f.mx.Lock()
	defer f.mx.Unlock()

	if err := ctx.Err(); err != nil {
		return database.Flow{}, err
	}
	f.statuses = append(f.statuses, arg.Status)
	f.flow.Status = arg.Status

	return f.flow, nil
}

func (f *createFakeQuerier) GetFlowContainers(ctx context.Context, _ int64) ([]database.Container, error) {
	f.mx.Lock()
	defer f.mx.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return slices.Clone(f.containers), nil
}

// GetFlowPrimaryContainer finds none, so a flow reloaded from the database fails to load.
func (f *createFakeQuerier) GetFlowPrimaryContainer(ctx context.Context, _ int64) (database.Container, error) {
	if err := ctx.Err(); err != nil {
		return database.Container{}, err
	}

	return database.Container{}, errors.New("the flow has no primary container")
}

func (f *createFakeQuerier) GetFlowTasks(context.Context, int64) ([]database.Task, error) {
	return nil, nil
}

func (f *createFakeQuerier) GetFlowAssistants(context.Context, int64) ([]database.Assistant, error) {
	return nil, nil
}

func (f *createFakeQuerier) GetTaskSubtasks(context.Context, int64) ([]database.Subtask, error) {
	return nil, nil
}

func (f *createFakeQuerier) UpdateTaskStatus(
	ctx context.Context, arg database.UpdateTaskStatusParams,
) (database.Task, error) {
	if err := ctx.Err(); err != nil {
		return database.Task{}, err
	}

	return database.Task{ID: arg.ID, Status: arg.Status}, nil
}

func (f *createFakeQuerier) CreateMsgLog(
	ctx context.Context, arg database.CreateMsgLogParams,
) (database.Msglog, error) {
	f.mx.Lock()
	defer f.mx.Unlock()

	if err := ctx.Err(); err != nil {
		return database.Msglog{}, err
	}
	f.messages = append(f.messages, arg)

	return database.Msglog{ID: int64(len(f.messages)), Type: arg.Type, Message: arg.Message}, nil
}

func (f *createFakeQuerier) GetFlowMsgLogs(ctx context.Context, flowID int64) ([]database.Msglog, error) {
	f.mx.Lock()
	defer f.mx.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var logs []database.Msglog
	for i, message := range f.messages {
		if message.FlowID == flowID {
			logs = append(logs, database.Msglog{ID: int64(i + 1), Type: message.Type, Message: message.Message, FlowID: flowID})
		}
	}

	return logs, nil
}

func (f *createFakeQuerier) CreateResultMsgLog(
	ctx context.Context, arg database.CreateResultMsgLogParams,
) (database.Msglog, error) {
	f.mx.Lock()
	defer f.mx.Unlock()

	if err := ctx.Err(); err != nil {
		return database.Msglog{}, err
	}
	f.results = append(f.results, arg)

	return database.Msglog{ID: int64(len(f.messages) + len(f.results)), Type: arg.Type, Message: arg.Message}, nil
}

func (f *createFakeQuerier) CreateAssistant(
	ctx context.Context, arg database.CreateAssistantParams,
) (database.Assistant, error) {
	f.mx.Lock()
	defer f.mx.Unlock()

	if err := ctx.Err(); err != nil {
		return database.Assistant{}, err
	}
	if f.assistantErr != nil {
		return database.Assistant{}, f.assistantErr
	}
	f.assistant = database.Assistant{ID: reservedAssistantID, FlowID: arg.FlowID, Status: arg.Status}

	return f.assistant, nil
}

func (f *createFakeQuerier) UpdateAssistantStatus(
	ctx context.Context, arg database.UpdateAssistantStatusParams,
) (database.Assistant, error) {
	f.mx.Lock()
	defer f.mx.Unlock()

	if err := ctx.Err(); err != nil {
		return database.Assistant{}, err
	}
	f.assistantStatuses = append(f.assistantStatuses, arg.Status)
	f.assistant.Status = arg.Status

	return f.assistant, nil
}

func (f *createFakeQuerier) recordedAssistantStatuses() []database.AssistantStatus {
	f.mx.Lock()
	defer f.mx.Unlock()

	return slices.Clone(f.assistantStatuses)
}

func (f *createFakeQuerier) recordedStatuses() []database.FlowStatus {
	f.mx.Lock()
	defer f.mx.Unlock()

	return slices.Clone(f.statuses)
}

func (f *createFakeQuerier) recordedMessages() []database.CreateMsgLogParams {
	f.mx.Lock()
	defer f.mx.Unlock()

	return slices.Clone(f.messages)
}

func (f *createFakeQuerier) recordedResults() []database.CreateResultMsgLogParams {
	f.mx.Lock()
	defer f.mx.Unlock()

	return slices.Clone(f.results)
}

const lifecycleAssistantID = int64(4242)

// lifecycleQuerier serves an assistant's build and load; updateErr comes with sqlc's zero row.
type lifecycleQuerier struct {
	database.Querier

	updateErr    error
	statusErr    error
	userErr      error
	containerErr error
	flowErr      error
	useAgentsErr error
	flow         database.Flow

	mx          sync.Mutex
	statusCalls []database.UpdateAssistantStatusParams
	row         database.AssistantStatus
	deleted     []int64
	isDown      bool
	refusals    map[database.AssistantStatus]int
	onRead      func(row database.AssistantStatus)
}

func (q *lifecycleQuerier) GetUser(ctx context.Context, id int64) (database.GetUserRow, error) {
	if err := ctx.Err(); err != nil {
		return database.GetUserRow{}, err
	}
	if q.userErr != nil {
		return database.GetUserRow{}, q.userErr
	}

	return database.GetUserRow{ID: id, Mail: "user@pentagi.com", Name: "user"}, nil
}

func (q *lifecycleQuerier) GetFlowPrimaryContainer(ctx context.Context, flowID int64) (database.Container, error) {
	if err := ctx.Err(); err != nil {
		return database.Container{}, err
	}
	if q.containerErr != nil {
		return database.Container{}, q.containerErr
	}

	return database.Container{ID: 1, FlowID: flowID, Image: "debian:latest"}, nil
}

func (q *lifecycleQuerier) GetFlow(ctx context.Context, id int64) (database.Flow, error) {
	if err := ctx.Err(); err != nil {
		return database.Flow{}, err
	}
	if q.flowErr != nil {
		return database.Flow{}, q.flowErr
	}

	flow := q.flow
	flow.ID = id

	return flow, nil
}

func (*lifecycleQuerier) GetUserPrompts(context.Context, int64) ([]database.Prompt, error) {
	return nil, nil
}

func (q *lifecycleQuerier) CreateAssistant(
	ctx context.Context, arg database.CreateAssistantParams,
) (database.Assistant, error) {
	if err := ctx.Err(); err != nil {
		return database.Assistant{}, err
	}

	q.mx.Lock()
	defer q.mx.Unlock()
	q.row = database.AssistantStatusCreated

	return database.Assistant{
		ID: lifecycleAssistantID, FlowID: arg.FlowID, Status: database.AssistantStatusCreated, Title: arg.Title,
	}, nil
}

func (q *lifecycleQuerier) GetAssistant(ctx context.Context, id int64) (database.Assistant, error) {
	q.mx.Lock()
	row, isDown, onRead := q.row, q.isDown, q.onRead
	q.mx.Unlock()

	if onRead != nil {
		onRead(row)
	}
	if err := ctx.Err(); err != nil {
		return database.Assistant{}, err
	}
	if isDown {
		return database.Assistant{}, errRowsRefused
	}

	return database.Assistant{ID: id, Status: row}, nil
}

func (q *lifecycleQuerier) UpdateAssistant(
	ctx context.Context, arg database.UpdateAssistantParams,
) (database.Assistant, error) {
	if err := ctx.Err(); err != nil {
		return database.Assistant{}, err
	}
	if q.updateErr != nil {
		return database.Assistant{}, q.updateErr
	}

	return database.Assistant{ID: arg.ID, Status: database.AssistantStatusCreated, Title: arg.Title}, nil
}

func (q *lifecycleQuerier) UpdateAssistantUseAgents(
	ctx context.Context, arg database.UpdateAssistantUseAgentsParams,
) (database.Assistant, error) {
	if err := ctx.Err(); err != nil {
		return database.Assistant{}, err
	}

	if q.useAgentsErr != nil {
		return database.Assistant{}, q.useAgentsErr
	}

	q.mx.Lock()
	defer q.mx.Unlock()
	if q.isDown {
		return database.Assistant{}, errRowsRefused
	}

	return database.Assistant{ID: arg.ID, UseAgents: arg.UseAgents}, nil
}

func (q *lifecycleQuerier) UpdateAssistantStatus(
	ctx context.Context, arg database.UpdateAssistantStatusParams,
) (database.Assistant, error) {
	if err := ctx.Err(); err != nil {
		return database.Assistant{}, err
	}
	if q.statusErr != nil {
		return database.Assistant{}, q.statusErr
	}

	q.mx.Lock()
	defer q.mx.Unlock()
	if q.isDown {
		return database.Assistant{}, errRowsRefused
	}
	if q.refusals[arg.Status] > 0 {
		q.refusals[arg.Status]--
		return database.Assistant{}, errRowsRefused
	}
	q.statusCalls = append(q.statusCalls, arg)
	q.row = arg.Status

	return database.Assistant{ID: arg.ID, Status: arg.Status}, nil
}

func (q *lifecycleQuerier) DeleteAssistant(ctx context.Context, id int64) (database.Assistant, error) {
	if err := ctx.Err(); err != nil {
		return database.Assistant{}, err
	}

	q.mx.Lock()
	defer q.mx.Unlock()
	q.deleted = append(q.deleted, id)

	return database.Assistant{ID: id}, nil
}

func (q *lifecycleQuerier) deletedRows() []int64 {
	q.mx.Lock()
	defer q.mx.Unlock()

	return slices.Clone(q.deleted)
}

func (q *lifecycleQuerier) goesDown() {
	q.mx.Lock()
	defer q.mx.Unlock()

	q.isDown = true
}

func (q *lifecycleQuerier) comesBack() {
	q.mx.Lock()
	defer q.mx.Unlock()

	q.isDown = false
}

func (q *lifecycleQuerier) setRow(row database.AssistantStatus) {
	q.mx.Lock()
	defer q.mx.Unlock()

	q.row = row
}

func (q *lifecycleQuerier) currentRow() database.AssistantStatus {
	q.mx.Lock()
	defer q.mx.Unlock()

	return q.row
}

func (q *lifecycleQuerier) readsWith(onRead func(row database.AssistantStatus)) {
	q.mx.Lock()
	defer q.mx.Unlock()

	q.onRead = onRead
}

func (q *lifecycleQuerier) recordedStatuses() []database.AssistantStatus {
	q.mx.Lock()
	defer q.mx.Unlock()

	statuses := make([]database.AssistantStatus, 0, len(q.statusCalls))
	for _, call := range q.statusCalls {
		statuses = append(statuses, call.Status)
	}

	return statuses
}

type lifecycleNote struct {
	msgType database.MsglogType
	msg     string
}

// lifecycleAssistantLog records messages, refusing them while err is set or the context is done.
type lifecycleAssistantLog struct {
	FlowAssistantLogWorker

	mx    sync.Mutex
	err   error
	notes []lifecycleNote
}

func (*lifecycleAssistantLog) StreamFlowAssistantMsg(ctx context.Context, _ *providers.StreamMessageChunk) error {
	return ctx.Err()
}

func (l *lifecycleAssistantLog) PutFlowAssistantMsg(
	ctx context.Context, msgType database.MsglogType, _, msg string,
) (int64, error) {
	l.mx.Lock()
	defer l.mx.Unlock()

	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if l.err != nil {
		return 0, l.err
	}
	l.notes = append(l.notes, lifecycleNote{msgType: msgType, msg: msg})

	return int64(len(l.notes)), nil
}

func (l *lifecycleAssistantLog) recovers() {
	l.mx.Lock()
	defer l.mx.Unlock()

	l.err = nil
}

func (l *lifecycleAssistantLog) recorded() []lifecycleNote {
	l.mx.Lock()
	defer l.mx.Unlock()

	return slices.Clone(l.notes)
}

type lifecycleLogController struct {
	AssistantLogController

	log *lifecycleAssistantLog

	mx     sync.Mutex
	opened [][2]int64
}

func (c *lifecycleLogController) NewFlowAssistantLog(
	_ context.Context, flowID, assistantID int64, _ subscriptions.FlowPublisher,
) (FlowAssistantLogWorker, error) {
	c.mx.Lock()
	defer c.mx.Unlock()
	c.opened = append(c.opened, [2]int64{flowID, assistantID})

	return c.log, nil
}

func (c *lifecycleLogController) openedLogs() [][2]int64 {
	c.mx.Lock()
	defer c.mx.Unlock()

	return slices.Clone(c.opened)
}

type lifecycleWorkerControllers struct {
	AgentLogController
	MsgLogController
	SearchLogController
	TermLogController
	VectorStoreLogController
	ToolCallLogController
	ScreenshotController
}

func (lifecycleWorkerControllers) GetFlowAgentLog(context.Context, int64) (FlowAgentLogWorker, error) {
	return nil, nil
}
func (lifecycleWorkerControllers) GetFlowMsgLog(context.Context, int64) (FlowMsgLogWorker, error) {
	return nil, nil
}
func (lifecycleWorkerControllers) GetFlowSearchLog(context.Context, int64) (FlowSearchLogWorker, error) {
	return nil, nil
}
func (lifecycleWorkerControllers) GetFlowTermLog(context.Context, int64) (FlowTermLogWorker, error) {
	return nil, nil
}
func (lifecycleWorkerControllers) GetFlowVectorStoreLog(context.Context, int64) (FlowVectorStoreLogWorker, error) {
	return nil, nil
}
func (lifecycleWorkerControllers) GetFlowToolCallLog(context.Context, int64) (FlowToolCallLogWorker, error) {
	return nil, nil
}
func (lifecycleWorkerControllers) GetFlowScreenshot(context.Context, int64) (FlowScreenshotWorker, error) {
	return nil, nil
}

type unavailableEmbedder struct {
	embeddings.Embedder
}

func (unavailableEmbedder) IsAvailable() bool { return false }

// lifecycleProviders hands out provider, or with entered set blocks until release and fails.
type lifecycleProviders struct {
	providers.ProviderController

	provider providers.AssistantProvider
	entered  chan struct{}
	release  chan struct{}

	mx        sync.Mutex
	templates []string
}

func (p *lifecycleProviders) NewAssistantProvider(
	_ context.Context, _ provider.ProviderName, _ templates.Prompter, _ tools.FlowToolsExecutor,
	_, _, _ int64, _, _, tcIDTemplate string, _ providers.StreamMessageHandler,
) (providers.AssistantProvider, error) {
	p.mx.Lock()
	p.templates = append(p.templates, tcIDTemplate)
	p.mx.Unlock()

	if p.entered != nil {
		close(p.entered)
		<-p.release

		return nil, errors.New("the provider went away")
	}

	return p.provider, nil
}

func (p *lifecycleProviders) LoadAssistantProvider(
	context.Context, provider.ProviderName, templates.Prompter, tools.FlowToolsExecutor,
	int64, int64, int64, string, string, string, string, providers.StreamMessageHandler,
) (providers.AssistantProvider, error) {
	return p.provider, nil
}

func (p *lifecycleProviders) GraphitiClient() *graphiti.Client { return nil }

func lifecycleAssistantCtx(q database.Querier, provs providers.ProviderController) newAssistantWorkerCtx {
	return newAssistantWorkerCtx{
		userID:    7,
		flowID:    42,
		input:     "run the scan",
		prvname:   provider.ProviderName("custom"),
		prvtype:   provider.ProviderType("custom"),
		functions: &tools.Functions{},
		flowWorkerCtx: flowWorkerCtx{
			db:    q,
			cfg:   &config.Config{},
			provs: provs,
			subs:  &cascadeFakeSubscriptions{pub: &cascadeFakePublisher{}},
			flowProviderControllers: flowProviderControllers{
				aslc: &lifecycleLogController{log: &lifecycleAssistantLog{}},
				alc:  lifecycleWorkerControllers{},
				mlc:  lifecycleWorkerControllers{},
				slc:  lifecycleWorkerControllers{},
				tlc:  lifecycleWorkerControllers{},
				vslc: lifecycleWorkerControllers{},
				tclc: lifecycleWorkerControllers{},
				sc:   lifecycleWorkerControllers{},
			},
		},
	}
}

var errRowsRefused = errors.New("dial tcp: connect: connection refused")

type runRows struct {
	flow     database.FlowStatus
	task     database.TaskStatus
	subtasks map[int64]database.SubtaskStatus
}

// runRowsDB holds the rows a real run reads and writes, and plans as the SQL does: created or waiting.
type runRowsDB struct {
	database.Querier

	mx          sync.Mutex
	rows        runRows
	reports     []string
	statements  []string
	isDown      bool
	goesDownAt  string
	refusals    map[string]int
	onStatement func(ctx context.Context, name string)
}

func newRunRowsDB(ids ...int64) *runRowsDB {
	db := &runRowsDB{
		rows: runRows{
			flow:     database.FlowStatusWaiting,
			task:     database.TaskStatusWaiting,
			subtasks: map[int64]database.SubtaskStatus{},
		},
		refusals: map[string]int{},
	}
	for _, id := range ids {
		db.rows.subtasks[id] = database.SubtaskStatusCreated
	}

	return db
}

func (d *runRowsDB) enter(ctx context.Context, name string) error {
	d.mx.Lock()
	hook := d.onStatement
	d.mx.Unlock()

	if hook != nil {
		hook(ctx, name)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	d.mx.Lock()
	defer d.mx.Unlock()

	d.statements = append(d.statements, name)
	if name == d.goesDownAt {
		d.isDown = true
	}
	if d.isDown {
		return errRowsRefused
	}
	if d.refusals[name] > 0 {
		d.refusals[name]--
		return errRowsRefused
	}

	return nil
}

func (d *runRowsDB) listed(isListed func(database.SubtaskStatus) bool) []database.Subtask {
	rows := []database.Subtask{}
	for _, id := range slices.Sorted(maps.Keys(d.rows.subtasks)) {
		if isListed(d.rows.subtasks[id]) {
			rows = append(rows, database.Subtask{ID: id, TaskID: 11, Status: d.rows.subtasks[id]})
		}
	}

	return rows
}

func (d *runRowsDB) GetTaskPlannedSubtasks(ctx context.Context, _ int64) ([]database.Subtask, error) {
	if err := d.enter(ctx, "GetTaskPlannedSubtasks"); err != nil {
		return nil, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	return d.listed(func(status database.SubtaskStatus) bool {
		return status == database.SubtaskStatusCreated || status == database.SubtaskStatusWaiting
	}), nil
}

func (d *runRowsDB) GetTaskSubtasks(ctx context.Context, _ int64) ([]database.Subtask, error) {
	if err := d.enter(ctx, "GetTaskSubtasks"); err != nil {
		return nil, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	return d.listed(func(database.SubtaskStatus) bool { return true }), nil
}

func (d *runRowsDB) GetSubtask(ctx context.Context, id int64) (database.Subtask, error) {
	if err := d.enter(ctx, "GetSubtask"); err != nil {
		return database.Subtask{}, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	status, ok := d.rows.subtasks[id]
	if !ok {
		return database.Subtask{}, sql.ErrNoRows
	}

	return database.Subtask{ID: id, TaskID: 11, Status: status}, nil
}

func (d *runRowsDB) UpdateSubtaskStatus(
	ctx context.Context, arg database.UpdateSubtaskStatusParams,
) (database.Subtask, error) {
	if err := d.enter(ctx, "UpdateSubtaskStatus:"+string(arg.Status)); err != nil {
		return database.Subtask{}, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	d.rows.subtasks[arg.ID] = arg.Status

	return database.Subtask{ID: arg.ID, Status: arg.Status}, nil
}

func (d *runRowsDB) UpdateTaskStatus(ctx context.Context, arg database.UpdateTaskStatusParams) (database.Task, error) {
	if err := d.enter(ctx, "UpdateTaskStatus:"+string(arg.Status)); err != nil {
		return database.Task{}, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	d.rows.task = arg.Status

	return database.Task{ID: arg.ID, Status: arg.Status}, nil
}

func (d *runRowsDB) UpdateTaskResult(ctx context.Context, arg database.UpdateTaskResultParams) (database.Task, error) {
	if err := d.enter(ctx, "UpdateTaskResult"); err != nil {
		return database.Task{}, err
	}

	return database.Task{ID: arg.ID}, nil
}

func (d *runRowsDB) GetTask(ctx context.Context, id int64) (database.Task, error) {
	if err := d.enter(ctx, "GetTask"); err != nil {
		return database.Task{}, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	return database.Task{ID: id, Status: d.rows.task}, nil
}

func (d *runRowsDB) CreateTask(ctx context.Context, arg database.CreateTaskParams) (database.Task, error) {
	if err := d.enter(ctx, "CreateTask"); err != nil {
		return database.Task{}, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	d.rows.task = arg.Status

	return database.Task{ID: 11, FlowID: arg.FlowID, Status: arg.Status, Title: arg.Title}, nil
}

func (d *runRowsDB) CreateSubtask(ctx context.Context, arg database.CreateSubtaskParams) (database.Subtask, error) {
	if err := d.enter(ctx, "CreateSubtask"); err != nil {
		return database.Subtask{}, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	id := int64(31 + len(d.rows.subtasks))
	d.rows.subtasks[id] = arg.Status

	return database.Subtask{ID: id, TaskID: arg.TaskID, Status: arg.Status}, nil
}

func (d *runRowsDB) GetFlow(ctx context.Context, id int64) (database.Flow, error) {
	if err := d.enter(ctx, "GetFlow"); err != nil {
		return database.Flow{}, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	return database.Flow{ID: id, Status: d.rows.flow}, nil
}

func (d *runRowsDB) GetFlowTasks(ctx context.Context, _ int64) ([]database.Task, error) {
	if err := d.enter(ctx, "GetFlowTasks"); err != nil {
		return nil, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	return []database.Task{{ID: 11, Status: d.rows.task}}, nil
}

func (d *runRowsDB) GetFlowAssistants(ctx context.Context, _ int64) ([]database.Assistant, error) {
	return nil, d.enter(ctx, "GetFlowAssistants")
}

func (d *runRowsDB) GetUserFlow(ctx context.Context, arg database.GetUserFlowParams) (database.Flow, error) {
	if err := d.enter(ctx, "GetUserFlow"); err != nil {
		return database.Flow{}, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	return database.Flow{ID: arg.ID, Status: d.rows.flow}, nil
}

func (d *runRowsDB) UpdateFlowStatus(ctx context.Context, arg database.UpdateFlowStatusParams) (database.Flow, error) {
	if err := d.enter(ctx, "UpdateFlowStatus:"+string(arg.Status)); err != nil {
		return database.Flow{}, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	d.rows.flow = arg.Status

	return database.Flow{ID: arg.ID, Status: arg.Status}, nil
}

func (d *runRowsDB) GetFlowContainers(ctx context.Context, _ int64) ([]database.Container, error) {
	return nil, d.enter(ctx, "GetFlowContainers")
}

func (d *runRowsDB) CreateMsgLog(ctx context.Context, arg database.CreateMsgLogParams) (database.Msglog, error) {
	if err := d.enter(ctx, "CreateMsgLog"); err != nil {
		return database.Msglog{}, err
	}

	return database.Msglog{ID: 1, Type: arg.Type, Message: arg.Message}, nil
}

func (d *runRowsDB) CreateResultMsgLog(
	ctx context.Context, arg database.CreateResultMsgLogParams,
) (database.Msglog, error) {
	if err := d.enter(ctx, "CreateResultMsgLog"); err != nil {
		return database.Msglog{}, err
	}
	d.mx.Lock()
	defer d.mx.Unlock()

	d.reports = append(d.reports, arg.Result)

	return database.Msglog{ID: 1, Type: arg.Type, Message: arg.Message, Result: arg.Result}, nil
}

func (d *runRowsDB) status(id int64) database.SubtaskStatus {
	d.mx.Lock()
	defer d.mx.Unlock()

	return d.rows.subtasks[id]
}

func (d *runRowsDB) snapshot() runRows {
	d.mx.Lock()
	defer d.mx.Unlock()

	return runRows{flow: d.rows.flow, task: d.rows.task, subtasks: maps.Clone(d.rows.subtasks)}
}

func (d *runRowsDB) comesBack() {
	d.mx.Lock()
	defer d.mx.Unlock()

	d.isDown, d.goesDownAt = false, ""
}

func (d *runRowsDB) goesDown() {
	d.mx.Lock()
	defer d.mx.Unlock()

	d.isDown = true
}

func (d *runRowsDB) refuses(name string) {
	d.mx.Lock()
	defer d.mx.Unlock()

	d.refusals[name] = 1
}

func (d *runRowsDB) holds(onStatement func(ctx context.Context, name string)) {
	d.mx.Lock()
	defer d.mx.Unlock()

	d.onStatement = onStatement
}

func (d *runRowsDB) count(name string) int {
	d.mx.Lock()
	defer d.mx.Unlock()

	return len(slices.DeleteFunc(slices.Clone(d.statements), func(statement string) bool { return statement != name }))
}

func (d *runRowsDB) recordedStatements() []string {
	d.mx.Lock()
	defer d.mx.Unlock()

	return slices.Clone(d.statements)
}

func (d *runRowsDB) recordedReports() []string {
	d.mx.Lock()
	defer d.mx.Unlock()

	return slices.Clone(d.reports)
}

// agentFakeProvider answers a real subtask worker: a gate holds the step that reaches the model until its context ends.
type agentFakeProvider struct {
	providers.FlowProvider

	mx         sync.Mutex
	ensureErrs []error
	performErr error
	performed  []int64
	chains     map[int64][]string
	onRefine   func() error

	modelGate    chan struct{}
	modelEntered chan struct{}
	enterOnce    sync.Once
}

func (p *agentFakeProvider) reachModel(ctx context.Context) error {
	if p.modelGate == nil {
		return ctx.Err()
	}
	p.enterOnce.Do(func() { close(p.modelEntered) })
	select {
	case <-p.modelGate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *agentFakeProvider) GetTaskTitle(ctx context.Context, _ string) (string, error) {
	return "scan the host", ctx.Err()
}

func (p *agentFakeProvider) GenerateSubtasks(ctx context.Context, _ int64) ([]tools.SubtaskInfo, error) {
	if err := p.reachModel(ctx); err != nil {
		return nil, err
	}

	return []tools.SubtaskInfo{{Title: "step", Description: "do it"}}, nil
}

func (p *agentFakeProvider) PrepareAgentChain(ctx context.Context, _, subtaskID int64) (int64, error) {
	if err := p.reachModel(ctx); err != nil {
		return 0, err
	}

	return 100 + subtaskID, nil
}

func (p *agentFakeProvider) EnsureChainConsistency(ctx context.Context, _ int64) error {
	p.mx.Lock()
	defer p.mx.Unlock()

	if len(p.ensureErrs) > 0 {
		err := p.ensureErrs[0]
		p.ensureErrs = p.ensureErrs[1:]
		return err
	}

	return ctx.Err()
}

func (p *agentFakeProvider) PerformAgentChain(ctx context.Context, _, subtaskID, _ int64) (providers.PerformResult, error) {
	if err := ctx.Err(); err != nil {
		return providers.PerformResultError, err
	}
	p.mx.Lock()
	defer p.mx.Unlock()

	if err := p.performErr; err != nil {
		p.performErr = nil
		return providers.PerformResultError, err
	}
	p.performed = append(p.performed, subtaskID)

	return providers.PerformResultDone, nil
}

func (p *agentFakeProvider) PutInputToAgentChain(ctx context.Context, chainID int64, input string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mx.Lock()
	defer p.mx.Unlock()
	p.chains[chainID] = append(p.chains[chainID], input)

	return nil
}

func (p *agentFakeProvider) RefineSubtasks(ctx context.Context, _ int64) ([]tools.SubtaskInfo, error) {
	p.mx.Lock()
	onRefine := p.onRefine
	p.onRefine = nil
	p.mx.Unlock()

	if onRefine != nil {
		return nil, onRefine()
	}

	return nil, ctx.Err()
}

func (p *agentFakeProvider) recordedRun() ([]int64, map[int64][]string) {
	p.mx.Lock()
	defer p.mx.Unlock()

	return slices.Clone(p.performed), maps.Clone(p.chains)
}

func (p *agentFakeProvider) GetTaskResult(ctx context.Context, _ int64) (*tools.TaskResult, error) {
	if err := p.reachModel(ctx); err != nil {
		return nil, err
	}
	isDone := tools.Bool(true)

	return &tools.TaskResult{Success: &isDone, Result: "report"}, nil
}

func newTaskOfRealSubtasks(db *runRowsDB, provider *agentFakeProvider, updater FlowUpdater) *taskWorker {
	if provider.chains == nil {
		provider.chains = map[int64][]string{}
	}
	pub := &cascadeFakePublisher{}
	taskCtx := &TaskContext{TaskID: 11, FlowContext: FlowContext{
		DB: db, FlowID: 7, Publisher: pub, MsgLog: NewFlowMsgLogWorker(db, 7, pub), Provider: provider,
	}}

	return &taskWorker{mx: &sync.RWMutex{}, stc: NewSubtaskController(taskCtx), updater: updater, taskCtx: taskCtx}
}

func newBareFlowWorker(q database.Querier, tc TaskController) *flowWorker {
	pub := &cascadeFakePublisher{}
	ctx, cancel := context.WithCancel(context.Background())

	return &flowWorker{
		tc:      tc,
		wg:      &sync.WaitGroup{},
		aws:     map[int64]AssistantWorker{},
		awsMX:   &sync.Mutex{},
		ctx:     ctx,
		cancel:  cancel,
		taskCCH: make(chan struct{}),
		input:   make(chan flowInput),
		flowCtx: &FlowContext{DB: q, FlowID: reservedFlowID, Publisher: pub, MsgLog: NewFlowMsgLogWorker(q, reservedFlowID, pub)},
		logger:  logrus.WithField("flow_id", reservedFlowID),
	}
}

func startAssistantTurn(id int64, q database.Querier, turn func(ctx context.Context)) *assistantWorker {
	ctx, cancel := context.WithCancel(context.Background())
	aw := &assistantWorker{
		id: id, flowID: reservedFlowID, db: q, pub: &cascadeFakePublisher{}, wg: &sync.WaitGroup{},
		ctx: ctx, cancel: cancel, logger: logrus.WithField("assistant_id", id),
	}
	aw.wg.Add(1)
	go func() {
		defer aw.wg.Done()
		turn(ctx)
	}()

	return aw
}

func startFlowWorker(t *testing.T, fw *flowWorker) {
	t.Helper()

	fw.wg.Add(1)
	go fw.worker()
	t.Cleanup(func() {
		fw.cancel()
		stopped := make(chan struct{})
		go func() {
			fw.wg.Wait()
			close(stopped)
		}()
		controllerReceive(t, stopped, "the flow worker to stop")
	})
}

// generatorFakeQuerier fails its writes once the context is done, the way pgx does.
type generatorFakeQuerier struct {
	database.Querier

	taskStatus    []database.UpdateTaskStatusParams
	failedResults []string
	subtasks      []database.Subtask
	subtasksErr   error
	subtaskLimit  int
}

func (q *generatorFakeQuerier) CreateTask(ctx context.Context, arg database.CreateTaskParams) (database.Task, error) {
	if err := ctx.Err(); err != nil {
		return database.Task{}, err
	}

	return database.Task{ID: 5, Status: arg.Status, Title: arg.Title}, nil
}

func (q *generatorFakeQuerier) UpdateTaskStatus(
	ctx context.Context, arg database.UpdateTaskStatusParams,
) (database.Task, error) {
	if err := ctx.Err(); err != nil {
		return database.Task{}, err
	}
	q.taskStatus = append(q.taskStatus, arg)

	return database.Task{ID: arg.ID, Status: arg.Status}, nil
}

func (q *generatorFakeQuerier) UpdateTaskFailedResult(
	ctx context.Context, arg database.UpdateTaskFailedResultParams,
) (database.Task, error) {
	if err := ctx.Err(); err != nil {
		return database.Task{}, err
	}
	q.taskStatus = append(q.taskStatus, database.UpdateTaskStatusParams{Status: database.TaskStatusFailed, ID: arg.ID})
	q.failedResults = append(q.failedResults, arg.Result)

	return database.Task{ID: arg.ID, Status: database.TaskStatusFailed, Result: arg.Result}, nil
}

func (q *generatorFakeQuerier) CreateSubtask(
	ctx context.Context, arg database.CreateSubtaskParams,
) (database.Subtask, error) {
	if err := ctx.Err(); err != nil {
		return database.Subtask{}, err
	}
	if q.subtaskLimit > 0 && len(q.subtasks) == q.subtaskLimit {
		return database.Subtask{}, errors.New("subtask row rejected")
	}
	subtask := database.Subtask{
		ID: int64(len(q.subtasks) + 1), TaskID: arg.TaskID, Status: arg.Status,
		Title: arg.Title, Description: arg.Description,
	}
	q.subtasks = append(q.subtasks, subtask)

	return subtask, nil
}

func (q *generatorFakeQuerier) DeleteSubtasks(ctx context.Context, ids []int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.subtasks = slices.DeleteFunc(q.subtasks, func(subtask database.Subtask) bool {
		return slices.Contains(ids, subtask.ID)
	})

	return nil
}

func (q *generatorFakeQuerier) GetTaskSubtasks(context.Context, int64) ([]database.Subtask, error) {
	if q.subtasksErr != nil {
		return nil, q.subtasksErr
	}

	return q.subtasks, nil
}

type generatorFakeMsgLog struct {
	FlowMsgLogWorker

	err error
}

func (m generatorFakeMsgLog) PutTaskMsg(ctx context.Context, _ database.MsglogType, _ int64, _, _ string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	return 1, m.err
}

// generatorFakeProvider plans task 5's subtasks; with cancel set its user stops it mid-generation.
type generatorFakeProvider struct {
	providers.FlowProvider

	plan      []tools.SubtaskInfo
	err       error
	cancel    context.CancelFunc
	refined   []tools.SubtaskInfo
	refineErr error
}

func (generatorFakeProvider) GetTaskTitle(context.Context, string) (string, error) {
	return "generated title", nil
}

func (p generatorFakeProvider) GenerateSubtasks(ctx context.Context, _ int64) ([]tools.SubtaskInfo, error) {
	if p.cancel != nil {
		p.cancel()
		if p.err != nil {
			return nil, p.err
		}

		return nil, ctx.Err()
	}

	return p.plan, p.err
}

func (p generatorFakeProvider) RefineSubtasks(context.Context, int64) ([]tools.SubtaskInfo, error) {
	return p.refined, p.refineErr
}
