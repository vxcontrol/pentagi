package checker

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"sync"
	"testing"

	"pentagi/cmd/installer/loader"

	"github.com/moby/moby/client"
)

// composeFiles are the deployment descriptors the installer ships and extracts.
var composeFiles = []string{
	"../files/fs/docker-compose.yml",
	"../files/fs/docker-compose-graphiti.yml",
	"../files/fs/docker-compose-langfuse.yml",
	"../files/fs/docker-compose-observability.yml",
}

type mockState struct {
	vars    map[string]loader.EnvVar
	envPath string
}

func (m *mockState) GetVar(key string) (loader.EnvVar, bool) {
	if val, exists := m.vars[key]; exists {
		return val, true
	}
	return loader.EnvVar{}, false
}

func (m *mockState) GetVars(names []string) (map[string]loader.EnvVar, map[string]bool) {
	return m.vars, make(map[string]bool, len(names))
}

func (m *mockState) GetEnvPath() string                     { return m.envPath }
func (m *mockState) Exists() bool                           { return true }
func (m *mockState) Reset() error                           { return nil }
func (m *mockState) Commit() error                          { return nil }
func (m *mockState) IsDirty() bool                          { return false }
func (m *mockState) GetEulaConsent(string) bool             { return true }
func (m *mockState) SetEulaConsent(string) error            { return nil }
func (m *mockState) SetStack(stack []string) error          { return nil }
func (m *mockState) GetStack() []string                     { return []string{} }
func (m *mockState) SetVar(name, value string) error        { return nil }
func (m *mockState) ResetVar(name string) error             { return nil }
func (m *mockState) SetVars(vars map[string]string) error   { return nil }
func (m *mockState) ResetVars(names []string) error         { return nil }
func (m *mockState) GetAllVars() map[string]loader.EnvVar   { return m.vars }
func (m *mockState) WriteVars(vars map[string]string) error { return nil }

var checkerAPIVersion = regexp.MustCompile(`^/v[0-9.]+`)

// checkerDaemon is a fake daemon answering only its "METHOD /path" routes; anything
// else is a missing object. It records every request as "METHOD /path?query", unescaped.
type checkerDaemon struct {
	addr string
	mx   sync.Mutex
	seen []string
}

func (d *checkerDaemon) requests() []string {
	d.mx.Lock()
	defer d.mx.Unlock()
	return slices.Clone(d.seen)
}

func checkerFakeDaemon(t *testing.T, routes map[string]http.HandlerFunc) *checkerDaemon {
	t.Helper()
	daemon := &checkerDaemon{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + checkerAPIVersion.ReplaceAllString(r.URL.Path, "")
		request := route
		if query, err := url.QueryUnescape(r.URL.RawQuery); err == nil && query != "" {
			request += "?" + query
		}
		daemon.mx.Lock()
		daemon.seen = append(daemon.seen, request)
		daemon.mx.Unlock()

		if handler, ok := routes[route]; ok {
			handler(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"message":"no such object: %s"}`, r.URL.Path)
	}))
	t.Cleanup(server.Close)
	daemon.addr = server.Listener.Addr().String()
	return daemon
}

// checkerFakeDocker is a client of a checkerDaemon.
func checkerFakeDocker(t *testing.T, routes map[string]http.HandlerFunc) *client.Client {
	t.Helper()
	return checkerDockerClient(t, checkerFakeDaemon(t, routes).addr)
}

func checkerDockerClient(t *testing.T, addr string) *client.Client {
	t.Helper()
	cli, err := client.New(client.WithHost("tcp://"+addr), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}
	t.Cleanup(func() { cli.Close() })
	return cli
}

// checkerJSON answers a route with a fixed status and JSON body.
func checkerJSON(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write([]byte(body))
	}
}

// serverFilesArchive answers as the daemon does: a tar of the path, its stat in a header the client requires.
func serverFilesArchive(t *testing.T, typeflag byte, content string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var buffer bytes.Buffer
		archive := tar.NewWriter(&buffer)
		header := &tar.Header{Name: "installation_id", Typeflag: typeflag, Mode: 0o644, Size: int64(len(content))}
		if typeflag == tar.TypeDir {
			header.Size = 0
		}
		if err := archive.WriteHeader(header); err != nil {
			t.Errorf("tar header: %v", err)
		}
		if typeflag != tar.TypeDir {
			if _, err := io.WriteString(archive, content); err != nil {
				t.Errorf("tar content: %v", err)
			}
		}
		if err := archive.Close(); err != nil {
			t.Errorf("tar close: %v", err)
		}
		stat, _ := json.Marshal(map[string]any{"name": "installation_id", "size": header.Size, "mode": 0o644})
		w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString(stat))
		w.Header().Set("Content-Type", "application/x-tar")
		_, _ = w.Write(buffer.Bytes())
	}
}
