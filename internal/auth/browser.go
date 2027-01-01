package auth

import (
	"fmt"
	"net"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
)

type BrowserOpener interface {
	Open(url string) error
}

// ValidateBrowserURL enforces a strict allowlist for browser launch targets:
// https URLs (or http on loopback hosts only), non-empty host, and no ASCII control or whitespace characters.
func ValidateBrowserURL(rawURL string) error {
	if rawURL == "" {
		return fmt.Errorf("invalid browser URL: empty")
	}
	for _, r := range rawURL {
		if r < 0x20 || r == 0x7f || r == ' ' {
			return fmt.Errorf("invalid browser URL: contains disallowed control or whitespace character")
		}
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid browser URL: %w", err)
	}
	if u.Opaque != "" {
		return fmt.Errorf("invalid browser URL: opaque URI not allowed")
	}
	host := u.Hostname()
	if u.Host == "" || host == "" {
		return fmt.Errorf("invalid browser URL: host is required")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(host) {
			return nil
		}
		return fmt.Errorf("invalid browser URL: http scheme is only allowed for loopback hosts")
	default:
		return fmt.Errorf("invalid browser URL: unsupported scheme %q", u.Scheme)
	}
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type OSBrowserOpener struct{}

func (OSBrowserOpener) Open(rawURL string) error {
	if err := ValidateBrowserURL(rawURL); err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("launch browser: %w", err)
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}
