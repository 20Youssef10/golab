package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/app"
	"github.com/20Youssef10/golab/internal/logx"
	"github.com/20Youssef10/golab/internal/state"
	"github.com/20Youssef10/golab/internal/update"
)

// persistUpdateCheck writes the fresh LastCheck (and cached LatestVersion)
// through the atomic settings store. It is a no-op when the check was throttled.
// P3-1: the read-modify-write is atomic inside SettingsStore.Update; any
// failure (load or save) stays silent exactly as before.
func persistUpdateCheck(d *app.Deps, rel *update.Release) {
	if d.SettingsStore == nil {
		return
	}
	_ = d.SettingsStore.Update(func(s *state.Settings) {
		now := time.Now().UTC()
		s.LastCheck = &now
		if rel != nil && rel.Version != "" {
			s.LatestVersion = rel.Version
		}
	})
}

// applyUpdate reports the check result, persists throttle state and optionally
// performs the signed self-update. Kept separate from Check so the whole flow
// can be exercised against a local fake release server in tests.
func applyUpdate(ctx context.Context, d *app.Deps, cfg update.Config, rel *update.Release, due, doInstall bool) error {
	persist := func() {
		if due {
			persistUpdateCheck(d, rel)
		}
	}
	// Both primary result lines are program output -> stdout, without the
	// [colab] diagnostic prefix (agentout contract), matching upstream.
	// Install confirmations and failures below stay [colab] diagnostics on
	// stderr.
	if rel == nil {
		fmt.Fprintf(d.Stdout, "Colab CLI is up to date (version: %s).\n", cfg.CurrentVersion)
		persist()
		return nil
	}
	fmt.Fprintf(d.Stdout, "A new version is available: %s (current: %s).\n", rel.Version, cfg.CurrentVersion)
	fmt.Fprintf(d.Stdout, "Run 'golab update --install' to upgrade in place.\n")
	if !doInstall {
		persist()
		return nil
	}
	if err := update.VerifyAndInstall(ctx, cfg, rel); err != nil {
		// Do NOT persist the throttle stamp on failure: the check was
		// due and remains due, so an immediate retry re-checks instead
		// of being throttled by the stamp this failed attempt created
		// (user-reported on v1.0.1: a timed-out signature download made
		// the next `golab update` answer "up to date" from cache).
		return exitCausef(1, err, "[colab] Update verification failed: %s: %s",
			logx.Redact(err.Error()), strings.Join(updateErrorSentinels(err), ", "))
	}
	persist()
	fmt.Fprintf(d.Stderr, "[colab] Installed version %s.\n", rel.Version)
	return nil
}

// updateErrorSentinels lists the typed reasons a verification can fail. It
// never inspects a status string and never includes a token.
func updateErrorSentinels(err error) []string {
	var out []string
	for _, tc := range []struct {
		sentinel error
		label    string
	}{
		{update.ErrChecksumMismatch, "checksum mismatch"},
		{update.ErrMissingChecksum, "missing checksum"},
		{update.ErrMissingSignature, "missing signature"},
		{update.ErrInvalidSignature, "invalid signature"},
		{update.ErrMissingSBOM, "missing SBOM attestation"},
		{update.ErrDowngrade, "downgrade refused"},
		{update.ErrIdentityMismatch, "signer identity mismatch"},
	} {
		if errors.Is(err, tc.sentinel) {
			out = append(out, tc.label)
		}
	}
	return out
}

// runUpdate performs the release check and applies its result. The
// pinned source and current version come from app.UpdateConfig; only the
// verified LastCheck/LatestVersion state is written back.
//
// The explicit `golab update` command always checks now: cfg.LastCheck is
// cleared so the 24h throttle that governs the automatic notice
// (update.Check callers in root.go) does not make a hand-run update
// answer from cached state without any network call. (User-reported on
// v1.0.0: `golab update` said "up to date (1.0.0)" within a day of the
// 1.0.1 release because the automatic check had stamped last_check.)
func runUpdate(ctx context.Context, d *app.Deps, cfg update.Config, doInstall bool) error {
	cfg.LastCheck = nil
	rel, due, err := update.Check(ctx, cfg)
	if err != nil {
		return errors.New("Update check failed: " + err.Error())
	}
	return applyUpdate(ctx, d, cfg, rel, due, doInstall)
}

func updateCommand() *cobra.Command {
	var install bool
	var verifyOnly, checksumFile, signatureFile, sbomFile string
	cmd := &cobra.Command{
		Use:         "update",
		Annotations: map[string]string{noTTLEnforcementAnnotation: "true"},
		Short:       "Check for a newer version (and optionally install it)",
		Args:        noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d := depsOf(cmd)
			cfg, err := d.UpdateConfig(cmd.Context())
			if err != nil {
				return err
			}
			if verifyOnly != "" {
				// CI gate: a local artifact must pass the full checksum +
				// cosign signature + SBOM chain. Nothing is installed and no
				// release check or network download is performed here.
				res, err := update.VerifyLocal(cmd.Context(), cfg, verifyOnly, update.LocalVerifyOptions{
					ChecksumFile: checksumFile, SignatureFile: signatureFile, SBOMFile: sbomFile,
				})
				if err != nil {
					return exitCausef(1, err, "[colab] Artifact verification failed: %s: %s",
						logx.Redact(err.Error()), strings.Join(updateErrorSentinels(err), ", "))
				}
				fmt.Fprintf(d.Stdout, "[update] verified %s (sha256 %s)\n",
					filepath.Base(res.Artifact), res.SHA256)
				return nil
			}
			return runUpdate(cmd.Context(), d, cfg, install)
		},
	}
	cmd.Flags().BoolVar(&install, "install", false, "Verify and install the newer release")
	cmd.Flags().StringVar(&verifyOnly, "verify-only", "", "Verify a local release artifact (checksum + cosign + SBOM) without installing")
	cmd.Flags().StringVar(&checksumFile, "checksums", "", "Checksum file for --verify-only (default: sibling checksums.txt)")
	cmd.Flags().StringVar(&signatureFile, "signature", "", "Cosign bundle for --verify-only (default: <artifact>.sigstore.json)")
	cmd.Flags().StringVar(&sbomFile, "sbom", "", "Signed SBOM bundle for --verify-only (default: <artifact>.sbom.sigstore.json)")
	return cmd
}

func registerUpdateCommand(root *cobra.Command) { root.AddCommand(updateCommand()) }
