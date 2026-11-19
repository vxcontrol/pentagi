package models

import (
	"bytes"
	"strings"
	"testing"

	"pentagi/cmd/installer/checker"
	"pentagi/cmd/installer/loader"
	"pentagi/cmd/installer/wizard/controller"
	"pentagi/cmd/installer/wizard/styles"
	"pentagi/cmd/installer/wizard/window"

	tea "github.com/charmbracelet/bubbletea"
)

// serverSettingsFormWizard hands out one configuration.
type serverSettingsFormWizard struct {
	controller.Controller

	config *controller.ServerSettingsConfig
}

func (c *serverSettingsFormWizard) GetServerSettingsConfig() *controller.ServerSettingsConfig {
	copied := *c.config

	return &copied
}

func TestServerSettingsForm_GetCurrentConfiguration_SaysWhenTheLicenseKeyCannotBeRead(t *testing.T) {
	for _, tc := range []struct {
		name, key, status string
	}{
		{"no key", "", "License Key: Not configured"},
		{"empty quotes", `""`, "License Key: Not configured"},
		{"a valid key", "VNEH-9E9D-E3MU-CYKO", "License Key: Configured"},
		{"a valid key in double quotes", `"VNEH-9E9D-E3MU-CYKO"`, "License Key: Configured"},
		{"a valid key in single quotes", `'VNEH-9E9D-E3MU-CYKO'`, "License Key: Configured"},
		{"a key whose checksum does not hold", "IKNG-P26E-9TWK-W7G9", "License Key: Cannot be read, not used\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wizard := &serverSettingsFormWizard{config: &controller.ServerSettingsConfig{
				LicenseKey: loader.EnvVar{Name: "LICENSE_KEY", Value: tc.key},
			}}
			model := NewServerSettingsFormModel(wizard, styles.New(), window.New())

			overview := model.GetCurrentConfiguration()

			if !strings.Contains(overview, tc.status) {
				t.Errorf("the overview does not say %q:\n%s", tc.status, overview)
			}
			if bare := strings.Trim(tc.key, `"'`); bare != "" && strings.Contains(overview, bare) {
				t.Errorf("the overview shows the key:\n%s", overview)
			}
		})
	}
}

func TestServerSettingsForm_HandleSave_ChecksTheLicenseKeyComposeHandsTheServer(t *testing.T) {
	for _, tc := range []struct {
		name, line, want, err string
	}{
		{"a valid key in double quotes is saved without them", `"VNEH-9E9D-E3MU-CYKO"`, "VNEH-9E9D-E3MU-CYKO", ""},
		{"a valid key in single quotes is saved without them", `'VNEH-9E9D-E3MU-CYKO'`, "VNEH-9E9D-E3MU-CYKO", ""},
		{"an expired key in quotes is refused", `"NOLR-7WY6-WA67-OHJQ"`, `"NOLR-7WY6-WA67-OHJQ"`, "invalid license key"},
		{"a key whose checksum does not hold is refused", "IKNG-P26E-9TWK-W7G9", "IKNG-P26E-9TWK-W7G9", "invalid license key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			example := exampleEnv(t)
			env := bytes.Replace(example, []byte("\nLICENSE_KEY=\n"), []byte("\nLICENSE_KEY="+tc.line+"\n"), 1)
			if bytes.Equal(env, example) {
				t.Fatal(".env.example has no empty LICENSE_KEY line to write the key into")
			}
			c := controllerOver(t, env, checker.CheckResult{})
			form := NewServerSettingsFormModel(c, styles.New(), window.New())
			form.BuildForm()

			err := form.HandleSave()

			if tc.err == "" && err != nil {
				t.Fatalf("HandleSave() = %v, want the key saved", err)
			}
			if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("HandleSave() = %v, want %q", err, tc.err)
			}
			if saved, _ := c.GetVar("LICENSE_KEY"); saved.Value != tc.want {
				t.Errorf("LICENSE_KEY = %q, want %q", saved.Value, tc.want)
			}
		})
	}
}

func TestServerSettingsForm_View_MasksTheLicenseKeyUntilAskedToShowIt(t *testing.T) {
	const expired = "NOLR-7WY6-WA67-OHJQ"
	wizard := &serverSettingsFormWizard{config: &controller.ServerSettingsConfig{
		LicenseKey: loader.EnvVar{Name: "LICENSE_KEY", Value: expired},
	}}
	win := window.New()
	win.SetWindowSize(220, 80)
	model := NewServerSettingsFormModel(wizard, styles.New(), win)

	if view := model.View(); strings.Contains(view, expired) {
		t.Errorf("the form shows the key before it is asked to:\n%s", view)
	}
	model.Update(tea.KeyMsg{Type: tea.KeyCtrlH})
	if view := model.View(); !strings.Contains(view, expired) {
		t.Errorf("the form does not show the key once asked to:\n%s", view)
	}
}
