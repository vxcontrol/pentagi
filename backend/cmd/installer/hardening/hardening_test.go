package hardening

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"pentagi/cmd/installer/checker"
	"pentagi/cmd/installer/loader"
	"pentagi/cmd/installer/wizard/logger"

	"github.com/google/uuid"
)

const hardeningUUID = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`

// hardeningInstallationID is a valid INSTALLATION_ID that no host derives.
const hardeningInstallationID = "3f2a6c1d-8b4e-4d7f-9a0b-1c2d3e4f5a6b"

// hardeningEnvExample loads the .env.example shipped at the repository root.
func hardeningEnvExample(t *testing.T) map[string]loader.EnvVar {
	t.Helper()
	envFile, err := loader.LoadEnvFile("../../../../.env.example")
	if err != nil {
		t.Fatalf("load .env.example: %v", err)
	}
	return envFile.GetAll()
}

func TestHardening_RandomString_GeneratesWhatThePolicyAsks(t *testing.T) {
	tests := []struct {
		name    string
		policy  HardeningPolicy
		want    string // a regular expression for the whole value
		random  bool   // a second call returns another value
		wantErr string
	}{
		{"empty alphanumeric", HardeningPolicy{Type: HardeningPolicyTypeDefault}, `^$`, false, ""},
		{"alphanumeric", HardeningPolicy{Type: HardeningPolicyTypeDefault, Length: 10}, `^[0-9a-zA-Z]{10}$`, true, ""},
		{"empty hex", HardeningPolicy{Type: HardeningPolicyTypeHex}, `^$`, false, ""},
		{"even hex", HardeningPolicy{Type: HardeningPolicyTypeHex, Length: 16}, `^[0-9a-f]{16}$`, true, ""},
		{"odd hex", HardeningPolicy{Type: HardeningPolicyTypeHex, Length: 7}, `^[0-9a-f]{7}$`, true, ""},
		{"uuid without a prefix", HardeningPolicy{Type: HardeningPolicyTypeUUID}, `^` + hardeningUUID, true, ""},
		{"uuid with a prefix", HardeningPolicy{Type: HardeningPolicyTypeUUID, Prefix: "pk-lf-"}, `^pk-lf-` + hardeningUUID, true, ""},
		{"bool true", HardeningPolicy{Type: HardeningPolicyTypeBoolTrue}, `^true$`, false, ""},
		{"bool false", HardeningPolicy{Type: HardeningPolicyTypeBoolFalse}, `^false$`, false, ""},
		{"an unknown type", HardeningPolicy{Type: "invalid"}, "", false, "invalid hardening policy type: invalid"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := randomString(tt.policy)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("randomString: %v", err)
			}
			if !regexp.MustCompile(tt.want).MatchString(got) {
				t.Errorf("randomString = %q, want a match for %s", got, tt.want)
			}
			if again, err := randomString(tt.policy); tt.random && (err != nil || again == got) {
				t.Errorf("a second randomString = %q (err %v), want a value other than %q", again, err, got)
			}
		})
	}
}

func TestHardening_UpdateDefaultValues_FillsOnlyAnEmptyDefault(t *testing.T) {
	vars := map[string]loader.EnvVar{
		"COOKIE_SIGNING_SALT":        {Name: "COOKIE_SIGNING_SALT"},
		"LANGFUSE_POSTGRES_PASSWORD": {Name: "LANGFUSE_POSTGRES_PASSWORD", Default: "custom"},
		"UNKNOWN_VAR":                {Name: "UNKNOWN_VAR"},
	}

	updateDefaultValues(vars)

	got := map[string]string{}
	for name, envVar := range vars {
		got[name] = envVar.Default
	}
	want := map[string]string{"COOKIE_SIGNING_SALT": "salt", "LANGFUSE_POSTGRES_PASSWORD": "custom", "UNKNOWN_VAR": ""}
	if !maps.Equal(got, want) {
		t.Errorf("defaults = %v, want %v", got, want)
	}
}

func TestHardening_ReplaceDefaultValues_ReplacesOnlyADefaultValue(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		policy  HardeningPolicyType
		want    string // a regular expression for the resulting value
		changed bool
		wantErr string
	}{
		{"a default value is regenerated", "default", HardeningPolicyTypeDefault, `^[0-9a-zA-Z]{10}$`, true, ""},
		{"a custom value is kept", "custom", HardeningPolicyTypeDefault, `^custom$`, false, ""},
		{"an unknown policy type fails", "default", "invalid", "", false, "failed to generate random string for TEST_VAR"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &mockState{}
			vars := map[string]loader.EnvVar{"TEST_VAR": {Name: "TEST_VAR", Value: tt.value, Default: "default"}}

			changed, err := replaceDefaultValues(st, vars, map[string]HardeningPolicy{"TEST_VAR": {Type: tt.policy, Length: 10}})

			if changed != tt.changed {
				t.Errorf("changed = %t, want %t", changed, tt.changed)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("replaceDefaultValues: %v", err)
			}
			got := vars["TEST_VAR"]
			if !regexp.MustCompile(tt.want).MatchString(got.Value) || got.IsChanged != tt.changed {
				t.Errorf("TEST_VAR = %q (changed %t), want a match for %s", got.Value, got.IsChanged, tt.want)
			}
			if staged, ok := st.vars["TEST_VAR"]; ok != tt.changed || (ok && staged.Value != got.Value) {
				t.Errorf("state holds %q for TEST_VAR (staged %t), want the new value staged only when replaced", staged.Value, ok)
			}
		})
	}
}

func TestHardening_SyncValueToState_KeepsThePreviousValueAsDefault(t *testing.T) {
	for _, newValue := range []string{"new_value", ""} {
		st := &mockState{}

		got, err := syncValueToState(st, loader.EnvVar{Name: "TEST_VAR", Value: "old_value"}, newValue)
		if err != nil {
			t.Fatalf("syncValueToState(%q): %v", newValue, err)
		}

		if staged := st.vars["TEST_VAR"]; staged.Value != newValue || !staged.IsChanged {
			t.Errorf("state holds %q (changed %t), want %q staged", staged.Value, staged.IsChanged, newValue)
		}
		if got.Value != newValue || got.Default != "old_value" {
			t.Errorf("returned %q with default %q, want %q with default %q", got.Value, got.Default, newValue, "old_value")
		}
	}
}

// A .env.example value that differs from its hardening default is never regenerated on a fresh install.
func TestHardening_VarsForHardening_ShipInEnvExampleWithTheirDefaults(t *testing.T) {
	example := hardeningEnvExample(t)

	for area, names := range varsForHardening {
		for _, name := range names {
			def, hasDefault := varsForHardeningDefault[name]
			envVar, loaded := example[name]
			switch {
			case !hasDefault:
				t.Errorf("%s (%s) has no hardening default", name, area)
			case !loaded || !envVar.IsPresent():
				t.Errorf("%s (%s) is missing from .env.example", name, area)
			case envVar.Value != def:
				t.Errorf(".env.example ships %s=%q, hardening treats %q as its default", name, envVar.Value, def)
			}
		}
	}
}

func TestHardening_DoHardening_RegeneratesOnlyTheSecretsOfAFreshStack(t *testing.T) {
	secrets := []struct{ area, name, shape string }{
		{"pentagi", "COOKIE_SIGNING_SALT", `^[0-9a-f]{32}$`},
		{"pentagi", "PENTAGI_POSTGRES_PASSWORD", `^[0-9a-zA-Z]{18}$`},
		{"pentagi", "LOCAL_SCRAPER_USERNAME", `^[0-9a-zA-Z]{10}$`},
		{"pentagi", "LOCAL_SCRAPER_PASSWORD", `^[0-9a-zA-Z]{12}$`},
		{"graphiti", "NEO4J_PASSWORD", `^[0-9a-zA-Z]{18}$`},
		{"langfuse", "LANGFUSE_POSTGRES_PASSWORD", `^[0-9a-zA-Z]{18}$`},
		{"langfuse", "LANGFUSE_CLICKHOUSE_PASSWORD", `^[0-9a-zA-Z]{18}$`},
		{"langfuse", "LANGFUSE_S3_ACCESS_KEY_ID", `^[0-9a-zA-Z]{20}$`},
		{"langfuse", "LANGFUSE_S3_SECRET_ACCESS_KEY", `^[0-9a-zA-Z]{40}$`},
		{"langfuse", "LANGFUSE_REDIS_AUTH", `^[0-9a-f]{48}$`},
		{"langfuse", "LANGFUSE_SALT", `^[0-9a-f]{28}$`},
		{"langfuse", "LANGFUSE_ENCRYPTION_KEY", `^[0-9a-f]{64}$`},
		{"langfuse", "LANGFUSE_NEXTAUTH_SECRET", `^[0-9a-f]{32}$`},
		{"langfuse", "LANGFUSE_INIT_PROJECT_PUBLIC_KEY", `^pk-lf-` + hardeningUUID},
		{"langfuse", "LANGFUSE_INIT_PROJECT_SECRET_KEY", `^sk-lf-` + hardeningUUID},
		{"langfuse", "LANGFUSE_AUTH_DISABLE_SIGNUP", `^true$`},
	}
	langfuseSync := map[string]string{
		"LANGFUSE_PROJECT_ID": "LANGFUSE_INIT_PROJECT_ID",
		"LANGFUSE_PUBLIC_KEY": "LANGFUSE_INIT_PROJECT_PUBLIC_KEY",
		"LANGFUSE_SECRET_KEY": "LANGFUSE_INIT_PROJECT_SECRET_KEY",
	}
	example := hardeningEnvExample(t)

	tests := []struct {
		name     string
		check    checker.CheckResult
		custom   map[string]string // values the user changed away from .env.example
		hardened string            // the areas whose secrets are regenerated
	}{
		{"a fresh langfuse is regenerated", checker.CheckResult{PentagiInstalled: true, GraphitiInstalled: true}, nil, "langfuse"},
		{"a fresh pentagi is regenerated", checker.CheckResult{GraphitiInstalled: true, LangfuseInstalled: true}, nil, "pentagi"},
		{"a fresh graphiti is regenerated", checker.CheckResult{PentagiInstalled: true, LangfuseInstalled: true}, nil, "graphiti"},
		{"a fresh installation regenerates every stack", checker.CheckResult{}, nil, "pentagi graphiti langfuse"},
		{"installed stacks keep their secrets", checker.CheckResult{
			PentagiInstalled: true, GraphitiInstalled: true, LangfuseInstalled: true,
			PentagiVolumesExist: true, GraphitiVolumesExist: true, LangfuseVolumesExist: true,
		}, nil, ""},
		{"langfuse volumes left behind keep its secrets", checker.CheckResult{
			PentagiInstalled: true, GraphitiInstalled: true, LangfuseVolumesExist: true,
		}, nil, ""},
		{"pentagi volumes left behind keep its secrets", checker.CheckResult{
			GraphitiInstalled: true, LangfuseInstalled: true, PentagiVolumesExist: true,
		}, nil, ""},
		{"graphiti volumes left behind keep its secrets", checker.CheckResult{
			PentagiInstalled: true, LangfuseInstalled: true, GraphitiVolumesExist: true,
		}, nil, ""},
		{"volumes left behind by every stack keep every secret", checker.CheckResult{
			PentagiVolumesExist: true, GraphitiVolumesExist: true, LangfuseVolumesExist: true,
		}, nil, ""},
		{"a custom langfuse secret is kept", checker.CheckResult{PentagiInstalled: true, GraphitiInstalled: true},
			map[string]string{"LANGFUSE_SALT": "custom"}, "langfuse"},
		{"custom scraper credentials and url are kept", checker.CheckResult{GraphitiInstalled: true, LangfuseInstalled: true},
			map[string]string{
				"LOCAL_SCRAPER_USERNAME": "customuser", "LOCAL_SCRAPER_PASSWORD": "custompass",
				"SCRAPER_PRIVATE_URL": "https://customuser:custompass@scraper/",
			}, "pentagi"},
		{"a custom scraper url is kept while its default password is regenerated",
			checker.CheckResult{GraphitiInstalled: true, LangfuseInstalled: true},
			map[string]string{
				"LOCAL_SCRAPER_USERNAME": "customuser", "SCRAPER_PRIVATE_URL": "https://customuser:somepass@scraper/",
			}, "pentagi"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &mockState{vars: maps.Clone(example)}
			st.vars["INSTALLATION_ID"] = loader.EnvVar{Name: "INSTALLATION_ID", Value: hardeningInstallationID}
			for name, value := range tt.custom {
				envVar := st.vars[name]
				envVar.Value = value
				st.vars[name] = envVar
			}
			before := maps.Clone(st.vars)
			hardened := map[string]bool{}
			for _, area := range strings.Fields(tt.hardened) {
				hardened[area] = true
			}

			if err := DoHardening(st, tt.check); err != nil {
				t.Fatalf("DoHardening: %v", err)
			}

			regenerated := map[string]bool{}
			for _, secret := range secrets {
				if _, custom := tt.custom[secret.name]; custom || !hardened[secret.area] {
					continue
				}
				regenerated[secret.name] = true
				got := st.vars[secret.name]
				if !regexp.MustCompile(secret.shape).MatchString(got.Value) || !got.IsChanged || got.Value == before[secret.name].Value {
					t.Errorf("%s = %q (changed %t, shipped %q), want a fresh value matching %s",
						secret.name, got.Value, got.IsChanged, before[secret.name].Value, secret.shape)
				}
			}
			if hardened["langfuse"] {
				for target, source := range langfuseSync {
					regenerated[target] = true
					if got, want := st.vars[target].Value, st.vars[source].Value; got != want {
						t.Errorf("%s = %q, want %s's %q", target, got, source, want)
					}
				}
			}
			if _, custom := tt.custom["SCRAPER_PRIVATE_URL"]; hardened["pentagi"] && !custom {
				regenerated["SCRAPER_PRIVATE_URL"] = true
				want := "https://" + st.vars["LOCAL_SCRAPER_USERNAME"].Value + ":" +
					st.vars["LOCAL_SCRAPER_PASSWORD"].Value + "@scraper/"
				if got := st.vars["SCRAPER_PRIVATE_URL"].Value; got != want {
					t.Errorf("SCRAPER_PRIVATE_URL = %q, want %q", got, want)
				}
			}
			for name, got := range st.vars {
				if !regenerated[name] && got.Value != before[name].Value {
					t.Errorf("%s changed from %q to %q", name, before[name].Value, got.Value)
				}
			}
			wantCommits := 0
			if tt.hardened != "" {
				wantCommits = 1
			}
			if st.commits != wantCommits {
				t.Errorf("committed %d times, want %d", st.commits, wantCommits)
			}
		})
	}
}

// hardeningServerFiles serves and records reads keyed "container <name> <path>" and "volume <image> <volume> <mount> <path>".
type hardeningServerFiles struct {
	files    map[string]string
	failures map[string]error
	reads    []string
}

func (f *hardeningServerFiles) read(ctx context.Context, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.reads = append(f.reads, key)
	if err, ok := f.failures[key]; ok {
		return nil, err
	}
	if content, ok := f.files[key]; ok {
		return []byte(content), nil
	}
	return nil, fs.ErrNotExist
}

func (f *hardeningServerFiles) ContainerFile(ctx context.Context, container, path string) ([]byte, error) {
	return f.read(ctx, "container "+container+" "+path)
}

func (f *hardeningServerFiles) VolumeFile(ctx context.Context, image, volume, mountPath, path string) ([]byte, error) {
	return f.read(ctx, "volume "+image+" "+volume+" "+mountPath+" "+path)
}

func TestHardening_DoHardening_KeepsAValidInstallationID(t *testing.T) {
	const (
		hostID      = "5b8e1a2c-3d4f-4a6b-8c9d-0e1f2a3b4c5d"
		containerID = "9c0d1e2f-3a4b-4c5d-8e6f-7a8b9c0d1e2f"
		volumeID    = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5e"
		machineID   = "e4d3c2b1-a0f9-4e8d-b7c6-5a4b3c2d1e0f"
	)
	previous := machineInstallationID
	machineInstallationID = func() uuid.UUID { return uuid.MustParse(machineID) }
	t.Cleanup(func() { machineInstallationID = previous })

	const (
		containerFile = "container pentagi /opt/pentagi/data/installation_id"
		volumeFile    = "volume vxcontrol/pentagi:latest mypentagi_pentagi-data /opt/pentagi/data /opt/pentagi/data/installation_id"
	)
	example := hardeningEnvExample(t)

	daemonFailure := errors.New("Error response from daemon: No such image: vxcontrol/pentagi:latest")

	tests := []struct {
		name      string
		env       map[string]string // "{env}" stands for the directory of the environment file
		hostFiles map[string]string // under the directory of the environment file
		hostDirs  []string          // directories where a file is looked for: its read fails, also for root
		home      bool              // the directory of the environment file is also $HOME
		pentagi   checker.CheckResult
		noDocker  bool
		files     map[string]string
		failures  map[string]error
		want      string
		wantReads []string
	}{
		{
			name:    "a valid id stays",
			env:     map[string]string{"INSTALLATION_ID": hardeningInstallationID},
			pentagi: checker.CheckResult{PentagiInstalled: true, PentagiVolumesExist: true},
			files:   map[string]string{containerFile: containerID},
			want:    hardeningInstallationID,
		},
		{
			name:      "an empty id takes the server's from a host directory",
			env:       map[string]string{"PENTAGI_DATA_DIR": "{env}/host-data"},
			hostFiles: map[string]string{"host-data/installation_id": hostID},
			pentagi:   checker.CheckResult{PentagiInstalled: true},
			files:     map[string]string{containerFile: containerID},
			want:      hostID,
		},
		{
			name:      "a relative host directory and DATA_DIR resolve as compose and the server resolve them",
			env:       map[string]string{"PENTAGI_DATA_DIR": "./host-data", "DATA_DIR": "data/tenant"},
			hostFiles: map[string]string{"host-data/tenant/installation_id": hostID, "host-data/installation_id": volumeID},
			want:      hostID,
		},
		{
			name:      "a host directory under ~ is in the home of the user running compose",
			env:       map[string]string{"PENTAGI_DATA_DIR": "~/host-data"},
			hostFiles: map[string]string{"host-data/installation_id": hostID},
			home:      true,
			want:      hostID,
		},
		{
			name:      "a host directory without the file leaves the container to read",
			env:       map[string]string{"PENTAGI_DATA_DIR": "{env}/host-data"},
			pentagi:   checker.CheckResult{PentagiInstalled: true},
			files:     map[string]string{containerFile: containerID},
			want:      containerID,
			wantReads: []string{containerFile},
		},
		{
			name:      "a host file that cannot be read leaves the container to read",
			env:       map[string]string{"PENTAGI_DATA_DIR": "{env}/host-data"},
			hostDirs:  []string{"host-data/installation_id"},
			pentagi:   checker.CheckResult{PentagiInstalled: true},
			files:     map[string]string{containerFile: containerID},
			want:      containerID,
			wantReads: []string{containerFile},
		},
		{
			name:     "an unreadable host file and no container leave the id as it is",
			env:      map[string]string{"PENTAGI_DATA_DIR": "{env}/host-data"},
			hostDirs: []string{"host-data/installation_id"},
			pentagi:  checker.CheckResult{PentagiVolumesExist: true},
			want:     "",
		},
		{
			name:      "an empty id takes the server's out of a stopped container",
			pentagi:   checker.CheckResult{PentagiInstalled: true, PentagiVolumesExist: true},
			files:     map[string]string{containerFile: containerID, volumeFile: volumeID},
			want:      containerID,
			wantReads: []string{containerFile},
		},
		{
			name:      "a container without the file takes the machine's",
			pentagi:   checker.CheckResult{PentagiInstalled: true, PentagiVolumesExist: true},
			want:      machineID,
			wantReads: []string{containerFile},
		},
		{
			name:      "a container read that fails leaves the id as it is",
			pentagi:   checker.CheckResult{PentagiInstalled: true, PentagiVolumesExist: true},
			failures:  map[string]error{containerFile: daemonFailure},
			want:      "",
			wantReads: []string{containerFile},
		},
		{
			name:      "the container is read at its DATA_DIR",
			env:       map[string]string{"DATA_DIR": "state"},
			pentagi:   checker.CheckResult{PentagiInstalled: true},
			files:     map[string]string{"container pentagi /opt/pentagi/state/installation_id": containerID},
			want:      containerID,
			wantReads: []string{"container pentagi /opt/pentagi/state/installation_id"},
		},
		{
			name:      "an empty id takes the server's out of its volume when the container is gone",
			pentagi:   checker.CheckResult{PentagiVolumesExist: true},
			files:     map[string]string{volumeFile: volumeID},
			want:      volumeID,
			wantReads: []string{volumeFile},
		},
		{
			name:      "a volume without the file takes the machine's",
			pentagi:   checker.CheckResult{PentagiVolumesExist: true},
			want:      machineID,
			wantReads: []string{volumeFile},
		},
		{
			name:      "a volume read that fails leaves the id as it is",
			pentagi:   checker.CheckResult{PentagiVolumesExist: true},
			failures:  map[string]error{volumeFile: daemonFailure},
			want:      "",
			wantReads: []string{volumeFile},
		},
		{
			name:    "the volume is the one of the project and image the environment file names",
			env:     map[string]string{"COMPOSE_PROJECT_NAME": "stack", "PENTAGI_IMAGE": "registry.local/pentagi:2.0"},
			pentagi: checker.CheckResult{PentagiVolumesExist: true},
			files: map[string]string{
				"volume registry.local/pentagi:2.0 stack_pentagi-data /opt/pentagi/data /opt/pentagi/data/installation_id": volumeID,
			},
			want: volumeID,
			wantReads: []string{
				"volume registry.local/pentagi:2.0 stack_pentagi-data /opt/pentagi/data /opt/pentagi/data/installation_id",
			},
		},
		{
			name:    "a DATA_DIR off the mount is not looked for in the volume",
			env:     map[string]string{"DATA_DIR": "/opt/pentagi/database"},
			pentagi: checker.CheckResult{PentagiVolumesExist: true},
			files: map[string]string{
				"volume vxcontrol/pentagi:latest mypentagi_pentagi-data /opt/pentagi/data /opt/pentagi/database/installation_id": volumeID,
			},
			want: machineID,
		},
		{
			name:    "a host directory is not read through a helper",
			env:     map[string]string{"PENTAGI_DATA_DIR": "{env}/host-data"},
			pentagi: checker.CheckResult{PentagiVolumesExist: true},
			want:    machineID,
		},
		{
			name: "an empty id on a new installation takes the machine's",
			want: machineID,
		},
		{
			name: "an id that is not a UUID is replaced",
			env:  map[string]string{"INSTALLATION_ID": "pentagi-installation"},
			want: machineID,
		},
		{
			name:      "a server file the server would refuse is not taken",
			pentagi:   checker.CheckResult{PentagiInstalled: true},
			files:     map[string]string{containerFile: containerID + "\n"},
			want:      machineID,
			wantReads: []string{containerFile},
		},
		{
			name:     "without docker access the id is left as it is",
			pentagi:  checker.CheckResult{PentagiInstalled: true, PentagiVolumesExist: true},
			noDocker: true,
			want:     "",
		},
		{
			name:      "without docker access a host directory is still read",
			env:       map[string]string{"PENTAGI_DATA_DIR": "{env}/host-data"},
			hostFiles: map[string]string{"host-data/installation_id": hostID},
			pentagi:   checker.CheckResult{PentagiInstalled: true, PentagiVolumesExist: true},
			noDocker:  true,
			want:      hostID,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envDir := filepath.Join(t.TempDir(), "My.PentAGI")
			if tt.home {
				t.Setenv("HOME", envDir)
			}
			for _, name := range tt.hostDirs {
				if err := os.MkdirAll(filepath.Join(envDir, filepath.FromSlash(name)), 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", name, err)
				}
			}
			for name, content := range tt.hostFiles {
				file := filepath.Join(envDir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatalf("mkdir for %s: %v", name, err)
				}
				if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
					t.Fatalf("write %s: %v", name, err)
				}
			}
			st := &mockState{vars: maps.Clone(example), envPath: filepath.Join(envDir, ".env")}
			for name, value := range tt.env {
				envVar := st.vars[name]
				envVar.Name, envVar.Value = name, strings.ReplaceAll(value, "{env}", envDir)
				st.vars[name] = envVar
			}
			before := st.vars["INSTALLATION_ID"].Value
			files := &hardeningServerFiles{files: tt.files, failures: tt.failures}
			check := tt.pentagi
			check.GraphitiInstalled, check.LangfuseInstalled = true, true
			if !tt.noDocker {
				check.ServerFiles = files
			}

			if err := DoHardening(st, check); err != nil {
				t.Fatalf("DoHardening: %v", err)
			}

			if got := st.vars["INSTALLATION_ID"].Value; got != tt.want {
				t.Errorf("INSTALLATION_ID = %q, want %q", got, tt.want)
			}
			if !slices.Equal(files.reads, tt.wantReads) {
				t.Errorf("read %q, want %q", files.reads, tt.wantReads)
			}
			wantCommits := 1
			if tt.want == before {
				wantCommits = 0
			}
			if st.commits != wantCommits {
				t.Errorf("committed %d times, want %d", st.commits, wantCommits)
			}
		})
	}
}

func TestHardening_DoHardening_ClearsALicenseKeyNotValidTodayAndLeavesAnUnreadableOne(t *testing.T) {
	example := hardeningEnvExample(t)
	var log bytes.Buffer
	logger.SetOutput(&log)
	t.Cleanup(func() { logger.SetOutput(io.Discard) })

	for _, tt := range []struct {
		name, key  string
		cleared    bool
		unreadable bool
	}{
		{name: "not a key at all", key: "NOT-A-REAL-LICENSE", unreadable: true},
		{name: "a key whose checksum does not hold", key: "IKNG-P26E-9TWK-W7G9", unreadable: true},
		{name: "a key with an unmatched quote", key: `"VNEH-9E9D-E3MU-CYKO'`, unreadable: true},
		{name: "an expired key", key: "NOLR-7WY6-WA67-OHJQ", cleared: true},
		{name: "an expired key in double quotes", key: `"NOLR-7WY6-WA67-OHJQ"`, cleared: true},
		{name: "a valid key", key: "VNEH-9E9D-E3MU-CYKO"},
		{name: "a valid key in single quotes", key: `'VNEH-9E9D-E3MU-CYKO'`},
		{name: "empty quotes", key: `""`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			log.Reset()
			st := &mockState{vars: maps.Clone(example)}
			st.vars["INSTALLATION_ID"] = loader.EnvVar{Name: "INSTALLATION_ID", Value: hardeningInstallationID}
			licenseKey := st.vars["LICENSE_KEY"]
			licenseKey.Value = tt.key
			st.vars["LICENSE_KEY"] = licenseKey

			if err := DoHardening(st, checker.CheckResult{}); err != nil {
				t.Fatalf("DoHardening() = %v, want the installer to start", err)
			}

			got := st.vars["LICENSE_KEY"]
			if tt.cleared && got.Value != "" {
				t.Errorf("LICENSE_KEY = %q, want it cleared", got.Value)
			}
			if !tt.cleared && got != licenseKey {
				t.Errorf("LICENSE_KEY = %+v, want it left as it was", got)
			}
			if st.commits != 1 {
				t.Errorf("committed %d times, want the secrets of the fresh stacks hardened past the key", st.commits)
			}
			if said := strings.Contains(log.String(), "LICENSE_KEY cannot be read"); said != tt.unreadable {
				t.Errorf("the log says the key cannot be read: %v, want %v:\n%s", said, tt.unreadable, log.String())
			}
			bare := strings.Trim(tt.key, `"'`)
			if bare != "" && (strings.Contains(log.String(), bare) || strings.Contains(log.String(), strings.ReplaceAll(bare, "-", ""))) {
				t.Errorf("the log names the key:\n%s", log.String())
			}
		})
	}
}

func TestHardening_SyncLangfuseState_CopiesTheInitKeysIntoEmptyVars(t *testing.T) {
	const (
		projectID = "cm47619l0000872mcd2dlbqwb"
		publicKey = "pk-lf-12345678-1234-1234-1234-123456789abc"
		secretKey = "sk-lf-87654321-4321-4321-4321-cba987654321"
	)
	tests := []struct {
		name    string
		vars    map[string]string
		want    map[string]string
		synced  []string
		changed bool
	}{
		{
			name: "empty vars take the init keys",
			vars: map[string]string{
				"LANGFUSE_PROJECT_ID": "", "LANGFUSE_PUBLIC_KEY": "", "LANGFUSE_SECRET_KEY": "",
				"LANGFUSE_INIT_PROJECT_ID": projectID, "LANGFUSE_INIT_PROJECT_PUBLIC_KEY": publicKey,
				"LANGFUSE_INIT_PROJECT_SECRET_KEY": secretKey,
			},
			want: map[string]string{
				"LANGFUSE_PROJECT_ID": projectID, "LANGFUSE_PUBLIC_KEY": publicKey, "LANGFUSE_SECRET_KEY": secretKey,
				"LANGFUSE_INIT_PROJECT_ID": projectID, "LANGFUSE_INIT_PROJECT_PUBLIC_KEY": publicKey,
				"LANGFUSE_INIT_PROJECT_SECRET_KEY": secretKey,
			},
			synced:  []string{"LANGFUSE_PROJECT_ID", "LANGFUSE_PUBLIC_KEY", "LANGFUSE_SECRET_KEY"},
			changed: true,
		},
		{
			name: "a value the user set is kept",
			vars: map[string]string{
				"LANGFUSE_PROJECT_ID": "existing-project-id", "LANGFUSE_PUBLIC_KEY": "",
				"LANGFUSE_INIT_PROJECT_ID": projectID, "LANGFUSE_INIT_PROJECT_PUBLIC_KEY": publicKey,
			},
			want: map[string]string{
				"LANGFUSE_PROJECT_ID": "existing-project-id", "LANGFUSE_PUBLIC_KEY": publicKey,
				"LANGFUSE_INIT_PROJECT_ID": projectID, "LANGFUSE_INIT_PROJECT_PUBLIC_KEY": publicKey,
			},
			synced:  []string{"LANGFUSE_PUBLIC_KEY"},
			changed: true,
		},
		{
			name: "no init key leaves the var empty",
			vars: map[string]string{"LANGFUSE_PROJECT_ID": ""},
			want: map[string]string{"LANGFUSE_PROJECT_ID": ""},
		},
		{
			name: "an absent var is not created",
			vars: map[string]string{"LANGFUSE_INIT_PROJECT_ID": projectID},
			want: map[string]string{"LANGFUSE_INIT_PROJECT_ID": projectID},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vars := map[string]loader.EnvVar{}
			for name, value := range tt.vars {
				vars[name] = loader.EnvVar{Name: name, Value: value}
			}

			changed, err := syncLangfuseState(&mockState{}, vars)
			if err != nil {
				t.Fatalf("syncLangfuseState: %v", err)
			}

			if changed != tt.changed {
				t.Errorf("changed = %t, want %t", changed, tt.changed)
			}
			got := map[string]string{}
			for name, envVar := range vars {
				got[name] = envVar.Value
				if synced := slices.Contains(tt.synced, name); envVar.IsChanged != synced {
					t.Errorf("%s changed = %t, want %t", name, envVar.IsChanged, synced)
				}
			}
			if !maps.Equal(got, tt.want) {
				t.Errorf("vars = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestHardening_SyncScraperState_RebuildsADefaultURLFromChangedCredentials(t *testing.T) {
	const defaultURL = "https://someuser:somepass@scraper/"
	tests := []struct {
		name                     string
		user, pass, url          string // empty means the variable is absent
		userChanged, passChanged bool
		urlDefault               string // defaultURL when empty
		wantURL                  string
		changed                  bool
		wantErr                  string
	}{
		{"hardened credentials rebuild a default url", "newuser", "newpass", defaultURL, true, true, "",
			"https://newuser:newpass@scraper/", true, ""},
		{"a custom url is kept", "newuser", "newpass", "https://customuser:custompass@scraper/", true, true, "",
			"https://customuser:custompass@scraper/", false, ""},
		{"unchanged credentials keep the url", "someuser", "somepass", defaultURL, false, false, "",
			defaultURL, false, ""},
		{"one changed credential is enough", "newuser", "somepass", defaultURL, true, false, "",
			"https://newuser:somepass@scraper/", true, ""},
		{"missing variables change nothing", "newuser", "", "", true, false, "", "", false, ""},
		{"an unparsable url fails", "newuser", "newpass", "://invalid-url", true, true, "://invalid-url",
			"://invalid-url", false, "failed to parse scraper private URL"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vars := map[string]loader.EnvVar{
				"LOCAL_SCRAPER_USERNAME": {Name: "LOCAL_SCRAPER_USERNAME", Value: tt.user, Default: "someuser", IsChanged: tt.userChanged},
			}
			if tt.pass != "" {
				vars["LOCAL_SCRAPER_PASSWORD"] = loader.EnvVar{Name: "LOCAL_SCRAPER_PASSWORD", Value: tt.pass, Default: "somepass", IsChanged: tt.passChanged}
			}
			if tt.url != "" {
				def := tt.urlDefault
				if def == "" {
					def = defaultURL
				}
				vars["SCRAPER_PRIVATE_URL"] = loader.EnvVar{Name: "SCRAPER_PRIVATE_URL", Value: tt.url, Default: def}
			}

			changed, err := syncScraperState(&mockState{}, vars)

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("err = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Errorf("syncScraperState: %v", err)
			}
			if changed != tt.changed {
				t.Errorf("changed = %t, want %t", changed, tt.changed)
			}
			got, exists := vars["SCRAPER_PRIVATE_URL"]
			if got.Value != tt.wantURL || exists != (tt.wantURL != "") || got.IsChanged != tt.changed {
				t.Errorf("SCRAPER_PRIVATE_URL = %q (present %t, changed %t), want %q", got.Value, exists, got.IsChanged, tt.wantURL)
			}
		})
	}
}
