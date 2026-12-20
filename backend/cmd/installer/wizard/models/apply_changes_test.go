package models

import (
	"strings"
	"testing"

	"pentagi/cmd/installer/checker"
	"pentagi/cmd/installer/wizard/styles"
	"pentagi/cmd/installer/wizard/window"
)

func TestApplyChanges_GetCurrentConfiguration_MasksTheLicenseKey(t *testing.T) {
	const expired = "NOLR-7WY6-WA67-OHJQ"
	c := controllerOver(t, exampleEnv(t), checker.CheckResult{})
	cfg := c.GetServerSettingsConfig()
	cfg.LicenseKey.Value = expired
	if err := c.UpdateServerSettingsConfig(cfg); err != nil {
		t.Fatal(err)
	}

	view := NewApplyChangesFormModel(c, styles.New(), window.New(), nil).GetCurrentConfiguration()

	if strings.Contains(view, expired) {
		t.Errorf("the pending changes show the license key:\n%s", view)
	}
	if !strings.Contains(view, "PentAGI License Key: ***************...") {
		t.Errorf("the pending changes do not list the license key masked:\n%s", view)
	}
}
