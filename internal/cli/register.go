package cli

import (
	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/cli/auditcmd"
	"github.com/20Youssef10/golab/internal/cli/compatcmd"
	"github.com/20Youssef10/golab/internal/cli/logoutcmd"
)

// registerCommands is the single registration point. Additional command
// families can be added by appending a small registerXCommands helper here.
func registerCommands(root *cobra.Command) {
	registerSessionCommands(root)
	registerExecutionCommands(root)
	registerRunCommands(root)
	registerResumeCommands(root)
	registerFileCommands(root)
	registerUsageCommands(root)
	registerUtilityCommands(root)
	registerSSHCommands(root)
	registerAutomationCommands(root)
	registerUpdateCommand(root)
	registerMCPCommand(root)
	registerExtraUtilityCommands(root)
	logoutcmd.RegisterLogoutCommands(root)
	RegisterDoctorCommands(root)
	auditcmd.RegisterAuditCommands(root)
	RegisterBudgetCommands(root)
	RegisterBundleCommands(root)
	RegisterAgentOutCommands(root)
	RegisterSyncCommands(root)
	RegisterEnvCommands(root) // TIER4: env freeze
	registerAttachCommand(root)
	RegisterTier3Commands(root) // tier3: detached runs, jobs/logs, wait, sync --watch
	// tier6 hunk: honesty tooling command families.
	RegisterTraceCommands(root)
	compatcmd.RegisterCompatCommands(root)
	RegisterStateCommands(root)
	RegisterTier1Commands(root)   // Tier 1 spend-safety commands (additive hook).
	RegisterConfigCommands(root)  // [tier5] config get/set/unset/list/path
	RegisterInitCommands(root)    // [tier5] init
	RegisterUseCommands(root)     // [tier5] use NAME
	RegisterAccountCommands(root) // named accounts with isolated sessions
	registerInitGCPCommand(root)  // B7: init-gcp-project (read-only checks; gated apply)
}
