package processor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"pentagi/cmd/installer/checker"
	"pentagi/pkg/docker"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

type dockerOperationsImpl struct {
	processor *processor
}

func newDockerOperations(p *processor) dockerOperations {
	return &dockerOperationsImpl{processor: p}
}

func (d *dockerOperationsImpl) pullWorkerImage(ctx context.Context, state *operationState) error {
	return d.pullImage(ctx, state, d.getWorkerImageName())
}

func (d *dockerOperationsImpl) pullDefaultImage(ctx context.Context, state *operationState) error {
	return d.pullImage(ctx, state, d.getDefaultImageName())
}

func (d *dockerOperationsImpl) pullImage(ctx context.Context, state *operationState, name string) error {
	d.processor.appendLog(fmt.Sprintf(MsgPullingImage, name), ProductStackWorker, state)

	cmd := exec.CommandContext(ctx, "docker", "pull", name)
	cmd.Env = d.getWorkerDockerEnv()

	if err := d.processor.runCommand(cmd, ProductStackWorker, state); err != nil {
		d.processor.appendLog(fmt.Sprintf(MsgImagePullFailed, name, err), ProductStackWorker, state)
		return fmt.Errorf("failed to pull image %s: %w", name, err)
	}

	d.processor.appendLog(fmt.Sprintf(MsgImagePullCompleted, name), ProductStackWorker, state)
	return nil
}

// workerNames match this installation's sandboxes, tools.PrimaryTerminalName under its
// tenant prefix, and the volumes the server creates for them; nothing of another tenant, of
// the compose stacks or of a name that merely starts the same way.
func (d *dockerOperationsImpl) workerNames() (containerName, volumeName *regexp.Regexp) {
	stem := `^` + regexp.QuoteMeta(d.tenantPrefix()+docker.PrimaryTerminalNamePrefix) + `[0-9]+`
	return regexp.MustCompile(stem + `$`), regexp.MustCompile(stem + regexp.QuoteMeta(docker.WorkerVolumeNameSuffix) + `$`)
}

// workerTargets lists the worker containers and volumes a factory reset or a purge removes,
// so the count shown before and the removal share one rule.
func (d *dockerOperationsImpl) workerTargets(ctx context.Context, cli *client.Client) (containers, volumes []string, err error) {
	containerName, volumeName := d.workerNames()
	listed, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list worker containers: %w", err)
	}
	for _, c := range listed.Items {
		// The daemon reports names with a leading slash.
		if slices.ContainsFunc(c.Names, func(name string) bool {
			return containerName.MatchString(strings.TrimPrefix(name, "/"))
		}) {
			containers = append(containers, c.ID)
		}
	}
	vols, err := cli.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list worker volumes: %w", err)
	}
	for _, v := range vols.Items {
		if volumeName.MatchString(v.Name) {
			volumes = append(volumes, v.Name)
		}
	}
	return containers, volumes, nil
}

func (d *dockerOperationsImpl) removeWorkerContainers(ctx context.Context, state *operationState) error {
	cli, err := d.createWorkerDockerClient()
	if err != nil {
		return fmt.Errorf("failed to create docker client: %w", err)
	}
	defer cli.Close()

	d.processor.appendLog(MsgRemovingWorkerContainers, ProductStackWorker, state)

	containers, _, err := d.workerTargets(ctx, cli)
	if err != nil {
		return err
	}
	if len(containers) == 0 {
		d.processor.appendLog(MsgNoWorkerContainersFound, ProductStackWorker, state)
		return nil
	}

	// Removed by force without a stop first: a worker's PID 1 ignores SIGTERM, so a stop
	// waits out its whole timeout for every worker.
	for _, id := range containers {
		d.processor.appendLog(fmt.Sprintf(MsgRemovingContainer, id[:min(12, len(id))]), ProductStackWorker, state)
		if _, err := cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("failed to remove worker container %s: %w", id, err)
		}
		d.processor.appendLog(fmt.Sprintf(MsgContainerRemoved, id[:min(12, len(id))]), ProductStackWorker, state)
	}

	d.processor.appendLog(fmt.Sprintf(MsgWorkerContainersRemoved, len(containers)), ProductStackWorker, state)
	return nil
}

func (d *dockerOperationsImpl) removeWorkerImages(ctx context.Context, state *operationState) error {
	return d.removeImages(ctx, state, client.ImageRemoveOptions{
		Force:         false,
		PruneChildren: false,
	})
}

func (d *dockerOperationsImpl) purgeWorkerImages(ctx context.Context, state *operationState) error {
	return d.removeImages(ctx, state, client.ImageRemoveOptions{
		Force:         true,
		PruneChildren: true,
	})
}

func (d *dockerOperationsImpl) removeImages(
	ctx context.Context, state *operationState, options client.ImageRemoveOptions,
) error {
	if err := d.removeWorkerContainers(ctx, state); err != nil {
		return err
	}

	cli, err := d.createWorkerDockerClient()
	if err != nil {
		return fmt.Errorf("failed to create docker client: %w", err)
	}
	defer cli.Close()

	for _, imageName := range []string{d.getWorkerImageName(), d.getDefaultImageName()} {
		d.processor.appendLog(fmt.Sprintf(MsgRemovingImage, imageName), ProductStackWorker, state)

		if _, err := cli.ImageRemove(ctx, imageName, options); err != nil {
			if !cerrdefs.IsNotFound(err) {
				return fmt.Errorf("failed to remove image %s: %w", imageName, err)
			} else {
				d.processor.appendLog(fmt.Sprintf(MsgImageNotFound, imageName), ProductStackWorker, state)
			}
		} else {
			d.processor.appendLog(fmt.Sprintf(MsgImageRemoved, imageName), ProductStackWorker, state)
		}
	}

	d.processor.appendLog(MsgWorkerImagesRemoveCompleted, ProductStackWorker, state)
	return nil
}

// createMainDockerClient creates docker client for the main stack (non-worker) using current process env
func (d *dockerOperationsImpl) createMainDockerClient() (*client.Client, error) {
	return client.New(client.FromEnv)
}

// checkMainDockerNetwork returns true if a docker network with given name exists
func (d *dockerOperationsImpl) checkMainDockerNetwork(ctx context.Context, cli *client.Client, name string) (bool, error) {
	nets, err := cli.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return false, fmt.Errorf("failed to list docker networks: %w", err)
	}
	for _, n := range nets.Items {
		if n.Name == name {
			return true, nil
		}
	}
	return false, nil
}

// createMainDockerNetwork creates a docker network with given name if it does not exist
func (d *dockerOperationsImpl) createMainDockerNetwork(ctx context.Context, cli *client.Client, state *operationState, name string) error {
	exists, err := d.checkMainDockerNetwork(ctx, cli, name)
	if err != nil {
		return err
	}
	if exists {
		// inspect to validate labels
		inspectResult, err := cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
		if err == nil {
			nw := inspectResult.Network
			wantProject := ""
			if envPath := d.processor.state.GetEnvPath(); envPath != "" {
				wantProject = filepath.Base(filepath.Dir(envPath))
			}
			hasComposeLabel := nw.Labels["com.docker.compose.network"] == name
			projectMatches := wantProject == "" || nw.Labels["com.docker.compose.project"] == wantProject
			if hasComposeLabel && projectMatches {
				d.processor.appendLog(fmt.Sprintf(MsgDockerNetworkExists, name), ProductStackInstaller, state)
				return nil
			}
			// if labels incorrect and network has no containers attached, recreate with correct labels
			if len(nw.Containers) > 0 {
				d.processor.appendLog(fmt.Sprintf(MsgDockerNetworkInUse, name), ProductStackInstaller, state)
				return nil
			}
			d.processor.appendLog(fmt.Sprintf(MsgRecreatingDockerNetwork, name), ProductStackInstaller, state)
			if _, err := cli.NetworkRemove(ctx, nw.ID, client.NetworkRemoveOptions{}); err != nil {
				d.processor.appendLog(fmt.Sprintf(MsgDockerNetworkRemoveFailed, name, err), ProductStackInstaller, state)
				return fmt.Errorf("failed to remove network %s: %w", name, err)
			}
			d.processor.appendLog(fmt.Sprintf(MsgDockerNetworkRemoved, name), ProductStackInstaller, state)
		}
	}
	d.processor.appendLog(fmt.Sprintf(MsgCreatingDockerNetwork, name), ProductStackInstaller, state)
	// mimic docker compose-created network by setting compose labels
	// project name: derived from working directory of env file (same as compose default)
	projectName := ""
	if envPath := d.processor.state.GetEnvPath(); envPath != "" {
		projectName = filepath.Base(filepath.Dir(envPath))
	}
	labels := map[string]string{
		"com.docker.compose.network": name,
	}
	if projectName != "" {
		labels["com.docker.compose.project"] = projectName
	}
	// driver: bridge (compose default for local networks)
	_, err = cli.NetworkCreate(ctx, name, client.NetworkCreateOptions{
		Driver: "bridge",
		Labels: labels,
	})
	if err != nil {
		d.processor.appendLog(fmt.Sprintf(MsgDockerNetworkCreateFailed, name, err), ProductStackInstaller, state)
		return fmt.Errorf("failed to create network %s: %w", name, err)
	}
	d.processor.appendLog(fmt.Sprintf(MsgDockerNetworkCreated, name), ProductStackInstaller, state)
	return nil
}

// ensureMainDockerNetworks ensures all required networks for main stacks exist
func (d *dockerOperationsImpl) ensureMainDockerNetworks(ctx context.Context, state *operationState) error {
	d.processor.appendLog(MsgEnsuringDockerNetworks, ProductStackInstaller, state)
	defer d.processor.appendLog("", ProductStackInstaller, state)

	if !d.processor.checker.DockerApiAccessible {
		return fmt.Errorf("docker api is not accessible")
	}

	cli, err := d.createMainDockerClient()
	if err != nil {
		return fmt.Errorf("failed to create docker client: %w", err)
	}
	defer cli.Close()

	required := []string{
		string(ProductDockerNetworkPentagi),
		string(ProductDockerNetworkObservability),
		string(ProductDockerNetworkLangfuse),
	}

	for _, net := range required {
		if err := d.createMainDockerNetwork(ctx, cli, state, net); err != nil {
			return err
		}
	}
	return nil
}

// removeMainDockerNetwork removes a docker network by name, detaching containers if possible
func (d *dockerOperationsImpl) removeMainDockerNetwork(ctx context.Context, state *operationState, name string) error {
	if !d.processor.checker.DockerApiAccessible {
		return fmt.Errorf("docker api is not accessible")
	}

	cli, err := d.createMainDockerClient()
	if err != nil {
		return fmt.Errorf("failed to create docker client: %w", err)
	}
	defer cli.Close()

	// try inspect; if not found just return
	inspectResult, err := cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err != nil {
		return nil
	}

	// attempt to disconnect all containers first (best effort)
	nw := inspectResult.Network
	for id := range nw.Containers {
		_, _ = cli.NetworkDisconnect(ctx, nw.ID, client.NetworkDisconnectOptions{
			Container: id,
			Force:     true,
		})
	}

	if _, err := cli.NetworkRemove(ctx, nw.ID, client.NetworkRemoveOptions{}); err != nil {
		return err
	}
	d.processor.appendLog(fmt.Sprintf(MsgDockerNetworkRemoved, name), ProductStackInstaller, state)
	return nil
}

// removeMainImages removes a list of images from main docker daemon
func (d *dockerOperationsImpl) removeMainImages(ctx context.Context, state *operationState, images []string) error {
	if !d.processor.checker.DockerApiAccessible {
		return fmt.Errorf("docker api is not accessible")
	}

	cli, err := d.createMainDockerClient()
	if err != nil {
		return fmt.Errorf("failed to create docker client: %w", err)
	}
	defer cli.Close()

	opts := client.ImageRemoveOptions{Force: state.force, PruneChildren: state.force}
	for _, img := range images {
		if img == "" {
			continue
		}
		d.processor.appendLog(fmt.Sprintf(MsgRemovingImage, img), ProductStackInstaller, state)
		if _, err := cli.ImageRemove(ctx, img, opts); err != nil {
			if !cerrdefs.IsNotFound(err) {
				return err
			}
		}
	}
	return nil
}

// removeWorkerVolumes removes the named volumes of this installation's workers and reports
// every one it could not remove.
func (d *dockerOperationsImpl) removeWorkerVolumes(ctx context.Context, state *operationState) error {
	cli, err := d.createWorkerDockerClient()
	if err != nil {
		return fmt.Errorf("failed to create docker client: %w", err)
	}
	defer cli.Close()

	_, volumes, err := d.workerTargets(ctx, cli)
	if err != nil {
		return err
	}
	var failures []error
	for _, name := range volumes {
		if _, err := cli.VolumeRemove(ctx, name, client.VolumeRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			failures = append(failures, fmt.Errorf("volume %s: %w", name, err))
			continue
		}
		d.processor.appendLog(fmt.Sprintf(MsgWorkerVolumeRemoved, name), ProductStackWorker, state)
	}
	return errors.Join(failures...)
}

func (d *dockerOperationsImpl) createWorkerDockerClient() (*client.Client, error) {
	var opts []client.Opt

	envVar, exists := d.processor.state.GetVar(client.EnvOverrideHost)
	if exists && (envVar.Value != "" || envVar.IsChanged) {
		opts = append(opts, client.WithHost(envVar.Value))
	} else if envVar.Default != "" {
		opts = append(opts, client.WithHost(envVar.Default))
	} else if envVar := os.Getenv(client.EnvOverrideHost); envVar != "" {
		opts = append(opts, client.WithHost(envVar))
	} else {
		opts = append(opts, client.WithHostFromEnv())
	}

	type tlsConfig struct {
		certPath string
		keyPath  string
		caPath   string
	}
	getTLSConfig := func(path string) tlsConfig {
		return tlsConfig{
			certPath: filepath.Join(path, "cert.pem"),
			keyPath:  filepath.Join(path, "key.pem"),
			caPath:   filepath.Join(path, "ca.pem"),
		}
	}

	envVar, exists = d.processor.state.GetVar("PENTAGI_" + client.EnvOverrideCertPath)
	if exists && (envVar.Value != "" || envVar.IsChanged) {
		cfg := getTLSConfig(envVar.Value)
		opts = append(opts, client.WithTLSClientConfig(cfg.caPath, cfg.certPath, cfg.keyPath))
	} else if envVar.Default != "" {
		cfg := getTLSConfig(envVar.Default)
		opts = append(opts, client.WithTLSClientConfig(cfg.caPath, cfg.certPath, cfg.keyPath))
	} else {
		opts = append(opts, client.WithTLSClientConfigFromEnv())
	}

	return client.New(opts...)
}

func (d *dockerOperationsImpl) getWorkerDockerEnv() []string {
	var env []string

	envVar, exists := d.processor.state.GetVar(client.EnvOverrideHost)
	if exists && (envVar.Value != "" || envVar.IsChanged) {
		env = append(env, fmt.Sprintf("%s=%s", client.EnvOverrideHost, envVar.Value))
	} else if envVar.Default != "" {
		env = append(env, fmt.Sprintf("%s=%s", client.EnvOverrideHost, envVar.Default))
	} else if envVar := os.Getenv(client.EnvOverrideHost); envVar != "" {
		env = append(env, fmt.Sprintf("%s=%s", client.EnvOverrideHost, envVar))
	}

	envVar, exists = d.processor.state.GetVar("PENTAGI_" + client.EnvOverrideCertPath)
	if exists && (envVar.Value != "" || envVar.IsChanged) {
		env = append(env, fmt.Sprintf("%s=%s", client.EnvOverrideCertPath, envVar.Value))
	} else if envVar.Default != "" {
		env = append(env, fmt.Sprintf("%s=%s", client.EnvOverrideCertPath, envVar.Default))
	} else if envVar := os.Getenv(client.EnvOverrideCertPath); envVar != "" {
		env = append(env, fmt.Sprintf("%s=%s", client.EnvOverrideCertPath, envVar))
	}

	envVar, exists = d.processor.state.GetVar(client.EnvTLSVerify)
	if exists && (envVar.Value != "" || envVar.IsChanged) {
		env = append(env, fmt.Sprintf("%s=%s", client.EnvTLSVerify, envVar.Value))
	} else if envVar.Default != "" {
		env = append(env, fmt.Sprintf("%s=%s", client.EnvTLSVerify, envVar.Default))
	} else if envVar := os.Getenv(client.EnvTLSVerify); envVar != "" {
		env = append(env, fmt.Sprintf("%s=%s", client.EnvTLSVerify, envVar))
	}

	return env
}

// tenantPrefix returns this installation's tenant prefix ("acme-") or "" when
// TENANT_ID is unset. Every daemon-wide sweep must anchor on it so that a purge
// run for one instance cannot reach another instance's resources.
func (d *dockerOperationsImpl) tenantPrefix() string {
	envVar, exists := d.processor.state.GetVar("TENANT_ID")
	if !exists || envVar.Value == "" {
		return ""
	}
	return envVar.Value + "-"
}

func (d *dockerOperationsImpl) getWorkerImageName() string {
	envVar, exists := d.processor.state.GetVar("DOCKER_DEFAULT_IMAGE_FOR_PENTEST")
	if exists && envVar.Value != "" {
		return envVar.Value
	}
	if envVar.Default != "" {
		return envVar.Default
	}
	return "vxcontrol/kali-linux:latest"
}

func (d *dockerOperationsImpl) getDefaultImageName() string {
	envVar, exists := d.processor.state.GetVar("DOCKER_DEFAULT_IMAGE")
	if exists && envVar.Value != "" {
		return envVar.Value
	}
	if envVar.Default != "" {
		return envVar.Default
	}
	return "debian:latest"
}

// helperRemoveTimeout bounds the removal of a helper container, which runs on a context of
// its own so that a caller's expired deadline cannot leave it behind.
const helperRemoveTimeout = 30 * time.Second

// The bounds of what a helper container's output is read up to.
const (
	maxHelperStdout = 1 << 20
	maxHelperStderr = 4 << 10
)

// helperDataMount is where a helper container mounts the data directory it acts on.
const helperDataMount = "/data"

var flowEntry = regexp.MustCompile(`^flow-([0-9]+)(-data)?$`)

// helperImage is the image a helper container runs: the pentagi container's own, local while
// the container exists, else PENTAGI_IMAGE when it is local. A helper never pulls.
func (d *dockerOperationsImpl) helperImage(ctx context.Context) string {
	if !d.processor.checker.DockerApiAccessible {
		return ""
	}
	cli, err := d.createMainDockerClient()
	if err != nil {
		return ""
	}
	defer cli.Close()

	if inspected, err := cli.ContainerInspect(ctx, checker.PentagiContainerName, client.ContainerInspectOptions{}); err == nil &&
		inspected.Container.Image != "" {
		return inspected.Container.Image
	}
	image := checker.LocateServerData(d.processor.state).Image
	if _, err := cli.ImageInspect(ctx, image); err == nil {
		return image
	}
	return ""
}

// runHelper runs one command in a container of image without a network, as root so that it
// reaches what the root pentagi service wrote, and removes the container whatever happens.
// It returns stdout; a non-zero exit is an error carrying the end of stderr.
func runHelper(ctx context.Context, cli *client.Client, image string, m mount.Mount, command ...string) ([]byte, error) {
	created, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		// A set entrypoint keeps the image's own from running with the command as arguments.
		Config: &container.Config{Image: image, User: "0:0", Entrypoint: command},
		HostConfig: &container.HostConfig{
			NetworkMode: "none",
			Mounts:      []mount.Mount{m},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("helper container of %s: %w", image, err)
	}
	defer func() {
		removeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), helperRemoveTimeout)
		defer cancel()
		_, _ = cli.ContainerRemove(removeCtx, created.ID, client.ContainerRemoveOptions{Force: true})
	}()

	if _, err := cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		return nil, fmt.Errorf("start the helper container: %w", err)
	}
	waited := cli.ContainerWait(ctx, created.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	var exitCode int64
	select {
	case result := <-waited.Result:
		exitCode = result.StatusCode
	case err := <-waited.Error:
		return nil, fmt.Errorf("wait for the helper container: %w", err)
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	logs, err := cli.ContainerLogs(ctx, created.ID, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return nil, fmt.Errorf("read the helper container: %w", err)
	}
	defer logs.Close()
	var stdout, stderr boundedBuffer
	stdout.limit, stderr.limit = maxHelperStdout, maxHelperStderr
	if _, err := stdcopy.StdCopy(&stdout, &stderr, logs); err != nil {
		return nil, fmt.Errorf("read the helper container: %w", err)
	}
	if exitCode != 0 {
		return nil, fmt.Errorf("%s exited with %d: %s", strings.Join(command, " "), exitCode, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// boundedBuffer keeps the first limit bytes written to it and drops the rest without failing
// the copy, which must drain the stream to its end.
type boundedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// serverDataTarget is the host directory a factory reset or a purge empties, and the same
// directory as a helper container that mounts the data directory at helperDataMount sees it.
// A DATA_DIR below the mount empties only that subdirectory.
func serverDataTarget(data checker.ServerData) (host, inHelper string) {
	rel := strings.TrimPrefix(strings.TrimPrefix(data.Dir, checker.PentagiDataMount), "/")
	return filepath.Join(data.HostDir, filepath.FromSlash(rel)), path.Join(helperDataMount, rel)
}

// wipeServerData empties a host directory the pentagi service mounts as its data directory.
// The named volume needs nothing here: compose removes it with the stack.
func (d *dockerOperationsImpl) wipeServerData(ctx context.Context, state *operationState, image string) error {
	data := checker.LocateServerData(d.processor.state)
	if data.HostDir == "" || !data.Mounted {
		return nil
	}
	host, inHelper := serverDataTarget(data)
	if reason := refuseDataDirWipe(host, filepath.Dir(d.processor.state.GetEnvPath())); reason != "" {
		d.processor.appendLog(fmt.Sprintf(MsgDataDirKept, host, reason), ProductStackPentagi, state)
		return nil
	}
	if _, err := os.Stat(host); errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	d.processor.appendLog(fmt.Sprintf(MsgEmptyingDataDir, host), ProductStackPentagi, state)
	if image == "" {
		if err := removeEntries(host); err != nil {
			return fmt.Errorf("no local image to empty %s as root, and the installer could not: %w; delete its contents by hand", host, err)
		}
	} else {
		cli, err := d.createMainDockerClient()
		if err != nil {
			return fmt.Errorf("failed to create docker client: %w", err)
		}
		defer cli.Close()
		bind := mount.Mount{Type: mount.TypeBind, Source: data.HostDir, Target: helperDataMount}
		// -xdev keeps it off any filesystem mounted inside the directory.
		if _, err := runHelper(ctx, cli, image, bind, "find", inHelper, "-xdev", "-mindepth", "1", "-delete"); err != nil {
			return fmt.Errorf("empty %s: %w", host, err)
		}
	}
	d.processor.appendLog(fmt.Sprintf(MsgDataDirEmptied, host), ProductStackPentagi, state)
	return nil
}

func removeEntries(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var failures []error
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// refuseDataDirWipe says why a host data directory is not emptied: the root of a filesystem,
// or a directory that holds the installer's own files or a home directory, is not PentAGI's
// alone. PENTAGI_DATA_DIR=. would otherwise delete .env, the compose files and .state.
func refuseDataDirWipe(hostDir, envDir string) string {
	resolve := func(p string) string {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			return resolved
		}
		return filepath.Clean(p)
	}
	within := func(inner, outer string) bool {
		rel, err := filepath.Rel(outer, inner)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}

	dir := resolve(hostDir)
	switch {
	case filepath.Dir(dir) == dir:
		return MsgDataDirIsRoot
	case within(resolve(envDir), dir):
		return MsgDataDirHoldsInstaller
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && within(resolve(home), dir) {
		return MsgDataDirHoldsHome
	}
	return ""
}

// factoryResetPlan counts what a factory reset or a purge of everything deletes, without
// writing anything and without sizes, which over gigabytes of flows take minutes.
func (d *dockerOperationsImpl) factoryResetPlan(ctx context.Context) FactoryResetPlan {
	plan := FactoryResetPlan{WorkerContainers: -1, WorkerVolumes: -1, DataFlows: -1, DataEntries: -1}

	if cli, err := d.createWorkerDockerClient(); err == nil {
		if containers, volumes, err := d.workerTargets(ctx, cli); err == nil {
			plan.WorkerContainers, plan.WorkerVolumes = len(containers), len(volumes)
		}
		cli.Close()
	}

	data := checker.LocateServerData(d.processor.state)
	if data.HostDir != "" && data.Mounted {
		host, _ := serverDataTarget(data)
		plan.DataHostDir = host
		if reason := refuseDataDirWipe(host, filepath.Dir(d.processor.state.GetEnvPath())); reason != "" {
			plan.DataKept = reason
			return plan
		}
	}
	names, err := d.listServerData(ctx, data)
	if err != nil {
		plan.DataUncounted = err.Error()
		return plan
	}
	plan.DataFlows, plan.DataEntries = countDataEntries(names)
	return plan
}

// listServerData lists the top level of the data directory: on the host when the installer
// may read it, else through a helper container that mounts it read-only.
func (d *dockerOperationsImpl) listServerData(ctx context.Context, data checker.ServerData) ([]string, error) {
	if !data.Mounted {
		return nil, errors.New(MsgDataDirInContainer)
	}
	host, inHelper := serverDataTarget(data)
	var m mount.Mount
	if data.HostDir != "" {
		entries, err := os.ReadDir(host)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, nil
		case err == nil:
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			return names, nil
		}
		m = mount.Mount{Type: mount.TypeBind, Source: data.HostDir, Target: helperDataMount, ReadOnly: true}
	}

	if !d.processor.checker.DockerApiAccessible {
		return nil, errors.New(MsgDockerNotAccessible)
	}
	cli, err := d.createMainDockerClient()
	if err != nil {
		return nil, err
	}
	defer cli.Close()
	if data.HostDir == "" {
		// A mount of a volume that does not exist creates it.
		if _, err := cli.VolumeInspect(ctx, data.Volume, client.VolumeInspectOptions{}); cerrdefs.IsNotFound(err) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		m = mount.Mount{Type: mount.TypeVolume, Source: data.Volume, Target: helperDataMount, ReadOnly: true,
			VolumeOptions: &mount.VolumeOptions{NoCopy: true}}
	}
	image := d.helperImage(ctx)
	if image == "" {
		return nil, errors.New(MsgNoLocalHelperImage)
	}
	out, err := runHelper(ctx, cli, image, m, "ls", "-1A", inHelper)
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// countDataEntries counts the flows, a directory flow-N and its flow-N-data together, and
// every other entry of the data directory.
func countDataEntries(names []string) (flows, others int) {
	seen := make(map[string]bool)
	for _, name := range names {
		if m := flowEntry.FindStringSubmatch(name); m != nil {
			if !seen[m[1]] {
				seen[m[1]] = true
				flows++
			}
			continue
		}
		others++
	}
	return flows, others
}
