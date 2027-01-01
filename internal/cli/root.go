package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/output"
	"github.com/pinepix-ai/pinepix-cli/internal/update"
	"github.com/pinepix-ai/pinepix-cli/internal/version"
)

const annotationSkipUpdateCheck = "skipUpdateCheck"

func skipUpdateCheckAnnotations() map[string]string {
	return map[string]string{annotationSkipUpdateCheck: "true"}
}

func (a *App) NewRootCmd() *cobra.Command {
	a.flags = GlobalFlags{Output: string(output.FormatJSON)}
	var showVersion bool

	root := &cobra.Command{
		Use:           "pinepix",
		Short:         "Pine Pix Agent-First CLI for AI media generation and vertical creative workflows",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			a.flags.HasCeiling = cmd.Flags().Changed("credit-ceiling")
			if a.flags.HasCeiling && a.flags.CreditCeiling < 0 {
				return exitcode.InvalidArg("--credit-ceiling must be >= 0")
			}
			if _, err := output.ParseFormat(a.flags.Output); err != nil {
				return err
			}
			a.flags.HasTaskBudget = cmd.Flags().Changed("task-credit-budget")
			taskKey, err := a.resolveTaskKey()
			if err != nil {
				return err
			}
			if a.flags.HasTaskBudget {
				_, err = a.resolveTaskBudget(taskKey)
			}
			if err != nil {
				return err
			}
			if a.onCommandResolved != nil {
				a.onCommandResolved(cmd)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if showVersion {
				return a.emitSuccess("pinepix version", "", "", version.Get())
			}
			return cmd.Help()
		},
	}

	root.Flags().BoolVarP(&showVersion, "version", "V", false, "Print CLI version and build metadata")

	pf := root.PersistentFlags()
	pf.StringVarP(&a.flags.Output, "output", "o", string(output.FormatJSON), "Output format: json | pretty")
	pf.StringVar(&a.flags.JQ, "jq", "", "Filter JSON output using a gojq expression")
	pf.BoolVar(&a.flags.DryRun, "dry-run", false, "Validate inputs without mutating remote state or spending credits")
	pf.StringVar(&a.flags.Profile, "profile", "", "Override active profile name")
	pf.StringVar(&a.flags.BaseURL, "base-url", "", "Override Pine Pix API base URL")
	pf.Int64Var(&a.flags.CreditCeiling, "credit-ceiling", 0, "Maximum approved credits for billable commands (X-Credit-Ceiling)")
	pf.StringVar(&a.flags.IdempotencyKey, "idempotency-key", "", "Explicit idempotency key for safe retries and exit-10 resumption")
	pf.StringVar(&a.flags.Task, "task", "", "Cross-job billing attribution key (X-Pinepix-Task); falls back to PINEPIX_TASK")
	pf.Int64Var(&a.flags.TaskBudget, "task-credit-budget", 0, "Maximum total credits for all jobs under --task (X-Task-Credit-Budget); falls back to PINEPIX_TASK_CREDIT_BUDGET")

	root.SetIn(a.In)
	root.SetOut(a.Out)
	root.SetErr(a.ErrOut)

	// Register command tree aligned with Issue #460.
	root.AddCommand(
		a.newVersionCmd(),
		a.newUpgradeCmd(),
		a.newBriefingCmd(),
		a.newSchemaCmd(),
		a.newAuthCmd(),
		a.newCreditsCmd(),
		a.newModelCmd(),
		a.newMediaCmd(),
		a.newEstimateCmd(),
		a.newImageCmd(),
		a.newVideoCmd(),
		a.newVoiceCmd(),
		a.newJobCmd(),
		a.newAiTaskCmd(),
		a.newTaskCmd(),
		a.newProductCmd(),
		a.newCharacterCmd(),
		a.newRemakeCmd(),
		a.newTranslateCmd(),
		a.newPDPCmd(),
		a.newCanvasCmd(),
		a.newDramaCmd(),
		a.newSpaceCmd(),
	)
	rejectUnknownSubcommands(root)

	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	for _, sub := range root.Commands() {
		if sub.Name() == "completion" || sub.Name() == "help" {
			if sub.Annotations == nil {
				sub.Annotations = make(map[string]string)
			}
			sub.Annotations[annotationSkipUpdateCheck] = "true"
		}
	}

	// Wrap flag parsing errors as semantic exit code 2.
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_FLAG", err.Error(), err)
	})

	return root
}

// Execute runs the CLI with args and returns the semantic exit code.
func (a *App) Execute(ctx context.Context, args []string) int {
	a.suppressUpdateNotice = false
	a.updateResult = func() update.Result { return update.Result{} }
	var finishUpdateCheck func()
	a.onCommandResolved = func(cmd *cobra.Command) {
		finishUpdateCheck = a.startUpdateCheck(cmd.Context(), cmd)
	}
	defer func() {
		a.onCommandResolved = nil
		if finishUpdateCheck != nil {
			finishUpdateCheck()
		}
	}()

	root := a.NewRootCmd()
	root.SetArgs(args)

	cmd, err := root.ExecuteContextC(ctx)
	if err == nil {
		return exitcode.OK
	}

	// Normalize Cobra argument/unknown-command errors to exit code 2.
	var ce *exitcode.CodedError
	if !errors.As(err, &ce) && isCobraUsageError(err) {
		err = exitcode.Wrap(exitcode.InvalidArgs, "INVALID_ARGUMENT", err.Error(), err)
	}

	format, parseErr := output.ParseFormat(a.flags.Output)
	if parseErr != nil {
		format = output.FormatJSON
	}
	w := &output.Writer{
		Out:    a.Out,
		ErrOut: a.ErrOut,
		Format: format,
	}
	cmdPath := "pinepix"
	if cmd != nil {
		cmdPath = cmd.CommandPath()
	}
	_ = w.WriteError(err, &output.Meta{
		Profile: a.flags.Profile,
		Command: cmdPath,
		DryRun:  a.flags.DryRun,
		Update:  a.currentUpdateNotice(),
	})
	return exitcode.CodeOf(err)
}

// startUpdateCheck looks for a newer release while the command runs. The returned
// function prints the notice on stderr, at most once per check interval.
func (a *App) startUpdateCheck(ctx context.Context, cmd *cobra.Command) func() {
	a.updateResult = func() update.Result { return update.Result{} }
	// Skip local-only commands, shell completion, and self-upgrade after full subcommand resolution.
	if a.Updates == nil || shouldSkipUpdateCheck(cmd) {
		return func() {}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ch := make(chan update.Result, 1)
	go func() { ch <- a.Updates.Check(ctx) }()
	a.updateResult = sync.OnceValue(func() update.Result { return <-ch })
	return func() {
		if a.suppressUpdateNotice || a.ErrOut == nil {
			return
		}
		if r := a.updateResult(); r.Fresh {
			_, _ = fmt.Fprintln(a.ErrOut, upgradeHint(a.currentVersion(), r.Latest))
		}
	}
}

func shouldSkipUpdateCheck(cmd *cobra.Command) bool {
	if cmd == nil || cmd.Parent() == nil {
		return true
	}
	for c := cmd; c != nil; c = c.Parent() {
		if c.Annotations[annotationSkipUpdateCheck] == "true" {
			return true
		}
		if strings.HasPrefix(c.Name(), "__complete") {
			return true
		}
	}
	return false
}

func upgradeHint(current, latest string) string {
	return fmt.Sprintf("pinepix %s is available (installed: %s). Upgrade: %s (or %s)", latest, current, update.UpgradeCommand(), update.InstallCommand())
}

// rejectUnknownSubcommands makes command groups fail on unknown subcommands.
// Cobra otherwise prints the group help and exits 0, which callers read as success.
func rejectUnknownSubcommands(parent *cobra.Command) {
	for _, cmd := range parent.Commands() {
		if cmd.HasSubCommands() && !cmd.Runnable() {
			cmd.RunE = func(cmd *cobra.Command, args []string) error {
				if len(args) > 0 {
					return exitcode.InvalidArg(fmt.Sprintf("unknown command %q for %q", args[0], cmd.CommandPath()))
				}
				return cmd.Help()
			}
		}
		rejectUnknownSubcommands(cmd)
	}
}

func isCobraUsageError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	patterns := []string{
		"unknown command",
		"unknown flag",
		"unknown shorthand flag",
		"required flag(s)",
		"accepts ",
		"requires at least",
		"requires at most",
		"invalid argument",
		"flag needs an argument",
	}
	for _, p := range patterns {
		if strings.Contains(msg, p) {
			return true
		}
	}
	return false
}
