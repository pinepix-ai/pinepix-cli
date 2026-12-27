package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

const maxDramaQuoteJobs = 50

func (a *App) newDramaQuoteCmd() *cobra.Command {
	var (
		steps             []string
		episode           int
		jobsRaw, jobsFile string
	)
	cmd := &cobra.Command{
		Use:   "quote <projectId>",
		Short: "Quote drama jobs before submitting, without freezing credits (POST /v1/drama/projects/{id}/quote)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if episode < 1 {
				return exitcode.InvalidArg("--episode must be >= 1")
			}
			if jobsRaw != "" && jobsFile != "" {
				return exitcode.InvalidArg("--jobs and --jobs-file cannot be combined")
			}
			jobs := make([]any, 0, len(steps))
			for _, raw := range steps {
				step := strings.ToUpper(strings.TrimSpace(raw))
				planning := map[string]any{"step": step}
				switch step {
				case "BIBLE":
				case "SCRIPT", "STORYBOARD":
					planning["episodeNumber"] = episode
				default:
					return exitcode.InvalidArg("--step must be bible, script, or storyboard")
				}
				jobs = append(jobs, map[string]any{"planning": planning})
			}
			raw := []byte(jobsRaw)
			if jobsFile != "" {
				var err error
				if raw, err = os.ReadFile(jobsFile); err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "FILE_NOT_FOUND", "failed reading --jobs-file", err)
				}
			}
			if len(raw) > 0 {
				var extra []any
				if err := json.Unmarshal(raw, &extra); err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "jobs must be a valid JSON array", err)
				}
				jobs = append(jobs, extra...)
			}
			if len(jobs) == 0 || len(jobs) > maxDramaQuoteJobs {
				return exitcode.InvalidArg(fmt.Sprintf("provide 1 to %d jobs with --step, --jobs, or --jobs-file", maxDramaQuoteJobs))
			}
			return a.fetchJSON(cmd, http.MethodPost, "/v1/drama/projects/"+url.PathEscape(args[0])+"/quote",
				map[string]any{"jobs": jobs})
		},
	}
	cmd.Flags().StringSliceVar(&steps, "step", nil, "Planning steps to quote: bible | script | storyboard (repeatable)")
	cmd.Flags().IntVar(&episode, "episode", 1, "Episode number for script and storyboard steps")
	cmd.Flags().StringVar(&jobsRaw, "jobs", "", `JSON array of jobs, one type per entry: [{"image":{...}},{"video":{...}}] (types: planning, image, tts, video, lipsync, transcribe, export)`)
	cmd.Flags().StringVar(&jobsFile, "jobs-file", "", "Path to a JSON file containing the jobs array")
	return cmd
}

func (a *App) newDramaEpisodeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "episode",
		Short: "Add an episode to a drama project or delete its last one",
	}
	addCmd := &cobra.Command{
		Use:   "add <projectId>",
		Short: "Append one episode (POST /v1/drama/projects/{id}/episodes)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/episodes", nil, false)
		},
	}

	var (
		episode int
		yes     bool
	)
	deleteCmd := &cobra.Command{
		Use:   "delete <projectId>",
		Short: "Delete the last episode (DELETE /v1/drama/projects/{id}/episodes/{n}; requires --yes)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if episode < 1 {
				return exitcode.InvalidArg("--episode is required and must be the last episode number")
			}
			if !yes && !a.flags.DryRun {
				return exitcode.ConfirmationError("CONFIRMATION_REQUIRED",
					"deleting an episode removes its script and storyboard; re-run with --yes",
					map[string]any{
						"projectId":     args[0],
						"episodeNumber": episode,
						"nextAction": fmt.Sprintf("pinepix drama episode delete %s --episode %d --yes --output json",
							args[0], episode),
					}, "")
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodDelete,
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/episodes/"+strconv.Itoa(episode), nil, false)
		},
	}
	deleteCmd.Flags().IntVar(&episode, "episode", 0, "Number of the last episode (required)")
	deleteCmd.Flags().BoolVar(&yes, "yes", false, "Confirm deletion")
	cmd.AddCommand(addCmd, deleteCmd)
	return cmd
}
