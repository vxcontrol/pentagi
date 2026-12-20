package processor

import (
	"context"
	"errors"
	"sync"

	"pentagi/cmd/installer/checker"
	"pentagi/cmd/installer/files"
	"pentagi/cmd/installer/state"
	"pentagi/cmd/installer/wizard/terminal"
)

type ProductStack string

const (
	ProductStackPentagi       ProductStack = "pentagi"
	ProductStackGraphiti      ProductStack = "graphiti"
	ProductStackLangfuse      ProductStack = "langfuse"
	ProductStackObservability ProductStack = "observability"
	ProductStackCompose       ProductStack = "compose"
	ProductStackWorker        ProductStack = "worker"
	ProductStackInstaller     ProductStack = "installer"
	ProductStackAll           ProductStack = "all"
)

type ProcessorOperation string

const (
	ProcessorOperationApplyChanges  ProcessorOperation = "apply_changes"
	ProcessorOperationCheckFiles    ProcessorOperation = "check_files"
	ProcessorOperationFactoryReset  ProcessorOperation = "factory_reset"
	ProcessorOperationInstall       ProcessorOperation = "install"
	ProcessorOperationUpdate        ProcessorOperation = "update"
	ProcessorOperationDownload      ProcessorOperation = "download"
	ProcessorOperationRemove        ProcessorOperation = "remove"
	ProcessorOperationPurge         ProcessorOperation = "purge"
	ProcessorOperationStart         ProcessorOperation = "start"
	ProcessorOperationStop          ProcessorOperation = "stop"
	ProcessorOperationRestart       ProcessorOperation = "restart"
	ProcessorOperationResetPassword ProcessorOperation = "reset_password"
)

type ProductDockerNetwork string

const (
	ProductDockerNetworkPentagi       ProductDockerNetwork = "pentagi-network"
	ProductDockerNetworkObservability ProductDockerNetwork = "observability-network"
	ProductDockerNetworkLangfuse      ProductDockerNetwork = "langfuse-network"
)

type FilesCheckResult map[string]files.FileStatus

// ErrChangesPending refuses a factory reset or a purge of everything while edits are staged:
// the data directory and the worker daemon it acts on are read from the staged view, and a
// staged value names what the installation has never used.
var ErrChangesPending = errors.New("apply or reset the pending changes first (Apply Changes)")

// FactoryResetPlan counts what a factory reset, or a purge of everything, deletes from the
// installation as it runs. A count of -1 was not taken.
type FactoryResetPlan struct {
	WorkerContainers int // -1: the worker Docker daemon does not answer
	WorkerVolumes    int
	DataFlows        int      // -1: not counted, DataUncounted says why
	DataEntries      int      // the server's other entries; in a volume, every other entry
	DataForeign      []string // entries of the host directory that are not the server's and stay, sorted
	DataUncounted    string
	DataHostDir      string // the host directory the server's entries go from; empty for a volume
	DataKept         string // why the host directory is left as it is
	WorkDirKept      bool   // DOCKER_WORK_DIR is set: worker files in that host directory stay
}

type Processor interface {
	ApplyChanges(ctx context.Context, opts ...OperationOption) error
	CheckFiles(ctx context.Context, stack ProductStack, opts ...OperationOption) (FilesCheckResult, error)
	FactoryReset(ctx context.Context, opts ...OperationOption) error
	Install(ctx context.Context, opts ...OperationOption) error
	Update(ctx context.Context, stack ProductStack, opts ...OperationOption) error
	Download(ctx context.Context, stack ProductStack, opts ...OperationOption) error
	Remove(ctx context.Context, stack ProductStack, opts ...OperationOption) error
	Purge(ctx context.Context, stack ProductStack, opts ...OperationOption) error
	Start(ctx context.Context, stack ProductStack, opts ...OperationOption) error
	Stop(ctx context.Context, stack ProductStack, opts ...OperationOption) error
	Restart(ctx context.Context, stack ProductStack, opts ...OperationOption) error
	ResetPassword(ctx context.Context, stack ProductStack, opts ...OperationOption) error

	// InstallerPackage describes the installer build on offer without downloading it.
	InstallerPackage(ctx context.Context) (*InstallerPackage, error)
	// FactoryResetPlan counts what a factory reset or a purge of everything deletes; it
	// answers ErrChangesPending while edits are staged.
	FactoryResetPlan(ctx context.Context) (*FactoryResetPlan, error)
}

// WithForce skips validation checks and attempts maximum operations
func WithForce() OperationOption {
	return func(c *operationState) { c.force = true }
}

func WithTerminal(term terminal.Terminal) OperationOption {
	return func(c *operationState) {
		if term != nil {
			c.terminal = term
		}
	}
}

// WithPasswordValue sets password value for reset password operation
func WithPasswordValue(password string) OperationOption {
	return func(c *operationState) {
		c.passwordValue = password
	}
}

// internal interfaces for specialized operations
type fileSystemOperations interface {
	ensureStackIntegrity(ctx context.Context, stack ProductStack, state *operationState) error
	verifyStackIntegrity(ctx context.Context, stack ProductStack, state *operationState) error
	cleanupStackFiles(ctx context.Context, stack ProductStack, state *operationState) error
	checkStackIntegrity(ctx context.Context, stack ProductStack) (FilesCheckResult, error)
}

type dockerOperations interface {
	pullWorkerImage(ctx context.Context, state *operationState) error
	pullDefaultImage(ctx context.Context, state *operationState) error
	removeWorkerContainers(ctx context.Context, state *operationState) error
	removeWorkerImages(ctx context.Context, state *operationState) error
	purgeWorkerImages(ctx context.Context, state *operationState) error
	ensureMainDockerNetworks(ctx context.Context, state *operationState) error
	removeMainDockerNetwork(ctx context.Context, state *operationState, name string) error
	removeMainImages(ctx context.Context, state *operationState, images []string) error
	removeWorkerVolumes(ctx context.Context, state *operationState) error
	helperImage(ctx context.Context) string
	wipeServerData(ctx context.Context, state *operationState, image string) error
	factoryResetPlan(ctx context.Context) FactoryResetPlan
}

type composeOperations interface {
	startStack(ctx context.Context, stack ProductStack, state *operationState) error
	stopStack(ctx context.Context, stack ProductStack, state *operationState) error
	restartStack(ctx context.Context, stack ProductStack, state *operationState) error
	updateStack(ctx context.Context, stack ProductStack, state *operationState) error
	downloadStack(ctx context.Context, stack ProductStack, state *operationState) error
	removeStack(ctx context.Context, stack ProductStack, state *operationState) error
	purgeStack(ctx context.Context, stack ProductStack, state *operationState) error
	purgeImagesStack(ctx context.Context, stack ProductStack, state *operationState) error
	performStackCommand(ctx context.Context, stack ProductStack, state *operationState, args ...string) error
	determineComposeFile(stack ProductStack) (string, error)
}

type updateOperations interface {
	checkUpdates(ctx context.Context, state *operationState) error
	downloadInstaller(ctx context.Context, state *operationState) error
	updateInstaller(ctx context.Context, state *operationState) error
	removeInstaller(ctx context.Context, state *operationState) error
	installerPackage(ctx context.Context) (*InstallerPackage, error)
	updateJaegerPlugin(ctx context.Context, state *operationState) (bool, error)
}

type processor struct {
	mu      *sync.Mutex
	state   state.State
	checker *checker.CheckResult
	files   files.Files

	// internal operation handlers
	fsOps      fileSystemOperations
	dockerOps  dockerOperations
	composeOps composeOperations
	updateOps  updateOperations
}

func NewProcessor(state state.State, checker *checker.CheckResult, files files.Files) Processor {
	p := &processor{
		mu:      &sync.Mutex{},
		state:   state,
		checker: checker,
		files:   files,
	}

	// initialize operation handlers with processor instance
	p.fsOps = newFileSystemOperations(p)
	p.dockerOps = newDockerOperations(p)
	p.composeOps = newComposeOperations(p)
	p.updateOps = newUpdateOperations(p)

	return p
}

func (p *processor) ApplyChanges(ctx context.Context, opts ...OperationOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationApplyChanges))
	return p.applyChanges(ctx, newOperationState(opts))
}

func (p *processor) CheckFiles(ctx context.Context, stack ProductStack, opts ...OperationOption) (FilesCheckResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationCheckFiles))
	return p.checkFiles(ctx, stack, newOperationState(opts))
}

func (p *processor) FactoryReset(ctx context.Context, opts ...OperationOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationFactoryReset))
	return p.factoryReset(ctx, newOperationState(opts))
}

func (p *processor) Install(ctx context.Context, opts ...OperationOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationInstall))
	return p.install(ctx, newOperationState(opts))
}

func (p *processor) Update(ctx context.Context, stack ProductStack, opts ...OperationOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationUpdate))
	return p.update(ctx, stack, newOperationState(opts))
}

func (p *processor) Download(ctx context.Context, stack ProductStack, opts ...OperationOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationDownload))
	return p.download(ctx, stack, newOperationState(opts))
}

func (p *processor) Remove(ctx context.Context, stack ProductStack, opts ...OperationOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationRemove))
	return p.remove(ctx, stack, newOperationState(opts))
}

func (p *processor) Purge(ctx context.Context, stack ProductStack, opts ...OperationOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationPurge))
	return p.purge(ctx, stack, newOperationState(opts))
}

func (p *processor) Start(ctx context.Context, stack ProductStack, opts ...OperationOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationStart))
	return p.start(ctx, stack, newOperationState(opts))
}

func (p *processor) Stop(ctx context.Context, stack ProductStack, opts ...OperationOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationStop))
	return p.stop(ctx, stack, newOperationState(opts))
}

func (p *processor) Restart(ctx context.Context, stack ProductStack, opts ...OperationOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationRestart))
	return p.restart(ctx, stack, newOperationState(opts))
}

func (p *processor) ResetPassword(ctx context.Context, stack ProductStack, opts ...OperationOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	opts = append(opts, withContext(ctx), withOperation(ProcessorOperationResetPassword))
	return p.resetPassword(ctx, stack, newOperationState(opts))
}

// InstallerPackage asks the update server what it offers for this host.
//
// It takes the same lock as the operations even though it changes nothing: the answer is
// remembered for the download that follows, and the download runs under this lock.
func (p *processor) InstallerPackage(ctx context.Context) (*InstallerPackage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.updateOps.installerPackage(ctx)
}

func (p *processor) FactoryResetPlan(ctx context.Context) (*FactoryResetPlan, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.state.IsDirty() {
		return nil, ErrChangesPending
	}
	plan := p.dockerOps.factoryResetPlan(ctx)
	if v, _ := p.state.GetVar("DOCKER_WORK_DIR"); v.Value != "" {
		plan.WorkDirKept = true
	}
	return &plan, nil
}
