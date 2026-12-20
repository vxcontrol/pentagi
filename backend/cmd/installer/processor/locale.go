package processor

// Docker operations messages
const (
	MsgPullingImage                = "Pulling image: %s"
	MsgImagePullCompleted          = "Completed pulling %s"
	MsgImagePullFailed             = "Failed to pull image %s: %v"
	MsgRemovingWorkerContainers    = "Removing worker containers"
	MsgRemovingContainer           = "Removing container %s"
	MsgContainerRemoved            = "Removed container %s"
	MsgNoWorkerContainersFound     = "No worker containers found"
	MsgWorkerContainersRemoved     = "Removed %d worker containers"
	MsgWorkerVolumeRemoved         = "Removed worker volume %s"
	MsgWorkerDaemonUnreachable     = "The worker Docker daemon does not answer: its containers and volumes are left"
	MsgRemovingImage               = "Removing image: %s"
	MsgImageRemoved                = "Successfully removed image %s"
	MsgImageNotFound               = "Image %s not found (already removed)"
	MsgWorkerImagesRemoveCompleted = "Worker images removal completed"
	MsgEnsuringDockerNetworks      = "Ensuring docker networks exist"
	MsgDockerNetworkExists         = "Docker network exists: %s"
	MsgCreatingDockerNetwork       = "Creating docker network: %s"
	MsgDockerNetworkCreated        = "Docker network created: %s"
	MsgDockerNetworkCreateFailed   = "Failed to create docker network %s: %v"
	MsgRecreatingDockerNetwork     = "Recreating docker network with compose labels: %s"
	MsgDockerNetworkRemoved        = "Docker network removed: %s"
	MsgDockerNetworkRemoveFailed   = "Failed to remove docker network %s: %v"
	MsgDockerNetworkInUse          = "Docker network %s is in use by containers; cannot recreate"
)

// File system operations messages
const (
	MsgExtractingDockerCompose          = "Extracting docker-compose.yml"
	MsgExtractingLangfuseCompose        = "Extracting docker-compose-langfuse.yml"
	MsgExtractingObservabilityCompose   = "Extracting docker-compose-observability.yml"
	MsgExtractingObservabilityDirectory = "Extracting observability directory"
	MsgSkippingExternalLangfuse         = "Skipping external Langfuse deployment"
	MsgSkippingExternalObservability    = "Skipping external Observability deployment"
	MsgPatchingComposeFile              = "Patching docker-compose file: %s"
	MsgComposePatchCompleted            = "Docker-compose file patching completed"
	MsgCleaningUpStackFiles             = "Cleaning up stack files for %s"
	MsgStackFilesCleanupCompleted       = "Stack files cleanup completed"
	MsgEnsurngStackIntegrity            = "Ensuring %s stack integrity"
	MsgVerifyingStackIntegrity          = "Verifying %s stack integrity"
	MsgStackIntegrityVerified           = "Stack %s integrity verified"
	MsgUpdatingExistingFile             = "Updating existing file: %s"
	MsgCreatingMissingFile              = "Creating missing file: %s"
	MsgMissingFileNotCreated            = "Missing file %s was not created: %s"
	MsgFileIntegrityValid               = "File integrity valid: %s"
	MsgSkippingModifiedFile             = "Skipping modified files: %s"
	MsgDirectoryCheckedWithModified     = "Directory checked with modified files present: %s"
)

// Update operations messages
const (
	MsgCheckingUpdates            = "Checking for updates"
	MsgDownloadingInstaller       = "Downloading installer update"
	MsgInstallerDownloadCompleted = "Installer download completed"
	MsgUpdatingInstaller          = "Updating installer"
	MsgRemovingInstaller          = "Removing installer"
	MsgInstallerUpdateCompleted   = "Installer update completed"
	// Past tense: the length, the sha256 and the Ed25519 signature are all checked as the
	// stream arrives, so by the time this is printed the verdict is already in.
	MsgVerifyingBinaryChecksum   = "Checksum and signature verified"
	MsgInstallerSavedTo          = "Installer saved to %s"
	MsgInstallerDownloadProgress = "Downloaded %d%% (%s of %s)"
	// The installer binary outlives the removal on purpose: a process cannot delete the
	// file it is running from, and trying would leave the user with neither.
	MsgInstallerNotRemoved            = "The installer itself is left in place at %s — delete it yourself when you no longer need it"
	MsgInstallerNotRemovedUnknownPath = "The installer itself is left in place — delete it yourself when you no longer need it"
)

// Jaeger storage plugin messages. The plugin is a file mounted into the Jaeger container,
// not an image, so none of the compose output covers it.
const (
	MsgJaegerPluginDownloading       = "Downloading Jaeger storage plugin %s (%s)"
	MsgJaegerPluginProgress          = "  %s: %d%% (%s of %s)"
	MsgJaegerPluginInstalled         = "Jaeger storage plugin in place: %s"
	MsgJaegerPluginStaleRemoved      = "Removed leftover from an interrupted download: %s"
	MsgJaegerPluginStaleRemoveFailed = "Could not remove leftover %s: %v"
	MsgJaegerPluginRestarting        = "Restarting Jaeger so it loads the new storage plugin"
)

// Post-update verification messages
const (
	MsgVerifyingUpdatedComponents = "Verifying updated %s components"
	MsgComponentUpToDate          = "  %s: matches the published build"
	MsgComponentNewerThanOffered  = "  %s: newer than the offered build (registry moved ahead)"
	MsgComponentMismatch          = "  %s: expected %s, got %s"
	MsgComponentNotVerifiable     = "  %s: no published digest to compare against"
	MsgVerificationPassed         = "All updated %s components match the published build"
	MsgVerificationMismatch       = "%d %s component(s) do not match the published build"
)

// Remove operations messages
const (
	MsgRemovingStack          = "Removing stack: %s"
	MsgStackRemovalCompleted  = "Stack removal completed for %s"
	MsgPurgingStack           = "Purging stack: %s"
	MsgStackPurgeCompleted    = "Stack purge completed for %s"
	MsgExecutingDockerCompose = "Executing docker-compose command: %s"
	MsgDockerComposeCompleted = "Docker-compose command completed"
	MsgFactoryResetStarting   = "Starting factory reset"
	MsgFactoryResetCompleted  = "Factory reset completed"
	MsgRestoringDefaultEnv    = "Restoring default .env from embedded"
	MsgDefaultEnvRestored     = "Default .env restored"
	MsgKeptAcrossReset        = "Kept: %s"
)

// Data directory messages of a factory reset and a purge
const (
	MsgDeletingServerData         = "Deleting PentAGI's files in the data directory %s"
	MsgServerDataDeleted          = "PentAGI's files in the data directory %s are deleted"
	MsgDataEntriesStay            = "Entries of %s that are not PentAGI's stay: %d"
	MsgDataEntryOnOtherFilesystem = "%s is on another filesystem and stays"
	MsgOnOtherFilesystem          = "%s is on another filesystem"
	MsgHoldsOtherFilesystem       = "%s holds another filesystem at %s"
	MsgDataDirKept                = "The data directory %s is kept: %s"
	MsgDataDirIsRoot              = "it is the root of a filesystem"
	MsgDataDirHoldsInstaller      = "it holds the installer's own files"
	MsgDataDirHoldsHome           = "it holds a home directory"
	MsgDataDirInContainer         = "it is inside the pentagi container and goes with it"
	MsgDockerNotAccessible        = "the Docker API is not accessible"
	MsgNoLocalHelperImage         = "no local image to read it with"
)

type Subsystem string

const (
	SubsystemDocker     Subsystem = "docker"
	SubsystemCompose    Subsystem = "compose"
	SubsystemFileSystem Subsystem = "file-system"
	SubsystemUpdate     Subsystem = "update"
)

type SubsystemOperationMessage struct {
	Enter string
	Exit  string
	Error string
}

var SubsystemOperationMessages = map[Subsystem]map[ProcessorOperation]SubsystemOperationMessage{
	SubsystemCompose: {
		ProcessorOperationStart: SubsystemOperationMessage{
			Enter: "Starting %s compose stack",
			Exit:  "Compose stack %s was started",
			Error: "Failed to start %s compose stack",
		},
		ProcessorOperationStop: SubsystemOperationMessage{
			Enter: "Stopping %s compose stack",
			Exit:  "Compose stack %s was stopped",
			Error: "Failed to stop %s compose stack",
		},
		ProcessorOperationRestart: SubsystemOperationMessage{
			Enter: "Restarting %s compose stack",
			Exit:  "Compose stack %s was restarted",
			Error: "Failed to restart %s compose stack",
		},
		ProcessorOperationUpdate: SubsystemOperationMessage{
			Enter: "Updating %s compose stack",
			Exit:  "Compose stack %s was updated",
			Error: "Failed to update %s compose stack",
		},
		ProcessorOperationDownload: SubsystemOperationMessage{
			Enter: "Downloading %s compose stack",
			Exit:  "Compose stack %s was downloaded",
			Error: "Failed to download %s compose stack",
		},
		ProcessorOperationRemove: SubsystemOperationMessage{
			Enter: "Removing %s compose stack",
			Exit:  "Compose stack %s was removed",
			Error: "Failed to remove %s compose stack",
		},
		ProcessorOperationPurge: SubsystemOperationMessage{
			Enter: "Purging %s compose stack",
			Exit:  "Compose stack %s was purged",
			Error: "Failed to purge %s compose stack",
		},
	},
}
