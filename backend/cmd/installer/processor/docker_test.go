package processor

import (
	"cmp"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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

func TestDocker_FactoryReset_EmptiesAHostDataDirectoryThroughARootHelper(t *testing.T) {
	for _, test := range []struct {
		name, dataDir    string
		vars             map[string]string
		home             string // HOME, relative to the directory of .env
		containerGone    bool   // a reset run again after compose already removed the pentagi container
		localImage       string
		helperExit       int
		helperStderr     string
		wantErr, wantLog string
		wantHelper       bool
		wantImage        string
		wantTarget       string
		wantEmptied      bool // by the installer itself, without a helper
	}{
		{name: "a data directory in the volume needs no helper"},
		{name: "a host directory beside .env is emptied as root without a network", dataDir: "./data", wantHelper: true},
		{name: "a DATA_DIR below the mount empties only its own subdirectory", dataDir: "./data",
			vars: map[string]string{"DATA_DIR": "/opt/pentagi/data/sub"}, wantHelper: true, wantTarget: "/data/sub"},
		{name: "a reset run again without the pentagi container runs the helper from the local PENTAGI_IMAGE", dataDir: "./data",
			vars: map[string]string{"PENTAGI_IMAGE": "vxcontrol/pentagi:latest"}, containerGone: true,
			localImage: "vxcontrol/pentagi:latest", wantHelper: true, wantImage: "vxcontrol/pentagi:latest"},
		{name: "without a local image the installer empties the directory itself and keeps it", dataDir: "./data",
			containerGone: true, wantEmptied: true},
		{name: "the directory of .env is kept", dataDir: ".", wantLog: "it holds the installer's own files"},
		{name: "a directory that holds the directory of .env is kept", dataDir: "..", wantLog: "it holds the installer's own files"},
		{name: "the root of the filesystem is kept", dataDir: "/", wantLog: "it is the root of a filesystem"},
		{name: "a directory that holds the home directory is kept", dataDir: "./data", home: "data/user",
			wantLog: "it holds a home directory"},
		{name: "a helper that fails stops the reset and is still removed", dataDir: "./data", wantHelper: true,
			helperExit: 1, helperStderr: "find: /data/flow-1: Permission denied\n", wantErr: "Permission denied"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := processorHarnessWith(t, nil)
			state := h.p.state.(*mockState)
			envDir := filepath.Dir(state.GetEnvPath())
			for _, entry := range []string{"flow-1", "sub/flow-2"} {
				require.NoError(t, os.MkdirAll(filepath.Join(envDir, "data", filepath.FromSlash(entry)), 0o755))
			}
			if test.dataDir != "" {
				state.vars["PENTAGI_DATA_DIR"] = loader.EnvVar{Name: "PENTAGI_DATA_DIR", Value: test.dataDir}
			}
			for name, value := range test.vars {
				state.vars[name] = loader.EnvVar{Name: name, Value: value}
			}
			if test.home != "" {
				home := filepath.Join(envDir, filepath.FromSlash(test.home))
				require.NoError(t, os.MkdirAll(home, 0o755))
				t.Setenv("HOME", home)
			}

			var created []helperContainerCreate
			routes := helperRoutes(t, &created, test.helperExit, "", test.helperStderr)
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
			if !test.wantHelper {
				assert.Empty(t, created, "no helper container may be created")
				entries, err := os.ReadDir(filepath.Join(envDir, "data"))
				require.NoError(t, err, "the data directory itself must stay")
				if test.wantEmptied {
					assert.Empty(t, entries, "every entry of the data directory must be deleted")
				} else {
					assert.DirExists(t, filepath.Join(envDir, "data", "flow-1"), "nothing may be deleted")
					assert.DirExists(t, filepath.Join(envDir, "data", "sub", "flow-2"), "nothing may be deleted")
				}
				return
			}
			require.Len(t, created, 1)
			helper := created[0]
			assert.Equal(t, cmp.Or(test.wantImage, "sha256:pentagi-image"), helper.Image, "the helper runs the image of the pentagi container, or the local PENTAGI_IMAGE once it is gone")
			assert.Equal(t, "0:0", helper.User)
			assert.Equal(t, []string{"find", cmp.Or(test.wantTarget, "/data"), "-xdev", "-mindepth", "1", "-delete"}, helper.Entrypoint)
			assert.Equal(t, "none", helper.HostConfig.NetworkMode)
			require.Len(t, helper.HostConfig.Mounts, 1)
			bind := helper.HostConfig.Mounts[0]
			assert.Equal(t, "bind", bind.Type)
			assert.Equal(t, filepath.Join(envDir, "data"), bind.Source)
			assert.Equal(t, "/data", bind.Target)
			assert.False(t, bind.ReadOnly)
			assert.Contains(t, main.requests(), "DELETE /containers/helper1?force=1", "the helper must be removed")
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
		{name: "a host directory is counted on the host", dataDir: "./data",
			want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2, DataFlows: 2, DataEntries: 3}},
		{name: "a DATA_DIR below the mount counts only its own subdirectory", dataDir: "./data",
			vars: map[string]string{"DATA_DIR": "/opt/pentagi/data/sub"}, dirs: []string{"data/sub/flow-3-data", "data/sub/reports"},
			hostDir: "data/sub", want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2, DataFlows: 1, DataEntries: 1}},
		{name: "a host work directory is named", dataDir: "./data",
			vars: map[string]string{"DOCKER_WORK_DIR": "/srv/pentagi/work"},
			want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2, DataFlows: 2, DataEntries: 3, WorkDirKept: true}},
		{name: "a volume is counted through a read-only helper", volume: true,
			volumeListing: "flow-1\nflow-1-data\nresources\n", wantHelper: true,
			want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2, DataFlows: 1, DataEntries: 1}},
		{name: "a missing volume holds nothing and is not created",
			want: FactoryResetPlan{WorkerContainers: 2, WorkerVolumes: 2}},
		{name: "a worker daemon that does not answer is not counted", dataDir: "./data", workerDown: true,
			want: FactoryResetPlan{WorkerContainers: -1, WorkerVolumes: -1, DataFlows: 2, DataEntries: 3}},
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
			for _, entry := range []string{"flow-1", "flow-1-data", "flow-7-data", "resources", "other"} {
				require.NoError(t, os.MkdirAll(filepath.Join(envDir, "data", entry), 0o755))
			}
			require.NoError(t, os.WriteFile(filepath.Join(envDir, "data", "installation_id"), []byte("id"), 0o644))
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
