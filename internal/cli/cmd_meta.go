package cli

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/schema"
	"github.com/pinepix-ai/pinepix-cli/internal/update"
	"github.com/pinepix-ai/pinepix-cli/internal/version"
)

func (a *App) newVersionCmd() *cobra.Command {
	var checkLatest bool
	cmd := &cobra.Command{
		Use:         "version",
		Short:       "Print CLI version and build metadata (optionally check for newer releases)",
		Args:        cobra.NoArgs,
		Annotations: skipUpdateCheckAnnotations(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			info := version.Get()
			if a.Updates != nil && strings.TrimSpace(a.Updates.Current) != "" {
				info.Version = strings.TrimSpace(a.Updates.Current)
			}
			if !checkLatest {
				return a.emitSuccess(cmd.CommandPath(), "", "", info)
			}
			a.suppressUpdateNotice = true
			checker := a.Updates
			if checker == nil {
				checker = &update.Checker{
					Current: info.Version,
					URL:     update.LatestURL,
					Client:  a.HTTPClient,
					Now:     a.clock().Now,
				}
			}
			latest, err := checker.CheckNow(cmd.Context())
			if err != nil {
				return exitcode.Wrap(exitcode.GeneralError, "UPDATE_CHECK_FAILED", "failed checking latest CLI release", err)
			}
			updateAvail := update.Newer(latest, info.Version)
			payload := map[string]any{
				"version":         info.Version,
				"commit":          info.Commit,
				"buildDate":       info.BuildDate,
				"latestVersion":   latest,
				"updateAvailable": updateAvail,
				"upgradeCommand":  update.UpgradeCommand(),
				"installCommand":  update.InstallCommand(),
			}
			if updateAvail {
				payload["upgradeHint"] = upgradeHint(info.Version, latest)
			}
			return a.emitSuccess(cmd.CommandPath(), "", "", payload)
		},
	}
	cmd.Flags().BoolVar(&checkLatest, "check", false, "Check the remote release channel for a newer version immediately")
	return cmd
}

func (a *App) newUpgradeCmd() *cobra.Command {
	var (
		checkOnly       bool
		targetVer       string
		source          string
		cdnBaseURL      string
		manifestBaseURL string
		noSkills        bool
		yes             bool
	)
	cmd := &cobra.Command{
		Use:         "upgrade",
		Aliases:     []string{"update"},
		Short:       "Check for or install a newer Pine Pix CLI release and refresh bundled skills (requires --yes)",
		Args:        cobra.NoArgs,
		Annotations: skipUpdateCheckAnnotations(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			a.suppressUpdateNotice = true

			if cmd.Flags().Changed("base-url") || (cmd.Root() != nil && cmd.Root().PersistentFlags().Changed("base-url")) {
				return exitcode.InvalidArg("--base-url is the global API URL flag and is not accepted by `pinepix upgrade`; use --manifest-base-url to override the release archive directory URL")
			}

			cleanSource := strings.ToLower(strings.TrimSpace(source))
			if cleanSource == "" {
				cleanSource = update.SourceCDN
			}
			if cleanSource != update.SourceCDN && cleanSource != update.SourceGitHub {
				return exitcode.InvalidArg(fmt.Sprintf("unsupported --source %q (expected cdn or github)", source))
			}

			verReq := strings.TrimSpace(targetVer)
			if verReq == "" {
				verReq = "latest"
			}
			if !strings.EqualFold(verReq, "latest") {
				if _, ok := update.NormalizeVersion(verReq); !ok {
					return exitcode.InvalidArg(fmt.Sprintf("invalid --version %q (expected latest or vX.Y.Z)", targetVer))
				}
			}

			upgrader := a.resolveUpgrader()
			opts := update.UpgradeOptions{
				Version:    verReq,
				Source:     cleanSource,
				CDNBaseURL: cdnBaseURL,
				BaseURL:    manifestBaseURL,
				NoSkills:   noSkills,
			}
			if checkOnly {
				opts.Version = "latest"
			}

			plan, err := upgrader.ResolvePlan(cmd.Context(), opts)
			if err != nil {
				if errors.Is(err, update.ErrInvalidOption) {
					return exitcode.InvalidArg(err.Error())
				}
				return exitcode.Wrap(exitcode.GeneralError, "UPGRADE_CHECK_FAILED", "failed resolving CLI release", err)
			}
			if a.Updates != nil && strings.EqualFold(opts.Version, "latest") {
				a.Updates.ObserveLatest(plan.TargetVersion)
			}

			if checkOnly {
				updateAvail := update.Newer(plan.TargetVersion, plan.CurrentVersion)
				payload := map[string]any{
					"currentVersion":  plan.CurrentVersion,
					"latestVersion":   plan.TargetVersion,
					"tag":             plan.Tag,
					"updateAvailable": updateAvail,
					"alreadyLatest":   plan.AlreadyLatest,
					"source":          plan.Source,
					"binaryPath":      plan.BinaryPath,
					"upgradeCommand":  update.UpgradeCommand(),
					"installCommand":  update.InstallCommand(),
				}
				if updateAvail {
					payload["upgradeHint"] = upgradeHint(plan.CurrentVersion, plan.TargetVersion)
				}
				return a.emitSuccess(cmd.CommandPath(), "", "", payload)
			}

			if a.flags.DryRun {
				return a.emitSuccess(cmd.CommandPath(), "", "", map[string]any{
					"dryRun":           true,
					"currentVersion":   plan.CurrentVersion,
					"targetVersion":    plan.TargetVersion,
					"tag":              plan.Tag,
					"alreadyLatest":    plan.AlreadyLatest,
					"source":           plan.Source,
					"archiveName":      plan.ArchiveName,
					"archiveUrl":       plan.ArchiveURL,
					"checksumsUrl":     plan.ChecksumsURL,
					"binaryPath":       plan.BinaryPath,
					"skillsWillUpdate": plan.SkillsWillUpdate,
					"upgradeCommand":   buildUpgradeConfirmCommand(verReq, cleanSource, cdnBaseURL, manifestBaseURL, noSkills),
				})
			}

			if plan.AlreadyLatest {
				return a.emitSuccess(cmd.CommandPath(), "", "", &update.UpgradeResult{
					PreviousVersion: plan.CurrentVersion,
					CurrentVersion:  plan.TargetVersion,
					TargetVersion:   plan.TargetVersion,
					Tag:             plan.Tag,
					Upgraded:        false,
					AlreadyLatest:   true,
					Source:          plan.Source,
					BinaryPath:      plan.BinaryPath,
					SkillsUpdated:   false,
				})
			}

			if !yes {
				nextAction := buildUpgradeConfirmCommand(verReq, cleanSource, cdnBaseURL, manifestBaseURL, noSkills)
				return exitcode.ConfirmationError(
					"UPGRADE_CONFIRMATION_REQUIRED",
					fmt.Sprintf("upgrading pinepix from %s to %s requires user confirmation; ask the user and re-run with --yes", plan.CurrentVersion, plan.TargetVersion),
					map[string]any{
						"currentVersion":   plan.CurrentVersion,
						"targetVersion":    plan.TargetVersion,
						"tag":              plan.Tag,
						"binaryPath":       plan.BinaryPath,
						"source":           plan.Source,
						"skillsWillUpdate": plan.SkillsWillUpdate,
						"nextAction":       nextAction,
					},
					"",
				)
			}

			res, err := upgrader.Execute(cmd.Context(), plan)
			if err != nil {
				return exitcode.Wrap(exitcode.GeneralError, "UPGRADE_FAILED", "CLI self-upgrade failed", err)
			}
			if a.Updates != nil {
				a.Updates.MarkInstalled(res.CurrentVersion)
			}
			return a.emitSuccess(cmd.CommandPath(), "", "", res)
		},
	}

	cmd.Flags().BoolVar(&checkOnly, "check", false, "Only check whether a newer release is available without modifying local files")
	cmd.Flags().StringVar(&targetVer, "version", "latest", "Target release version (latest or vX.Y.Z)")
	cmd.Flags().StringVar(&source, "source", update.SourceCDN, "Download source: cdn | github")
	cmd.Flags().StringVar(&cdnBaseURL, "cdn-base-url", "", "Override official CDN base URL")
	cmd.Flags().StringVar(&manifestBaseURL, "manifest-base-url", "", "Override release manifest/archive directory URL directly")
	cmd.Flags().BoolVar(&noSkills, "no-skills", false, "Upgrade only the pinepix binary without refreshing bundled Agent Skills")
	cmd.Flags().BoolVar(&yes, "yes", false, "Confirm self-upgrade without prompting")
	return cmd
}

func (a *App) resolveUpgrader() *update.Upgrader {
	if a.Upgrader != nil {
		cp := *a.Upgrader
		if strings.TrimSpace(cp.Current) == "" {
			cp.Current = a.currentVersion()
		}
		if cp.Client == nil {
			cp.Client = a.HTTPClient
		}
		if cp.Getenv == nil {
			cp.Getenv = a.getenv
		}
		if cp.Note == nil {
			cp.Note = func(format string, args ...any) {
				if a.ErrOut != nil {
					_, _ = fmt.Fprintf(a.ErrOut, format+"\n", args...)
				}
			}
		}
		return &cp
	}
	return &update.Upgrader{
		Current: a.currentVersion(),
		Client:  a.HTTPClient,
		Getenv:  a.getenv,
		Note: func(format string, args ...any) {
			if a.ErrOut != nil {
				_, _ = fmt.Fprintf(a.ErrOut, format+"\n", args...)
			}
		},
	}
}

func buildUpgradeConfirmCommand(verReq, source, cdnBaseURL, manifestBaseURL string, noSkills bool) string {
	parts := []string{"pinepix", "upgrade"}
	if verReq != "" && !strings.EqualFold(verReq, "latest") {
		parts = append(parts, "--version", verReq)
	}
	if source != "" && source != update.SourceCDN {
		parts = append(parts, "--source", source)
	}
	if strings.TrimSpace(cdnBaseURL) != "" {
		parts = append(parts, "--cdn-base-url", strings.TrimSpace(cdnBaseURL))
	}
	if strings.TrimSpace(manifestBaseURL) != "" {
		parts = append(parts, "--manifest-base-url", strings.TrimSpace(manifestBaseURL))
	}
	if noSkills {
		parts = append(parts, "--no-skills")
	}
	parts = append(parts, "--yes", "--output", "json")
	return strings.Join(parts, " ")
}

func (a *App) newBriefingCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "briefing",
		Short: "Fetch live Pine Pix briefing: default models, announcements, and CLI version hints",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp api.BriefingResponse
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/open/briefing", nil, &resp, &api.RequestOptions{
				SkipAuth: true,
			})
			if err != nil {
				return err
			}
			if a.Updates != nil && resp.RecommendedCLI != "" {
				a.Updates.ObserveLatest(resp.RecommendedCLI)
			}
			if latest := a.latestAvailableVersion(); latest != "" {
				if update.Newer(latest, resp.RecommendedCLI) || resp.RecommendedCLI == "" {
					resp.RecommendedCLI = latest
				}
				if strings.TrimSpace(resp.UpgradeHint) == "" || !strings.Contains(resp.UpgradeHint, resp.RecommendedCLI) {
					resp.UpgradeHint = upgradeHint(a.currentVersion(), resp.RecommendedCLI)
				}
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
}

func (a *App) newSchemaCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "schema [command...]",
		Short:       "Return machine-readable JSON schema for a leaf command or list all documented commands",
		Annotations: skipUpdateCheckAnnotations(),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return a.emitSuccess(cmd.CommandPath(), "", "", map[string]any{
					"commands": schema.List(),
				})
			}
			s, ok := schema.Lookup(args)
			if !ok {
				return exitcode.InvalidArg("unknown command schema: " + strings.Join(args, " "))
			}
			return a.emitSuccess(cmd.CommandPath(), "", "", s)
		},
	}
}
