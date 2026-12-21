package auth

import (
	"strings"
	"testing"
)

func TestDetectHostPlatformFromLookupBoundaries(t *testing.T) {
	if got := DetectHostPlatformFromLookup(nil); got != "terminal" {
		t.Fatalf("nil lookup must fall back to terminal, got %q", got)
	}

	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "codex sandbox", env: map[string]string{"CODEX_SANDBOX": "1"}, want: "codex"},
		{name: "claude entrypoint", env: map[string]string{"CLAUDE_CODE_ENTRYPOINT": "cli"}, want: "claude_code"},
		{name: "workbuddy home", env: map[string]string{"WORKBUDDY_HOME": "/tmp/wb"}, want: "workbuddy"},
		{name: "workbuddy host case fold", env: map[string]string{"CODEBUDDY_HOST": "WorkBuddy-Desktop"}, want: "workbuddy"},
		{name: "cursor trace", env: map[string]string{"CURSOR_TRACE_ID": "tr-1"}, want: "cursor"},
		{name: "empty values ignored", env: map[string]string{"CODEX_THREAD_ID": "", "CURSOR_AGENT": ""}, want: "terminal"},
		{
			name: "codex wins over later markers",
			env: map[string]string{
				"CODEX_THREAD_ID": "th-9",
				"CLAUDECODE":      "1",
				"CURSOR_AGENT":    "1",
			},
			want: "codex",
		},
		{
			name: "claude wins over cursor",
			env: map[string]string{
				"CLAUDECODE":   "1",
				"CURSOR_AGENT": "1",
			},
			want: "claude_code",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectHostPlatformFromLookup(func(k string) string { return tc.env[k] })
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDefaultDeviceLabelNeverEmpty(t *testing.T) {
	got := strings.TrimSpace(DefaultDeviceLabel())
	if got == "" {
		t.Fatalf("DefaultDeviceLabel must never return empty")
	}
}
