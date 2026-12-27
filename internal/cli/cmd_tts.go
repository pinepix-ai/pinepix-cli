package cli

import (
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

const audioTTSPath = "/v1/audio/tts"

// speechOptions holds the text-to-speech inputs shared by `voice tts` and `voice tts-quote`.
type speechOptions struct {
	text, textFile, language, voiceID, model string
	speed                                    float64
}

func (o *speechOptions) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&o.text, "text", "", "Text to speak")
	cmd.Flags().StringVar(&o.textFile, "text-file", "", "Path to a local UTF-8 text file to speak")
	cmd.Flags().StringVar(&o.voiceID, "voice-id", "", "Voice ID from pinepix voice tts-catalog")
	cmd.Flags().StringVar(&o.model, "model", "", "Optional TTS modelId from pinepix voice tts-catalog")
	cmd.Flags().Float64Var(&o.speed, "speed", 1, "Speech speed (0.5-2.0; the supported range depends on the model)")
}

func (o *speechOptions) payload(cmd *cobra.Command) (map[string]any, error) {
	if o.text != "" && o.textFile != "" {
		return nil, exitcode.InvalidArg("--text and --text-file cannot be combined")
	}
	text := o.text
	if o.textFile != "" {
		b, err := os.ReadFile(o.textFile)
		if err != nil {
			return nil, exitcode.Wrap(exitcode.InvalidArgs, "TEXT_READ_ERROR", "failed reading --text-file", err)
		}
		text = string(b)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, exitcode.InvalidArg("--text or --text-file is required")
	}
	payload := map[string]any{"text": text}
	// Only an explicit language is sent: a default would mislabel text written in another language.
	if cmd.Flags().Changed("language") && strings.TrimSpace(o.language) != "" {
		payload["language"] = strings.TrimSpace(o.language)
	}
	if v := strings.TrimSpace(o.voiceID); v != "" {
		payload["voiceId"] = v
	}
	if v := strings.TrimSpace(o.model); v != "" {
		payload["modelId"] = v
	}
	if cmd.Flags().Changed("speed") {
		if o.speed < 0.5 || o.speed > 2 {
			return nil, exitcode.InvalidArg("--speed must be between 0.5 and 2.0")
		}
		payload["speed"] = o.speed
	}
	return payload, nil
}

func (a *App) newVoiceTTSCmd() *cobra.Command {
	var (
		opts                                 speechOptions
		title, srt, srtFile, videoID, extras string
		noWait                               bool
		timeout, interval                    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "tts",
		Short: "Turn text into speech via POST /v1/audio/tts (with --video: dub that video, same as `pinepix voice dub`)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(opts.voiceID) == "" {
				return exitcode.InvalidArg("--voice-id is required")
			}
			endpoint := audioTTSPath
			var payload map[string]any
			if cmd.Flags().Changed("video") {
				for _, name := range []string{"text-file", "model", "speed", "title"} {
					if cmd.Flags().Changed(name) {
						return exitcode.InvalidArg("--" + name + " cannot be combined with --video; use `pinepix voice dub`")
					}
				}
				srtContent, err := resolveSRTInput(srt, srtFile, opts.text)
				if err != nil {
					return err
				}
				if strings.TrimSpace(videoID) == "" || strings.TrimSpace(opts.language) == "" || srtContent == "" {
					return exitcode.InvalidArg("--video, --language, and --text (or --srt/--srt-file) must not be empty when dubbing")
				}
				endpoint = "/v1/videos/dub"
				payload = map[string]any{
					"assetId":  strings.TrimSpace(videoID),
					"language": strings.TrimSpace(opts.language),
					"voiceId":  strings.TrimSpace(opts.voiceID),
					"srt":      srtContent,
				}
			} else {
				if srt != "" || srtFile != "" {
					return exitcode.InvalidArg("--srt and --srt-file need --video; use --text or --text-file for speech only")
				}
				var err error
				if payload, err = opts.payload(cmd); err != nil {
					return err
				}
				if v := strings.TrimSpace(title); v != "" {
					payload["title"] = v
				}
			}
			if err := mergeExtraJSON(payload, extras); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), endpoint, payload, noWait, interval, timeout)
		},
	}
	opts.register(cmd)
	cmd.Flags().StringVar(&opts.language, "language", "zh", "Language code (e.g. zh, en, ja); the default applies only with --video")
	cmd.Flags().StringVar(&title, "title", "", "Optional title for the generated audio asset")
	cmd.Flags().StringVar(&videoID, "video", "", "Staged video asset ID; switches to dubbing that video")
	cmd.Flags().StringVar(&srt, "srt", "", "Inline SRT subtitle text (only with --video)")
	cmd.Flags().StringVar(&srtFile, "srt-file", "", "Path to a local UTF-8 .srt file (only with --video)")
	cmd.Flags().StringVar(&extras, "extra", "", "Additional JSON request fields")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration")
	cmd.Flags().DurationVar(&interval, "interval", 2*time.Second, "Polling interval")
	return cmd
}

func (a *App) newVoiceTTSQuoteCmd() *cobra.Command {
	var opts speechOptions
	cmd := &cobra.Command{
		Use:   "tts-quote",
		Short: "Quote text-to-speech credits without submitting (POST /v1/audio/tts/quote)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			payload, err := opts.payload(cmd)
			if err != nil {
				return err
			}
			return a.fetchJSON(cmd, http.MethodPost, audioTTSPath+"/quote", payload)
		},
	}
	opts.register(cmd)
	cmd.Flags().StringVar(&opts.language, "language", "", "Optional language code (e.g. zh, en, ja)")
	return cmd
}

func (a *App) newVoiceTTSCatalogCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "tts-catalog",
		Short: "List text-to-speech models, voices, languages, and performance tags (GET /v1/audio/tts/catalog)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.fetchJSON(cmd, http.MethodGet, audioTTSPath+"/catalog", nil)
		},
	}
}

// fetchJSON runs a read-only request and emits the response data unchanged.
func (a *App) fetchJSON(cmd *cobra.Command, method, path string, body any) error {
	client, profile, err := a.newAPIClient()
	if err != nil {
		return err
	}
	var resp any
	meta, err := client.DoJSON(cmd.Context(), method, path, body, &resp, nil)
	if err != nil {
		return err
	}
	return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
}
