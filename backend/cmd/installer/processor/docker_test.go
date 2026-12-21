package processor

import (
	"bytes"
	"cmp"
	"context"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"pentagi/cmd/installer/loader"
	"pentagi/cmd/installer/wizard/terminal"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// workerDaemonRoutes list the containers and volumes of a shared worker daemon: this
// installation's workers beside another tenant's and names that only start the same way.
// Like the daemon, it lists the exited containers only when a request asks for all of them.
func workerDaemonRoutes() map[string]http.HandlerFunc {
	const running = `
			{"Id":"w1","Names":["/pentagi-terminal-1"],"State":"running"},
			{"Id":"acme3","Names":["/acme-pentagi-terminal-3"],"State":"running"},
			{"Id":"e2e","Names":["/pentagi-e2e"],"State":"running"},
			{"Id":"server","Names":["/pentagi"],"State":"running"}`
	const exited = `
			{"Id":"w12","Names":["/pentagi-terminal-12"],"State":"exited"},
			{"Id":"old","Names":["/pentagi-terminal-1-old"],"State":"exited"}`
	return map[string]http.HandlerFunc{
		"GET /containers/json": func(w http.ResponseWriter, r *http.Request) {
			listed := running
			if all := r.URL.Query().Get("all"); all == "1" || all == "true" {
				listed += "," + exited
			}
			processorJSON(http.StatusOK, "["+listed+"]")(w, r)
		},
		"GET /volumes": processorJSON(http.StatusOK, `{"Volumes":[
			{"Name":"pentagi-terminal-1-data"},{"Name":"pentagi-terminal-12-data"},
			{"Name":"acme-pentagi-terminal-3-data"},{"Name":"pentagi-data"},
			{"Name":"pentagi-terminal-x-data"}],"Warnings":null}`),
	}
}

func TestDocker_FactoryReset_RemovesOnlyTheWorkersOfThisInstallation(t *testing.T) {
	for _, test := range []struct {
		name, tenant, refuseVolume, wantErr string
		want                                []string
	}{
		{name: "the default installation removes its own workers by force",
			want: []string{
				"DELETE /containers/w1?force=1", "DELETE /containers/w12?force=1",
				"DELETE /volumes/pentagi-terminal-1-data?force=1", "DELETE /volumes/pentagi-terminal-12-data?force=1",
			}},
		{name: "a tenant removes only the workers under its prefix", tenant: "acme",
			want: []string{"DELETE /containers/acme3?force=1", "DELETE /volumes/acme-pentagi-terminal-3-data?force=1"}},
		{name: "a volume the daemon refuses stops the reset and is named",
			refuseVolume: "pentagi-terminal-12-data",
			wantErr:      "volume pentagi-terminal-12-data",
			want: []string{
				"DELETE /containers/w1?force=1", "DELETE /containers/w12?force=1",
				"DELETE /volumes/pentagi-terminal-1-data?force=1", "DELETE /volumes/pentagi-terminal-12-data?force=1",
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			routes := workerDaemonRoutes()
			if test.refuseVolume != "" {
				routes["DELETE /volumes/"+test.refuseVolume] = processorJSON(http.StatusConflict, `{"message":"volume is in use"}`)
			}
			worker := processorFakeDaemon(t, routes)
			h := processorHarnessWith(t, nil)
			if test.tenant != "" {
				h.p.state.(*mockState).vars["TENANT_ID"] = loader.EnvVar{Name: "TENANT_ID", Value: test.tenant}
			}
			useDockerDaemons(t, h.p, processorFakeDaemon(t, nil).host, worker.host)

			err := h.p.FactoryReset(t.Context())
			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
			} else {
				require.NoError(t, err)
			}
			var changes []string
			for _, request := range worker.requests() {
				if !strings.HasPrefix(request, "GET ") {
					changes = append(changes, request)
				}
			}
			require.Equal(t, test.want, changes, "the worker daemon must see exactly these removals, and no stop")
		})
	}
}

func TestDocker_FactoryReset_DeletesOnlyThePentagiEntriesOfAHostDataDirectory(t *testing.T) {
	const idTemp = ".installation_id-0b6f1c2e-3d4a-4b5c-8d9e-0f1a2b3c4d5e.tmp"
	everything := []string{idTemp, "backups", "flow-1", "flow-1-data", "flow-x", "installation_id", "notes.txt",
		"resources", "resources.old", "screenshots", "sub"}
	foreign := []string{"backups", "flow-x", "notes.txt", "resources.old", "sub"}
	pentagiEntries := []string{"/data", idTemp, "flow-1", "flow-1-data", "installation_id", "resources", "screenshots"}
	for _, test := range []struct {
		name, dataDir    string
		vars             map[string]string
		home             string // HOME, relative to the directory of .env
		containerGone    bool   // a reset run again after compose already removed the pentagi container
		localImage       string
		elsewhere        string // the name of an entry the installer finds on another filesystem
		helperExit       int
		helperStdout     string
		helperStderr     string
		wantErr, wantLog string
		wantHelper       []string // the directory the helper's script gets and the entries it deletes
		wantImage        string
		wantLeft         []string // the entries of the data directory afterwards, where no helper runs
		wantFiles        []string // files in PentAGI entries that must survive
	}{
		{name: "a data directory in the volume needs no helper", wantLeft: everything},
		{name: "a host directory beside .env loses only PentAGI's entries, as root without a network", dataDir: "./data",
			wantHelper: pentagiEntries, wantLog: "that are not PentAGI's stay: 5"},
		{name: "a DATA_DIR below the mount reaches only its own subdirectory", dataDir: "./data",
			vars: map[string]string{"DATA_DIR": "/opt/pentagi/data/sub"}, wantHelper: []string{"/data/sub", "flow-2"}},
		{name: "an entry the helper finds on another filesystem stays and is named", dataDir: "./data",
			helperStdout: "flow-1\n", wantHelper: pentagiEntries, wantLog: "data/flow-1 is on another filesystem and stays"},
		{name: "a reset run again without the pentagi container runs the helper from the local PENTAGI_IMAGE", dataDir: "./data",
			vars: map[string]string{"PENTAGI_IMAGE": "vxcontrol/pentagi:latest"}, containerGone: true,
			localImage: "vxcontrol/pentagi:latest", wantHelper: pentagiEntries, wantImage: "vxcontrol/pentagi:latest"},
		{name: "without a local image the installer deletes PentAGI's entries itself", dataDir: "./data",
			containerGone: true, wantLeft: foreign, wantLog: "that are not PentAGI's stay: 5"},
		{name: "without a local image an entry on another filesystem stays", dataDir: "./data",
			containerGone: true, elsewhere: "resources",
			wantLeft:  []string{"backups", "flow-x", "notes.txt", "resources", "resources.old", "sub"},
			wantFiles: []string{"resources/abc.blob"}, wantLog: "data/resources is on another filesystem and stays"},
		{name: "without a local image an entry that holds another filesystem stays whole and is not entered", dataDir: "./data",
			containerGone: true, elsewhere: "work", wantErr: "data/flow-1 holds another filesystem at ",
			wantLeft:  []string{"backups", "flow-1", "flow-x", "notes.txt", "resources.old", "sub"},
			wantFiles: []string{"flow-1/terminal.log", "flow-1/work/report.txt"}},
		{name: "the directory of .env is kept", dataDir: ".", wantLog: "it holds the installer's own files", wantLeft: everything},
		{name: "a directory that holds the directory of .env is kept", dataDir: "..", wantLog: "it holds the installer's own files",
			wantLeft: everything},
		{name: "the root of the filesystem is kept", dataDir: "/", wantLog: "it is the root of a filesystem", wantLeft: everything},
		{name: "a directory that holds the home directory is kept", dataDir: "./data", home: "data/backups",
			wantLog: "it holds a home directory", wantLeft: everything},
		{name: "a helper that fails stops the reset and is still removed", dataDir: "./data", wantHelper: pentagiEntries,
			helperExit: 1, helperStderr: "find: /data/flow-1/work: Permission denied\n/data/flow-1 was not deleted\n",
			wantErr: "sh exited with 1: find: /data/flow-1/work: Permission denied"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := processorHarnessWith(t, nil)
			state := h.p.state.(*mockState)
			envDir := filepath.Dir(state.GetEnvPath())
			dataDir := filepath.Join(envDir, "data")
			for _, file := range []string{idTemp, "installation_id", "flow-1/terminal.log", "flow-1/work/report.txt", "flow-1-data/uploads/scan.xml",
				"resources/abc.blob", "screenshots/flow-1/screenshot-1.png", "backups/db.dump", "notes.txt",
				"flow-x/keep.txt", "resources.old/keep.txt", "sub/flow-2/out.txt"} {
				path := filepath.Join(dataDir, filepath.FromSlash(file))
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte("data"), 0o644))
			}
			if test.dataDir != "" {
				state.vars["PENTAGI_DATA_DIR"] = loader.EnvVar{Name: "PENTAGI_DATA_DIR", Value: test.dataDir}
			}
			for name, value := range test.vars {
				state.vars[name] = loader.EnvVar{Name: name, Value: value}
			}
			if test.home != "" {
				t.Setenv("HOME", filepath.Join(envDir, filepath.FromSlash(test.home)))
			}

			var created []helperContainerCreate
			routes := helperRoutes(t, &created, test.helperExit, test.helperStdout, test.helperStderr)
			// The pentagi container, and with it the image the helper runs, is gone once compose purged the stacks.
			routes["GET /containers/pentagi/json"] = func(w http.ResponseWriter, r *http.Request) {
				if test.containerGone || slices.ContainsFunc(h.compose.getCalls(), func(c call) bool { return c.Method == "purgeStack" }) {
					processorJSON(http.StatusNotFound, `{"message":"no such container"}`)(w, r)
					return
				}
				processorJSON(http.StatusOK, `{"Id":"server","Image":"sha256:pentagi-image"}`)(w, r)
			}
			if test.localImage != "" {
				routes["GET /images/"+test.localImage+"/json"] = processorJSON(http.StatusOK, `{"Id":"sha256:local-image"}`)
			}
			main := processorFakeDaemon(t, routes)
			useDockerDaemons(t, h.p, main.host, processorFakeDaemon(t, workerDaemonRoutes()).host)
			if test.elsewhere != "" {
				h.p.dockerOps.(*dockerOperationsImpl).device = func(info fs.FileInfo) (uint64, bool) {
					if info.Name() == test.elsewhere {
						return 2, true
					}
					return 1, true
				}
			}
			term := terminal.NewTerminal(1000, 200, terminal.WithNoPty())

			err := h.p.FactoryReset(t.Context(), WithTerminal(term))
			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				assert.Empty(t, h.p.files.(*mockFiles).copies, "the .env must stay until the reset can finish")
			} else {
				require.NoError(t, err)
			}
			if test.wantLog != "" {
				assert.Contains(t, term.View(), test.wantLog)
			}
			if test.wantHelper == nil {
				assert.Empty(t, created, "no helper container may be created")
				entries, err := os.ReadDir(dataDir)
				require.NoError(t, err, "the data directory itself must stay")
				var left []string
				for _, entry := range entries {
					left = append(left, entry.Name())
				}
				assert.Equal(t, test.wantLeft, left)
				assert.FileExists(t, filepath.Join(dataDir, "backups", "db.dump"), "what is not PentAGI's keeps its contents")
				for _, file := range test.wantFiles {
					assert.FileExists(t, filepath.Join(dataDir, filepath.FromSlash(file)))
				}
				return
			}
			require.Len(t, created, 1)
			helper := created[0]
			assert.Equal(t, cmp.Or(test.wantImage, "sha256:pentagi-image"), helper.Image, "the helper runs the image of the pentagi container, or the local PENTAGI_IMAGE once it is gone")
			assert.Equal(t, "0:0", helper.User)
			require.Greater(t, len(helper.Entrypoint), 3)
			assert.Equal(t, []string{"sh", "-c"}, helper.Entrypoint[:2])
			assert.Contains(t, helper.Entrypoint[2], `[ "$(stat -c %d "$entry")" != "$dev" ]`)
			assert.Contains(t, helper.Entrypoint[2], `find "$entry" -xdev -type d -exec stat -c %d {} +`,
				"busybox find prunes at a mount point only in a pre-order walk, never under -delete")
			assert.Equal(t, append([]string{"sh"}, test.wantHelper...), helper.Entrypoint[3:])
			assert.Equal(t, "none", helper.HostConfig.NetworkMode)
			require.Len(t, helper.HostConfig.Mounts, 1)
			bind := helper.HostConfig.Mounts[0]
			assert.Equal(t, "bind", bind.Type)
			assert.Equal(t, dataDir, bind.Source)
			assert.Equal(t, "/data", bind.Target)
			assert.False(t, bind.ReadOnly)
			assert.Contains(t, main.requests(), "DELETE /containers/helper1?force=1", "the helper must be removed")
		})
	}
}

func TestDocker_WipeScript_LeavesEveryEntryThatIsOrHoldsAnotherFilesystem(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the helper's script needs a POSIX sh and find")
	}
	// The script runs under the host's sh and find, with a stat that puts every file named $ELSEWHERE on device 2.
	shim := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(shim, "stat"), []byte(`#!/bin/sh
shift 2
for file in "$@"; do
	if [ "${file##*/}" = "$ELSEWHERE" ]; then echo 2; else echo 1; fi
done
`), 0o755))

	for _, test := range []struct {
		name, elsewhere        string
		wantExit               int
		wantStdout, wantStderr string   // {dir} stands for the data directory
		wantLeft               []string // every path below the data directory afterwards
	}{
		{name: "PentAGI's entries go, a missing one is skipped and the rest stays",
			wantLeft: []string{"backups", "backups/db.dump", "notes.txt"}},
		{name: "an entry on another filesystem is printed and stays", elsewhere: "screenshots",
			wantStdout: "screenshots\n",
			wantLeft:   []string{"backups", "backups/db.dump", "notes.txt", "screenshots", "screenshots/flow-1", "screenshots/flow-1/s.png"}},
		{name: "an entry that holds another filesystem stays whole and fails the script", elsewhere: "uploads",
			wantExit: 1, wantStderr: "{dir}/flow-1-data holds another filesystem\n",
			wantLeft: []string{"backups", "backups/db.dump", "flow-1-data", "flow-1-data/index.json", "flow-1-data/uploads",
				"flow-1-data/uploads/scan.xml", "notes.txt"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			for _, file := range []string{"flow-1/work/report.txt", "flow-1-data/uploads/scan.xml", "flow-1-data/index.json",
				"installation_id", "screenshots/flow-1/s.png", "notes.txt", "backups/db.dump"} {
				path := filepath.Join(dir, filepath.FromSlash(file))
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte("data"), 0o644))
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "-c", wipeScript, "sh", dir,
				"flow-1", "flow-1-data", "installation_id", "screenshots", "flow-9")
			cmd.Env = append(os.Environ(), "PATH="+shim+string(os.PathListSeparator)+os.Getenv("PATH"), "ELSEWHERE="+test.elsewhere)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr

			err := cmd.Run()
			if test.wantExit == 0 {
				require.NoError(t, err, stderr.String())
			} else {
				var exitErr *exec.ExitError
				require.ErrorAs(t, err, &exitErr)
				assert.Equal(t, test.wantExit, exitErr.ExitCode())
			}
			assert.Equal(t, test.wantStdout, stdout.String())
			assert.Equal(t, strings.ReplaceAll(test.wantStderr, "{dir}", dir), stderr.String())
			var left []string
			require.NoError(t, filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
				if err == nil && p != dir {
					rel, relErr := filepath.Rel(dir, p)
					left = append(left, filepath.ToSlash(rel))
					return relErr
				}
				return err
			}))
			assert.Equal(t, test.wantLeft, left)
		})
	}
}

func TestDocker_FactoryResetPlan_CountsWhatTheResetDeletes(t *testing.T) {
	for _, test := range []struct {
		name          string
		dataDir       string
		dirs          []string // more directories, relative to the directory of .env
		home          string   // HOME, relative to the directory of .env
		volume        bool     // the data volume exists, and its helper lists volumeListing
		volumeListing string
		workerDown    bool
		staged        bool
		vars          map[string]string
		hostDir       string // the directory the plan names, relative to the directory of .env, where it is not dataDir
		want          FactoryResetPlan
		wantErr       error
		wantHelper    bool
	}{
		{name: "a host directory is counted on the host and names what is not PentAGI's", dataDir: "./data",
			want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2, DataFlows: 2, DataEntries: 3,
				DataForeign: []string{"notes.txt", "other"}}},
		{name: "a DATA_DIR below the mount counts only its own subdirectory", dataDir: "./data",
			vars: map[string]string{"DATA_DIR": "/opt/pentagi/data/sub"}, dirs: []string{"data/sub/flow-3-data", "data/sub/reports"},
			hostDir: "data/sub", want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2, DataFlows: 1, DataEntries: 0,
				DataForeign: []string{"reports"}}},
		{name: "a host work directory is named", dataDir: "./data",
			vars: map[string]string{"DOCKER_WORK_DIR": "/srv/pentagi/work"},
			want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2, DataFlows: 2, DataEntries: 3,
				DataForeign: []string{"notes.txt", "other"}, WorkDirKept: true}},
		{name: "a volume is counted through a read-only helper and goes whole", volume: true,
			volumeListing: "flow-1\nflow-1-data\nresources\nmy notes\n", wantHelper: true,
			want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2, DataFlows: 1, DataEntries: 2}},
		{name: "a missing volume holds nothing and is not created",
			want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2}},
		{name: "a worker daemon that does not answer is not counted", dataDir: "./data", workerDown: true,
			want: FactoryResetPlan{WorkerContainers: -1, WorkerVolumes: -1, DataFlows: 2, DataEntries: 3,
				DataForeign: []string{"notes.txt", "other"}}},
		{name: "a kept directory is not counted", dataDir: ".",
			want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2, DataFlows: -1, DataEntries: -1,
				DataKept: "it holds the installer's own files"}},
		{name: "a directory that holds the directory of .env is kept and not counted", dataDir: "..",
			want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2, DataFlows: -1, DataEntries: -1,
				DataKept: "it holds the installer's own files"}},
		{name: "a directory that holds the home directory is kept and not counted", dataDir: "./data", home: "data/user",
			want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2, DataFlows: -1, DataEntries: -1,
				DataKept: "it holds a home directory"}},
		{name: "staged changes are refused", dataDir: "./data", staged: true, wantErr: ErrChangesPending},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := processorHarnessWith(t, nil)
			state := h.p.state.(*mockState)
			envDir := filepath.Dir(state.GetEnvPath())
			for _, entry := range []string{"flow-1", "flow-1-data", "flow-7-data", "resources", "screenshots", "other"} {
				require.NoError(t, os.MkdirAll(filepath.Join(envDir, "data", entry), 0o755))
			}
			for _, file := range []string{"installation_id", "notes.txt"} {
				require.NoError(t, os.WriteFile(filepath.Join(envDir, "data", file), []byte("id"), 0o644))
			}
			for _, dir := range test.dirs {
				require.NoError(t, os.MkdirAll(filepath.Join(envDir, filepath.FromSlash(dir)), 0o755))
			}
			if test.home != "" {
				home := filepath.Join(envDir, filepath.FromSlash(test.home))
				require.NoError(t, os.MkdirAll(home, 0o755))
				t.Setenv("HOME", home)
			}
			state.vars["COMPOSE_PROJECT_NAME"] = loader.EnvVar{Name: "COMPOSE_PROJECT_NAME", Value: "pentagi"}
			if test.dataDir != "" {
				state.vars["PENTAGI_DATA_DIR"] = loader.EnvVar{Name: "PENTAGI_DATA_DIR", Value: test.dataDir}
			}
			for name, value := range test.vars {
				state.vars[name] = loader.EnvVar{Name: name, Value: value}
			}

			var created []helperContainerCreate
			routes := helperRoutes(t, &created, 0, test.volumeListing, "")
			routes["GET /containers/pentagi/json"] = processorJSON(http.StatusOK, `{"Id":"server","Image":"sha256:pentagi-image"}`)
			if test.volume {
				routes["GET /volumes/pentagi_pentagi-data"] = processorJSON(http.StatusOK, `{"Name":"pentagi_pentagi-data"}`)
			}
			worker := processorFakeDaemon(t, workerDaemonRoutes()).host
			if test.workerDown {
				worker = "tcp://127.0.0.1:1"
			}
			useDockerDaemons(t, h.p, processorFakeDaemon(t, routes).host, worker)
			if test.staged {
				require.NoError(t, state.SetVar("PENTAGI_DATA_DIR", "/elsewhere"))
			}

			plan, err := h.p.FactoryResetPlan(t.Context())
			if test.wantErr != nil {
				require.ErrorIs(t, err, test.wantErr)
				return
			}
			require.NoError(t, err)
			want := test.want
			if host := cmp.Or(test.hostDir, test.dataDir); host != "" {
				want.DataHostDir = filepath.Join(envDir, filepath.FromSlash(host))
			}
			assert.Equal(t, want, *plan)
			if !test.wantHelper {
				assert.Empty(t, created, "no helper container may be created")
				return
			}
			require.Len(t, created, 1)
			assert.Equal(t, []string{"ls", "-1A", "/data"}, created[0].Entrypoint)
			require.Len(t, created[0].HostConfig.Mounts, 1)
			assert.Equal(t, "pentagi_pentagi-data", created[0].HostConfig.Mounts[0].Source)
			assert.True(t, created[0].HostConfig.Mounts[0].ReadOnly, "a count must not be able to write")
		})
	}
}
