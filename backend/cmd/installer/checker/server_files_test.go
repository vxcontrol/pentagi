package checker

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"pentagi/pkg/config"

	"github.com/moby/moby/api/types/mount"
)

func TestServerFiles_ContainerFile_ReturnsOneRegularFile(t *testing.T) {
	const id = "9c0d1e2f-3a4b-4c5d-8e6f-7a8b9c0d1e2f"
	tests := []struct {
		name       string
		archive    http.HandlerFunc
		want       string
		wantErr    string
		wantAbsent bool
	}{
		{"a regular file is returned whole", serverFilesArchive(t, tar.TypeReg, id), id, "", false},
		{"a directory is refused", serverFilesArchive(t, tar.TypeDir, ""), "", "is not a regular file", false},
		{"a file at the bound is returned", serverFilesArchive(t, tar.TypeReg, strings.Repeat("x", 4096)), strings.Repeat("x", 4096), "", false},
		{"a file over the bound is refused", serverFilesArchive(t, tar.TypeReg, strings.Repeat("x", 4097)), "", "holds 4097 bytes", false},
		{"a file or container that is not there is absent", nil, "", "no such object", true},
		{"a daemon that fails does not say the file is absent",
			checkerJSON(http.StatusInternalServerError, `{"message":"daemon failure"}`), "", "daemon failure", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			routes := map[string]http.HandlerFunc{}
			if tt.archive != nil {
				routes["GET /containers/pentagi/archive"] = tt.archive
			}
			daemon := checkerFakeDaemon(t, routes)
			files := dockerServerFiles{cli: checkerDockerClient(t, daemon.addr)}

			got, err := files.ContainerFile(t.Context(), "pentagi", "/opt/pentagi/data/installation_id")

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ContainerFile = %q, %v; want an error mentioning %q", got, err, tt.wantErr)
				}
			} else if err != nil || string(got) != tt.want {
				t.Fatalf("ContainerFile = %d bytes, %v; want %d bytes", len(got), err, len(tt.want))
			}
			if absent := errors.Is(err, fs.ErrNotExist); absent != tt.wantAbsent {
				t.Errorf("errors.Is(%v, fs.ErrNotExist) = %t, want %t", err, absent, tt.wantAbsent)
			}
			want := []string{"GET /containers/pentagi/archive?path=/opt/pentagi/data/installation_id"}
			if got := daemon.requests(); !slices.Equal(got, want) {
				t.Errorf("requests = %q, want %q", got, want)
			}
		})
	}
}

func TestServerFiles_VolumeFile_ReadsThroughAHelperThatNeverStartsAndIsAlwaysRemoved(t *testing.T) {
	const (
		id     = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5e"
		volume = "mypentagi_pentagi-data"
		image  = "vxcontrol/pentagi:latest"
	)
	inspect := "GET /volumes/" + volume
	create := "POST /containers/create"
	read := "GET /containers/helper/archive?path=/opt/pentagi/data/installation_id"
	remove := "DELETE /containers/helper?force=1"

	tests := []struct {
		name         string
		noVolume     bool
		noImage      bool
		noFile       bool
		callerCancel bool // the caller's context ends while the file is read
		want         string
		wantErr      string
		wantAbsent   bool
		wantCalls    []string
	}{
		{name: "a file of the volume is read", want: id, wantCalls: []string{inspect, create, read, remove}},
		{name: "a missing volume is neither created nor mounted", noVolume: true, wantErr: "volume " + volume, wantAbsent: true, wantCalls: []string{inspect}},
		{name: "a missing image leaves nothing to remove and does not say the file is absent", noImage: true, wantErr: "helper container of " + image, wantCalls: []string{inspect, create}},
		{name: "the helper is removed when the file is not there", noFile: true, wantErr: "no such object", wantAbsent: true, wantCalls: []string{inspect, create, read, remove}},
		{name: "the helper is removed after the caller's context has ended", callerCancel: true, wantErr: "context canceled", wantCalls: []string{inspect, create, read, remove}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				mx      sync.Mutex
				created struct {
					Image      string
					HostConfig struct {
						NetworkMode string
						Mounts      []mount.Mount
					}
				}
			)
			routes := map[string]http.HandlerFunc{
				"DELETE /containers/helper": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
			}
			if !tt.noVolume {
				routes["GET /volumes/"+volume] = checkerJSON(http.StatusOK, `{"Name":"`+volume+`"}`)
			}
			if !tt.noImage {
				routes[create] = func(w http.ResponseWriter, r *http.Request) {
					mx.Lock()
					defer mx.Unlock()
					if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
						t.Errorf("create body: %v", err)
					}
					checkerJSON(http.StatusCreated, `{"Id":"helper"}`)(w, r)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch {
			case tt.callerCancel:
				routes["GET /containers/helper/archive"] = func(_ http.ResponseWriter, r *http.Request) {
					cancel()
					select {
					case <-r.Context().Done():
					case <-time.After(10 * time.Second):
						t.Error("the read went on after the caller's context had ended")
					}
				}
			case !tt.noFile:
				routes["GET /containers/helper/archive"] = serverFilesArchive(t, tar.TypeReg, id)
			}
			daemon := checkerFakeDaemon(t, routes)
			files := dockerServerFiles{cli: checkerDockerClient(t, daemon.addr)}

			got, err := files.VolumeFile(ctx, image, volume, "/opt/pentagi/data", "/opt/pentagi/data/installation_id")

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("VolumeFile = %q, %v; want an error mentioning %q", got, err, tt.wantErr)
				}
			} else if err != nil || string(got) != tt.want {
				t.Fatalf("VolumeFile = %q, %v; want %q", got, err, tt.want)
			}
			if absent := errors.Is(err, fs.ErrNotExist); absent != tt.wantAbsent {
				t.Errorf("errors.Is(%v, fs.ErrNotExist) = %t, want %t", err, absent, tt.wantAbsent)
			}
			if got := daemon.requests(); !slices.Equal(got, tt.wantCalls) {
				t.Errorf("requests = %q, want %q", got, tt.wantCalls)
			}
			if tt.noVolume {
				return
			}
			mx.Lock()
			defer mx.Unlock()
			wantMounts := []mount.Mount{{
				Type: mount.TypeVolume, Source: volume, Target: "/opt/pentagi/data", ReadOnly: true,
				VolumeOptions: &mount.VolumeOptions{NoCopy: true},
			}}
			if tt.noImage {
				return
			}
			if created.Image != image || created.HostConfig.NetworkMode != "none" || !reflect.DeepEqual(created.HostConfig.Mounts, wantMounts) {
				t.Errorf("helper = %+v, want image %s, no network and the volume mounted read-only", created, image)
			}
		})
	}
}

// The layout constants are facts of docker-compose.yml, the Dockerfile and pkg/config, and must change with them.
func TestServerFiles_Layout_MatchesTheShippedComposeFileImageAndConfig(t *testing.T) {
	compose, err := os.ReadFile("../files/fs/docker-compose.yml")
	if err != nil {
		t.Fatalf("read the shipped compose file: %v", err)
	}
	dockerfile, err := os.ReadFile("../../../../Dockerfile")
	if err != nil {
		t.Fatalf("read the Dockerfile: %v", err)
	}
	for _, fact := range []string{
		"image: ${PENTAGI_IMAGE:-" + DefaultPentagiImage + "}",
		"container_name: " + PentagiContainerName + "\n",
		"- DATA_DIR=${DATA_DIR:-}\n",
		"- ${PENTAGI_DATA_DIR:-" + PentagiDataVolume + "}:" + PentagiDataMount + "\n",
	} {
		if !strings.Contains(string(compose), fact) {
			t.Errorf("docker-compose.yml does not carry %q", fact)
		}
	}
	if !strings.Contains(string(dockerfile), "\nWORKDIR "+PentagiWorkDir+"\n") {
		t.Errorf("the image's working directory is not %s", PentagiWorkDir)
	}
	field, _ := reflect.TypeOf(config.Config{}).FieldByName("DataDir")
	if got := field.Tag.Get("envDefault"); got != PentagiDefaultDataDir {
		t.Errorf("the server's DATA_DIR defaults to %q, not %q", got, PentagiDefaultDataDir)
	}
}
