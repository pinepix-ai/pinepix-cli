package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestVideoRunRejectsMixingFramesAndReferencesWithoutNetworkCall(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_video_flag_validation",
	})

	cases := []struct {
		name string
		args []string
	}{
		{
			name: "first-frame with ref",
			args: []string{"video", "run", "--prompt", "hero", "--model", "seedance-2.6", "--first-frame", "101", "--ref", "102", "--no-wait"},
		},
		{
			name: "last-frame with ref",
			args: []string{"video", "run", "--prompt", "hero", "--model", "seedance-2.6", "--last-frame", "101", "--ref", "102", "--no-wait"},
		},
		{
			name: "first-frame with ref-video",
			args: []string{"video", "run", "--prompt", "hero", "--model", "seedance-2.6", "--first-frame", "101", "--ref-video", "201", "--no-wait"},
		},
		{
			name: "first-frame with ref-audio",
			args: []string{"video", "run", "--prompt", "hero", "--model", "seedance-2.6", "--first-frame", "101", "--ref-audio", "301=VOICE_CLONE", "--no-wait"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits.Store(0)
			out.Reset()
			code := app.Execute(context.Background(), tc.args)
			if code != exitcode.InvalidArgs {
				t.Fatalf("expected exit %d, got %d; stdout=%s", exitcode.InvalidArgs, code, out.String())
			}
			if hits.Load() != 0 {
				t.Fatalf("expected zero HTTP requests on flag conflict, got %d", hits.Load())
			}
			env := decodeEnvelope(t, out)
			if env.Error == nil || env.Error.Code != "INVALID_ARGUMENT" {
				t.Fatalf("expected INVALID_ARGUMENT error, got %+v", env.Error)
			}
			if !strings.Contains(env.Error.Message, "@Image 1") {
				t.Fatalf("expected actionable keyframe guidance in error message, got %q", env.Error.Message)
			}
		})
	}
}
