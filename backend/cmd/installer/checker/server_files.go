package checker

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"pentagi/cmd/installer/state"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

// The layout of the pentagi service as docker-compose.yml and the image ship it.
const (
	// PentagiDataMount is where the service mounts PENTAGI_DATA_DIR.
	PentagiDataMount = "/opt/pentagi/data"
	// PentagiWorkDir is the image's working directory: a relative DATA_DIR resolves against it.
	PentagiWorkDir = "/opt/pentagi"
	// PentagiDataVolume is the volume key mounted at PentagiDataMount when PENTAGI_DATA_DIR is empty.
	PentagiDataVolume = "pentagi-data"
	// PentagiDefaultDataDir is the server's DATA_DIR when the variable is empty.
	PentagiDefaultDataDir = "./data"
	DefaultPentagiImage   = "vxcontrol/pentagi:latest"
)

// maxServerFileBytes bounds what a read of a server file accepts; the files read
// through it are identifiers, not documents.
const maxServerFileBytes = 4096

// helperRemoveTimeout bounds the removal of the helper container, which runs on a
// context of its own so that a caller's expired deadline cannot leave it behind.
const helperRemoveTimeout = 30 * time.Second

// serverReadTimeout bounds the reads of the server's installation_id through Docker.
const serverReadTimeout = 30 * time.Second

// ServerData says where the pentagi server of this installation keeps its data
// directory, derived from the environment file the way docker-compose.yml uses it.
type ServerData struct {
	// Dir is the server's DATA_DIR inside the container, absolute.
	Dir string
	// HostDir is the host directory mounted at PentagiDataMount; empty when Volume is.
	HostDir string
	// Volume is the Docker name of the volume mounted at PentagiDataMount; empty when HostDir is.
	Volume string
	// Mounted reports whether Dir lies on the mount. When it does not, the files in it
	// live in the container's own layer and go with the container.
	Mounted bool
	// Image is the image the service runs (PENTAGI_IMAGE).
	Image string
}

// LocateServerData reads the server's data directory out of the environment file.
func LocateServerData(appState state.State) ServerData {
	dir := getEnvVar(appState, "DATA_DIR", PentagiDefaultDataDir)
	if !path.IsAbs(dir) {
		dir = path.Join(PentagiWorkDir, dir)
	}
	dir = path.Clean(dir)

	data := ServerData{
		Dir:     dir,
		Mounted: dir == PentagiDataMount || strings.HasPrefix(dir, PentagiDataMount+"/"),
		Image:   getEnvVar(appState, "PENTAGI_IMAGE", DefaultPentagiImage),
	}

	envDir := filepath.Dir(appState.GetEnvPath())
	switch source := getEnvVar(appState, "PENTAGI_DATA_DIR", ""); {
	case source == "":
		data.Volume = composeVolumeName(appState, envDir, PentagiDataVolume)
	case isComposeHostPath(source):
		data.HostDir = composeHostPath(envDir, source)
	default:
		data.Volume = composeVolumeName(appState, envDir, source)
	}

	return data
}

// HostPath returns the host path of the file name in Dir, or "" when no host
// directory holds Dir.
func (d ServerData) HostPath(name string) string {
	if d.HostDir == "" || !d.Mounted {
		return ""
	}
	rel := strings.TrimPrefix(d.Dir, PentagiDataMount)
	return filepath.Join(d.HostDir, filepath.FromSlash(rel), name)
}

// isComposeHostPath applies Compose's rule for the source of a short volume entry:
// a path is a bind mount, anything else names a volume of the project.
func isComposeHostPath(source string) bool {
	return strings.HasPrefix(source, ".") || strings.HasPrefix(source, "/") ||
		strings.HasPrefix(source, "~") || filepath.IsAbs(source)
}

// composeHostPath resolves a bind source the way Compose does: against the project
// directory, with a leading ~ for the home directory of the user running Compose.
func composeHostPath(projectDir, source string) string {
	if source == "~" || strings.HasPrefix(source, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			source = filepath.Join(home, strings.TrimPrefix(source, "~"))
		}
	}
	if !filepath.IsAbs(source) {
		source = filepath.Join(projectDir, source)
	}
	return filepath.Clean(source)
}

var composeProjectNameChars = regexp.MustCompile(`[a-z0-9_-]`)

// composeVolumeName is the name Compose gives a volume key of the project: the project
// is COMPOSE_PROJECT_NAME or else the directory compose runs in, normalised as Compose
// normalises it, since the installer runs every compose command from the directory of
// the environment file.
func composeVolumeName(appState state.State, projectDir, key string) string {
	project := getEnvVar(appState, "COMPOSE_PROJECT_NAME", "")
	if project == "" {
		project = filepath.Base(projectDir)
	}
	project = strings.Join(composeProjectNameChars.FindAllString(strings.ToLower(project), -1), "")
	return strings.TrimLeft(project, "_-") + "_" + key
}

// ServerFileReader reads files of the pentagi server through the Docker API. A file,
// container or volume that is not there is an error wrapping fs.ErrNotExist, and only
// that: any other error, a missing helper image among them, leaves open whether the
// file exists.
type ServerFileReader interface {
	// ContainerFile returns a regular file of the named container, running or stopped.
	ContainerFile(ctx context.Context, container, path string) ([]byte, error)
	// VolumeFile returns a regular file of a volume, read through a container of image
	// that mounts the volume read-only at mountPath, is never started, and is removed
	// before VolumeFile returns. A volume that does not exist is not created.
	VolumeFile(ctx context.Context, image, volume, mountPath, path string) ([]byte, error)
}

type dockerServerFiles struct {
	cli *client.Client
}

func (d dockerServerFiles) ContainerFile(ctx context.Context, name, file string) ([]byte, error) {
	copied, err := d.cli.CopyFromContainer(ctx, name, client.CopyFromContainerOptions{SourcePath: file})
	if err != nil {
		return nil, absentAsNotExist(err)
	}
	defer copied.Content.Close()

	return singleFileOfArchive(copied.Content, file)
}

func (d dockerServerFiles) VolumeFile(ctx context.Context, image, volume, mountPath, file string) ([]byte, error) {
	// A mount of a volume that does not exist creates it, and an empty volume left
	// behind reads to the checker as an installation that was here before.
	if _, err := d.cli.VolumeInspect(ctx, volume, client.VolumeInspectOptions{}); err != nil {
		return nil, fmt.Errorf("volume %s: %w", volume, absentAsNotExist(err))
	}

	created, err := d.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Image: image,
		HostConfig: &container.HostConfig{
			NetworkMode: "none",
			Mounts: []mount.Mount{{
				Type:          mount.TypeVolume,
				Source:        volume,
				Target:        mountPath,
				ReadOnly:      true,
				VolumeOptions: &mount.VolumeOptions{NoCopy: true},
			}},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("helper container of %s: %w", image, err)
	}
	defer func() {
		removeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), helperRemoveTimeout)
		defer cancel()
		_, _ = d.cli.ContainerRemove(removeCtx, created.ID, client.ContainerRemoveOptions{Force: true})
	}()

	return d.ContainerFile(ctx, created.ID, file)
}

// absentAsNotExist marks the daemon's not-found answer as fs.ErrNotExist. It is applied
// to the archive and volume reads only: the daemon answers a create with a missing
// image not-found too, and that says nothing about the volume.
func absentAsNotExist(err error) error {
	if cerrdefs.IsNotFound(err) {
		return fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	return err
}

// singleFileOfArchive reads the one regular file the daemon's archive of a path holds.
func singleFileOfArchive(archive io.Reader, file string) ([]byte, error) {
	reader := tar.NewReader(archive)
	header, err := reader.Next()
	if err != nil {
		return nil, fmt.Errorf("archive of %s: %w", file, err)
	}
	if header.Typeflag != tar.TypeReg {
		return nil, fmt.Errorf("%s is not a regular file", file)
	}
	if header.Size > maxServerFileBytes {
		return nil, fmt.Errorf("%s holds %d bytes, more than %d", file, header.Size, maxServerFileBytes)
	}

	content := make([]byte, header.Size)
	if _, err := io.ReadFull(reader, content); err != nil {
		return nil, fmt.Errorf("archive of %s: %w", file, err)
	}
	return content, nil
}

// ServerInstallationID reads installation_id from the server's data directory: on the
// host when a host directory is mounted there, else out of the pentagi container,
// running or stopped, else, with the container gone, out of its volume. It returns ""
// and no error when there is no server ID to take: no server, the file absent, or a
// file the server itself would refuse.
func (c *CheckResult) ServerInstallationID(ctx context.Context, appState state.State) (string, error) {
	data := LocateServerData(appState)

	// A failed host read is left to the container: the daemon reads the same file
	// without the file permissions of the user running the installer.
	var hostErr error
	if hostFile := data.HostPath("installation_id"); hostFile != "" {
		id, err := serverFileID(os.ReadFile(hostFile))
		if id != "" {
			return id, nil
		}
		hostErr = err
	}
	if c.ServerFiles == nil {
		return "", errors.New("the Docker API is not accessible, so the server's installation_id cannot be read")
	}

	ctx, cancel := context.WithTimeout(ctx, serverReadTimeout)
	defer cancel()

	file := path.Join(data.Dir, "installation_id")
	switch {
	case c.PentagiInstalled:
		return serverFileID(c.ServerFiles.ContainerFile(ctx, PentagiContainerName, file))
	case c.PentagiVolumesExist && data.Volume != "" && data.Mounted:
		return serverFileID(c.ServerFiles.VolumeFile(ctx, data.Image, data.Volume, PentagiDataMount, file))
	}

	return "", hostErr
}

// serverFileID is the ID a read of installation_id yields, taken only as the server
// takes it. A file that is not there yields "" and no error; any other failed read is
// returned, because it says nothing about whether the server has an ID.
func serverFileID(content []byte, err error) (string, error) {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", err
	case uuid.Validate(string(content)) != nil:
		return "", nil
	}
	return string(content), nil
}
