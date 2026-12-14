package auth

import (
	"os"
	"strings"
)

// DetectHostPlatform identifies the calling agent host via well-known HOST_MARKERS
// environment variables so device authorization pages can display accurate context.
func DetectHostPlatform() string {
	return DetectHostPlatformFromLookup(os.Getenv)
}

func DetectHostPlatformFromLookup(getenv func(string) string) string {
	if getenv == nil {
		return "terminal"
	}
	switch {
	case getenv("CODEX_THREAD_ID") != "" || getenv("CODEX_SANDBOX") != "":
		return "codex"
	case getenv("CLAUDECODE") != "" || getenv("CLAUDE_CODE_ENTRYPOINT") != "":
		return "claude_code"
	case strings.EqualFold(getenv("CODEBUDDY_HOST"), "workbuddy-desktop") || getenv("WORKBUDDY_HOME") != "":
		return "workbuddy"
	case getenv("CURSOR_AGENT") != "" || getenv("CURSOR_TRACE_ID") != "":
		return "cursor"
	case getenv("OPENCODE") != "":
		return "opencode"
	case getenv("GEMINI_CLI") != "":
		return "gemini_cli"
	default:
		return "terminal"
	}
}

func DefaultDeviceLabel() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		return "pinepix-cli"
	}
	return host
}
