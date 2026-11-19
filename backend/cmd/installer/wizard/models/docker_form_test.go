package models

import (
	"testing"

	"pentagi/cmd/installer/checker"
	"pentagi/cmd/installer/wizard/styles"
	"pentagi/cmd/installer/wizard/window"
)

func TestDockerForm_GetCurrentConfiguration_ShowsTheDockerAccessStartupGives(t *testing.T) {
	for _, tc := range []struct {
		name   string
		inside string
		host   string
		want   string
	}{
		{"enabled with a worker daemon host", "true", "tcp://sandbox:2376", "• Docker Access: Enabled"},
		{"enabled without a worker daemon host", "true", "", "• Docker Access: Off at startup: no Worker Docker Daemon Host"},
		{"disabled", "false", "tcp://sandbox:2376", "• Docker Access: Disabled"},
		{"disabled without a worker daemon host, as shipped", "false", "", "• Docker Access: Disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := controllerOver(t, exampleEnv(t), checker.CheckResult{})
			cfg := c.GetDockerConfig()
			cfg.DockerInside.Value = tc.inside
			cfg.DockerInsideHost.Value = tc.host
			if err := c.UpdateDockerConfig(cfg); err != nil {
				t.Fatal(err)
			}

			view := NewDockerFormModel(c, styles.New(), window.New()).GetCurrentConfiguration()

			contains(t, view, tc.want, "the summary must say what startup does with Docker Access")
		})
	}
}
