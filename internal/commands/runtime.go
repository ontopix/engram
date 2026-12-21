package commands

import (
	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/userconfig"
)

// RegisterReference installs the complete reference command surface and its
// bounded recovery composition. All trust-aware commands use the same
// controller-owned registry path.
func RegisterReference(app *cli.App) {
	trustPath, err := userconfig.TrustPath()
	if err != nil {
		registerReferenceBase(app)
		registerHookConfigurationFailure(app, err)
		registerInitializationFailure(app, err)
		registerAcceptanceFailure(app, err)
		registerPullFailure(app, err)
		registerClonesyncFailure(app, err)
		registerUserConfigFailure(app, err)
		RegisterDoctor(app)
		RegisterEncryptedBlock(app)
		RegisterOperationLease(app)
		registerEncrypted(app, "")
		registerKeyApproval(app)
		return
	}
	RegisterReferenceAt(app, trustPath)
}

// RegisterReferenceAt is the deterministic embedding and test variant.
func RegisterReferenceAt(app *cli.App, registryPath string) {
	registerReferenceBase(app)
	RegisterHooksAt(app, registryPath)
	RegisterInitializationAt(app, registryPath)
	RegisterAcceptanceAt(app, registryPath)
	RegisterPullAt(app, registryPath)
	RegisterClonesyncAt(app, registryPath)
	RegisterUserConfigAt(app, registryPath)
	recovery, err := newReferenceRecovery(registryPath)
	if err != nil {
		recovery = nil
	}
	RegisterDoctorWith(app, recovery, NewSyncGrantInspector(registryPath))
	wrapDoctorForUserConfig(app, registryPath)
	RegisterEncryptedBlock(app)
	RegisterOperationLease(app)
	// The transport router wraps the leased plaintext handlers: the
	// encrypted controller locks the clone's private state instead.
	registerEncrypted(app, registryPath)
	registerKeyApproval(app)
}

func registerReferenceBase(app *cli.App) {
	RegisterPortable(app)
	RegisterManagedReads(app)
	RegisterAttachments(app)
	RegisterSetup(app)
	RegisterConfig(app)
	RegisterStaging(app)
	RegisterDraft(app)
	RegisterAcquisition(app)
	RegisterSync(app)
}
