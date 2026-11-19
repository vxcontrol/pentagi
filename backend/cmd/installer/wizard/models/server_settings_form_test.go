package models

import (
	"strings"
	"testing"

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
		{"a valid key", "VNEH-9E9D-E3MU-CYKO", "License Key: Configured"},
		{"a key whose checksum does not hold", "IKNG-P26E-9TWK-W7G9", "License Key: Cannot be read, not used until corrected"},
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
			if tc.key != "" && strings.Contains(overview, tc.key) {
				t.Errorf("the overview shows the key:\n%s", overview)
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
