package cloud

import "github.com/vxcontrol/cloud/models"

// updatesValidRequest is the smallest request the contract accepts, so a rejection is for the reason under test.
func updatesValidRequest() models.CheckUpdatesRequest {
	return models.CheckUpdatesRequest{
		InstallerVersion: "2.0.0",
		InstallerOS:      models.OSTypeLinux,
		InstallerArch:    models.ArchTypeAMD64,
		Strategy:         models.UpdateStrategyStable,
		Images: []models.ImageComponentInfo{{
			Component:  models.ComponentTypePentagi,
			Status:     models.ComponentStatusRunning,
			OS:         models.OSTypeLinux,
			Arch:       models.ArchTypeAMD64,
			Repository: "vxcontrol/pentagi",
			Tag:        "latest",
		}},
	}
}
