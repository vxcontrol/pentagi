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
	"reflect"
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
	device    func(fs.FileInfo) (uint64, bool) // deviceOf; a test puts an entry on another filesystem through it
}

func newDockerOperations(p *processor) dockerOperations {
	return &dockerOperationsImpl{processor: p, device: deviceOf}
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

// serverEntry matches what the server and its workers create directly under DATA_DIR, and
// nothing else: a worker's work directory flow-<N> (pkg/docker), the flow files flow-<N>-data
// (pkg/flowfiles), the resource store (pkg/resources), the browser's screenshots (pkg/tools),
// installation_id and the file it is renamed from (pkg/config). A host data directory may
// be shared with other services, so these are all a factory reset deletes from it.
var serverEntry = regexp.MustCompile(`^(flow-[0-9]+(-data)?|resources|screenshots|installation_id|` +
	`\.installation_id-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.tmp)$`)

// wipeScript deletes the entries named after the directory $1 as root inside a helper
// container, and prints each it leaves because it is on another filesystem than $1. The image
// has only busybox find, which ignores -xdev under -delete: the depth-first walk -delete needs
// has entered a mount point before -xdev could prune it. So a pre-order walk, where -xdev
// lists a mount point and goes no further, first refuses an entry that holds another
// filesystem, leaving all of it. An entry still there afterwards fails the script, since
// busybox find only reports a -delete it could not do.
const wipeScript = `dir=$1; shift
dev=$(stat -c %d "$dir") || exit 1
status=0
for name in "$@"; do
	entry="$dir/$name"
	[ -e "$entry" ] || [ -L "$entry" ] || continue
	if [ "$(stat -c %d "$entry")" != "$dev" ]; then
		echo "$name"
		continue
	fi
	if ! devs=$(find "$entry" -xdev -type d -exec stat -c %d {} +); then
		echo "$entry could not be walked" >&2
		status=1
		continue
	fi
	if [ -n "$devs" ] && printf '%s\n' "$devs" | grep -qvx "$dev"; then
		echo "$entry holds another filesystem" >&2
		status=1
		continue
	fi
	find "$entry" -delete
	if [ -e "$entry" ] || [ -L "$entry" ]; then
		echo "$entry was not deleted" >&2
		status=1
	fi
done
exit $status`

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
		return nil, fmt.Errorf("%s exited with %d: %s", command[0], exitCode, strings.TrimSpace(stderr.String()))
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

// serverDataTarget is the host directory a factory reset or a purge deletes the server's
// entries from, and the same directory as a helper container that mounts the data directory
// at helperDataMount sees it. A DATA_DIR below the mount reaches only that subdirectory.
func serverDataTarget(data checker.ServerData) (host, inHelper string) {
	rel := strings.TrimPrefix(strings.TrimPrefix(data.Dir, checker.PentagiDataMount), "/")
	return filepath.Join(data.HostDir, filepath.FromSlash(rel)), path.Join(helperDataMount, rel)
}

// wipeServerData deletes the server's entries from a host directory the pentagi service
// mounts as its data directory, and leaves every other entry. The named volume needs nothing
// here: compose removes it with the stack.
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

	names, err := d.listServerData(ctx, data, func(context.Context) string { return image })
	if err != nil {
		return fmt.Errorf("list %s: %w", host, err)
	}
	var targets []string
	foreign := 0
	for _, name := range names {
		if serverEntry.MatchString(name) {
			targets = append(targets, name)
		} else {
			foreign++
		}
	}

	d.processor.appendLog(fmt.Sprintf(MsgDeletingServerData, host), ProductStackPentagi, state)
	var stayed []string
	switch {
	case len(targets) == 0:
	case image == "":
		if stayed, err = removeServerEntries(host, targets, d.device); err != nil {
			return fmt.Errorf("no local image to delete PentAGI's files in %s as root, and the installer could not: %w; delete them by hand", host, err)
		}
	default:
		cli, err := d.createMainDockerClient()
		if err != nil {
			return fmt.Errorf("failed to create docker client: %w", err)
		}
		defer cli.Close()
		bind := mount.Mount{Type: mount.TypeBind, Source: data.HostDir, Target: helperDataMount}
		out, err := runHelper(ctx, cli, image, bind, append([]string{"sh", "-c", wipeScript, "sh", inHelper}, targets...)...)
		if err != nil {
			return fmt.Errorf("delete PentAGI's files in %s: %w", host, err)
		}
		stayed = outputLines(out)
	}
	for _, name := range stayed {
		d.processor.appendLog(fmt.Sprintf(MsgDataEntryOnOtherFilesystem, filepath.Join(host, name)), ProductStackPentagi, state)
	}
	d.processor.appendLog(fmt.Sprintf(MsgServerDataDeleted, host), ProductStackPentagi, state)
	if foreign > 0 {
		d.processor.appendLog(fmt.Sprintf(MsgDataEntriesStay, host, foreign), ProductStackPentagi, state)
	}
	return nil
}

// removeServerEntries deletes the named entries of dir as the installer user, the way
// wipeScript does as root: an entry on another filesystem than dir stays and is returned, and
// one that holds another filesystem stays whole and fails.
func removeServerEntries(dir string, names []string, device func(fs.FileInfo) (uint64, bool)) (stayed []string, err error) {
	root, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	rootDevice, known := device(root)
	elsewhere := func(info fs.FileInfo) bool {
		dev, ok := device(info)
		return known && ok && dev != rootDevice
	}

	var failures []error
	for _, name := range names {
		entry := filepath.Join(dir, name)
		info, err := os.Lstat(entry)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			failures = append(failures, err)
		case elsewhere(info):
			stayed = append(stayed, name)
		default:
			if err := removeEntry(entry, info, elsewhere); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return stayed, errors.Join(failures...)
}

// removeEntry deletes entry and what it holds without following a link, after a walk that
// stops at the first directory on another filesystem, before reading it, and then refuses
// the entry whole.
func removeEntry(entry string, info fs.FileInfo, elsewhere func(fs.FileInfo) bool) error {
	err := filepath.WalkDir(entry, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if elsewhere(info) {
			return fmt.Errorf(MsgHoldsOtherFilesystem, entry, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return removeTree(entry, info, elsewhere)
}

// removeTree deletes p and what it holds without following a link. A directory below it on
// another filesystem, mounted after the walk of removeEntry, is neither entered nor deleted,
// so the directories holding it fail to go.
func removeTree(p string, info fs.FileInfo, elsewhere func(fs.FileInfo) bool) error {
	if info.IsDir() {
		entries, err := os.ReadDir(p)
		if err != nil {
			return err
		}
		var failures []error
		for _, entry := range entries {
			child := filepath.Join(p, entry.Name())
			childInfo, err := entry.Info()
			switch {
			case errors.Is(err, fs.ErrNotExist):
			case err != nil:
				failures = append(failures, err)
			case elsewhere(childInfo):
				failures = append(failures, fmt.Errorf(MsgOnOtherFilesystem, child))
			default:
				if err := removeTree(child, childInfo, elsewhere); err != nil {
					failures = append(failures, err)
				}
			}
		}
		if len(failures) > 0 {
			return errors.Join(failures...)
		}
	}
	return os.Remove(p)
}

// deviceOf reads the device a file is on out of what Lstat or Stat returned. It goes through
// reflection because syscall.Stat_t exists only on Unix and types its Dev differently on Linux
// and macOS. Windows carries no device; there a mount point reads as a reparse point, which
// Lstat does not report as a directory, so neither removeEntry nor removeTree enters it.
func deviceOf(info fs.FileInfo) (uint64, bool) {
	v := reflect.Indirect(reflect.ValueOf(info.Sys()))
	if v.Kind() != reflect.Struct {
		return 0, false
	}
	switch dev := v.FieldByName("Dev"); {
	case dev.CanUint():
		return dev.Uint(), true
	case dev.CanInt():
		return uint64(dev.Int()), true
	}
	return 0, false
}

func outputLines(out []byte) []string {
	var lines []string
	for line := range strings.SplitSeq(string(out), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// refuseDataDirWipe says why nothing is deleted from a host data directory: in the root of a
// filesystem, or in a directory that holds the installer's own files or a home directory, a
// name the server uses, such as resources, is as likely someone else's.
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
	names, err := d.listServerData(ctx, data, d.helperImage)
	if err != nil {
		plan.DataUncounted = err.Error()
		return plan
	}
	flows, others, foreign := classifyDataEntries(names)
	plan.DataFlows, plan.DataEntries = flows, others
	if data.HostDir == "" {
		// Compose removes the volume whole, whatever else it holds.
		plan.DataEntries += len(foreign)
	} else {
		plan.DataForeign = foreign
	}
	return plan
}

// listServerData lists the top level of the data directory: on the host when the installer
// may read it, else through a helper container of image that mounts it read-only.
func (d *dockerOperationsImpl) listServerData(ctx context.Context, data checker.ServerData, image func(context.Context) string) ([]string, error) {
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
	helper := image(ctx)
	if helper == "" {
		return nil, errors.New(MsgNoLocalHelperImage)
	}
	out, err := runHelper(ctx, cli, helper, m, "ls", "-1A", inHelper)
	if err != nil {
		return nil, err
	}
	return outputLines(out), nil
}

// classifyDataEntries counts the flows, a directory flow-N and its flow-N-data together, and
// the server's other entries, and returns the entries that are not the server's, sorted.
func classifyDataEntries(names []string) (flows, others int, foreign []string) {
	seen := make(map[string]bool)
	for _, name := range names {
		switch m := flowEntry.FindStringSubmatch(name); {
		case m != nil:
			if !seen[m[1]] {
				seen[m[1]] = true
				flows++
			}
		case serverEntry.MatchString(name):
			others++
		default:
			foreign = append(foreign, name)
		}
	}
	slices.Sort(foreign)
	return flows, others, foreign
}
