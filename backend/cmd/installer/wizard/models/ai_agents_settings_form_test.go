package models

import (
	"slices"
	"testing"

	"pentagi/cmd/installer/checker"
	"pentagi/cmd/installer/wizard/styles"
	"pentagi/cmd/installer/wizard/window"
)

func TestAIAgentsSettingsForm_BuildForm_ShowsTheMonitorDefaultsWithTheirBounds(t *testing.T) {
	c := controllerOver(t, exampleEnv(t), checker.CheckResult{})
	form := NewAIAgentsSettingsFormModel(c, styles.New(), window.New())
	form.BuildForm()

	for key, want := range map[string]string{
		"execution_monitor_same_tool_limit":  "20 (1-100)",
		"execution_monitor_total_tool_limit": "40 (1-200)",
	} {
		i := slices.IndexFunc(form.GetFormFields(), func(f FormField) bool { return f.Key == key })
		if i < 0 {
			t.Fatalf("the form has no %s box", key)
		}
		if got := form.GetFormFields()[i].Input.Placeholder; got != want {
			t.Errorf("the %s box shows %q, want %q", key, got, want)
		}
	}
}

func TestAIAgentsSettingsForm_HandleSave_KeepsTheMonitorThresholdsWithinTheirBounds(t *testing.T) {
	for _, tc := range []struct {
		name, key, typed, variable, wantErr string
	}{
		{name: "an empty box keeps the default and saves",
			key: "execution_monitor_same_tool_limit", typed: "", variable: "EXECUTION_MONITOR_SAME_TOOL_LIMIT"},
		{name: "the highest same tool threshold is saved",
			key: "execution_monitor_same_tool_limit", typed: "100", variable: "EXECUTION_MONITOR_SAME_TOOL_LIMIT"},
		{name: "a same tool threshold above it is refused",
			key: "execution_monitor_same_tool_limit", typed: "101", variable: "EXECUTION_MONITOR_SAME_TOOL_LIMIT",
			wantErr: "Same Tool Call Threshold must be between 1 and 100"},
		{name: "a same tool threshold of zero is refused",
			key: "execution_monitor_same_tool_limit", typed: "0", variable: "EXECUTION_MONITOR_SAME_TOOL_LIMIT",
			wantErr: "Same Tool Call Threshold must be between 1 and 100"},
		{name: "the highest total threshold is saved",
			key: "execution_monitor_total_tool_limit", typed: "200", variable: "EXECUTION_MONITOR_TOTAL_TOOL_LIMIT"},
		{name: "a total threshold above it is refused",
			key: "execution_monitor_total_tool_limit", typed: "201", variable: "EXECUTION_MONITOR_TOTAL_TOOL_LIMIT",
			wantErr: "Total Tool Call Threshold must be between 1 and 200"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := controllerOver(t, exampleEnv(t), checker.CheckResult{})
			form := NewAIAgentsSettingsFormModel(c, styles.New(), window.New())
			form.BuildForm()

			for i, field := range form.GetFormFields() {
				if field.Key == tc.key {
					form.fields[i].Input.SetValue(tc.typed)
				}
			}

			err := form.HandleSave()
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("HandleSave() = %v, want %q", err, tc.wantErr)
				}
				if got, _ := c.GetVar(tc.variable); got.Value != "" {
					t.Errorf("a refused form saved %s = %q", tc.variable, got.Value)
				}
				return
			}
			if err != nil {
				t.Fatalf("HandleSave() = %v", err)
			}
			if got, _ := c.GetVar(tc.variable); got.Value != tc.typed {
				t.Errorf("%s = %q, want %q", tc.variable, got.Value, tc.typed)
			}
		})
	}
}
