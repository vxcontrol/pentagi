package models

import (
	"slices"
	"testing"

	"pentagi/cmd/installer/checker"
	"pentagi/cmd/installer/wizard/styles"
	"pentagi/cmd/installer/wizard/window"
)

func TestMainMenu_LoadItems_HighlightsMaintenanceWhileAnUpdateWaits(t *testing.T) {
	upToDate := checker.CheckResult{
		WorkerImageExists: true, WorkerIsUpToDate: true,
		PentagiInstalled: true, PentagiIsUpToDate: true,
		InstallerIsUpToDate: true, UpdateServerAccessible: true,
	}

	for _, tc := range []struct {
		name   string
		update func(*checker.CheckResult)
		want   bool
	}{
		{"everything is up to date", func(*checker.CheckResult) {}, false},
		{"a newer worker image", func(c *checker.CheckResult) { c.WorkerIsUpToDate = false }, true},
		{"a newer stack", func(c *checker.CheckResult) { c.PentagiIsUpToDate = false }, true},
		{"a newer installer", func(c *checker.CheckResult) { c.InstallerIsUpToDate = false }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := upToDate
			tc.update(&result)
			c := controllerOver(t, nil, result)

			items := NewMainMenuHandler(c, styles.New(), window.New()).LoadItems()

			i := slices.IndexFunc(items, func(item ListItem) bool { return item.ID == MaintenanceScreen })
			if i < 0 {
				t.Fatal("maintenance is not offered")
			}
			if items[i].Highlighted != tc.want {
				t.Errorf("maintenance highlighted = %v, want %v", items[i].Highlighted, tc.want)
			}
		})
	}
}
