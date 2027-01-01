package auth

import "testing"

func TestValidateBrowserURLAndOSBrowserOpenerAllowlist(t *testing.T) {
	allowed := []string{
		"https://pinepix.ai/auth/device?user_code=ABCD-1234",
		"HTTPS://pinepix.ai/device",
		"http://localhost:8080/callback",
		"http://127.0.0.1:9000/cb?code=1",
		"http://[::1]:8080/cb",
	}
	for _, u := range allowed {
		if err := ValidateBrowserURL(u); err != nil {
			t.Errorf("ValidateBrowserURL(%q) unexpectedly failed: %v", u, err)
		}
	}

	rejected := []string{
		"",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"data:text/html,hello",
		"ftp://example.com/resource",
		"smb://files.example.com/share",
		"http://pinepix.ai/auth/device",
		"http://0.0.0.0:8080/auth",
		"https:///missing-host",
		"https:opaque-target",
		"https://pinepix.ai/auth\n--bad",
		"https://pinepix.ai/auth\r\nHost:evil",
		"https://pinepix.ai/auth\x00null",
		"https://pinepix.ai/auth with-space",
		"-a /Applications/TextEdit.app",
	}
	var opener OSBrowserOpener
	for _, u := range rejected {
		if err := ValidateBrowserURL(u); err == nil {
			t.Errorf("ValidateBrowserURL(%q) must fail", u)
		}
		if err := opener.Open(u); err == nil {
			t.Errorf("OSBrowserOpener.Open(%q) must reject unsafe URL", u)
		}
	}
}
