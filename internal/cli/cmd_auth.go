package cli

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

var defaultOAuthScopes = []string{"account:read", "media:read", "media:write", "project:read", "project:write"}

func (a *App) newAuthCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Authenticate with Pine Pix via OAuth Device Flow or Scoped API Key and manage profiles",
	}

	cmd.AddCommand(
		a.newAuthLoginCmd(),
		a.newAuthWaitCmd(),
		a.newAuthStatusCmd(),
		a.newAuthSetKeyCmd(),
		a.newAuthListCmd(),
		a.newAuthUseCmd(),
		a.newAuthRenameCmd(),
		a.newAuthLogoutCmd(),
		a.newAuthAccountCmd(),
	)
	return cmd
}

func (a *App) newAuthLoginCmd() *cobra.Command {
	var (
		noBrowser    bool
		deviceLabel  string
		hostPlatform string
		scopes       []string
	)
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Initiate OAuth 2.0 Device Flow authorization (RFC 8628)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			if len(scopes) == 0 {
				scopes = append([]string(nil), defaultOAuthScopes...)
			}
			if strings.TrimSpace(deviceLabel) == "" {
				deviceLabel = auth.DefaultDeviceLabel()
			}
			resolvedHost := normalizeHostPlatform(hostPlatform)
			if resolvedHost == "" {
				resolvedHost = auth.DetectHostPlatformFromLookup(a.getenv)
			}
			client.HostPlatform = resolvedHost

			resp, meta, err := client.StartDeviceAuth(cmd.Context(), auth.DeviceCodeRequest{
				ClientName:   "pinepix-cli",
				HostPlatform: resolvedHost,
				DeviceLabel:  deviceLabel,
				Scopes:       scopes,
			})
			if err != nil {
				return err
			}

			w, err := a.writer()
			if err != nil {
				return err
			}
			verifyURL := resp.VerificationURIComplete
			if verifyURL == "" {
				verifyURL = resp.VerificationURI
			}
			w.Note("Authorize Pine Pix CLI at: %s (code: %s)", verifyURL, resp.UserCode)

			browserOpened := false
			if !noBrowser && verifyURL != "" {
				if valErr := auth.ValidateBrowserURL(verifyURL); valErr != nil {
					w.Note("Could not open browser automatically (%v); verify the URL above manually.", valErr)
				} else if openErr := a.browser().Open(verifyURL); openErr != nil {
					w.Note("Could not open browser automatically (%v); open the URL above manually.", openErr)
				} else {
					browserOpened = true
				}
			}

			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, map[string]any{
				"profile":                 profile,
				"deviceCode":              resp.DeviceCode,
				"userCode":                resp.UserCode,
				"verificationUri":         resp.VerificationURI,
				"verificationUriComplete": resp.VerificationURIComplete,
				"expiresIn":               resp.ExpiresIn,
				"interval":                resp.Interval,
				"browserOpened":           browserOpened,
				"nextCommand":             "pinepix auth wait --device-code " + resp.DeviceCode + " --output json",
			})
		},
	}

	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "Print verification URL to stderr without launching a browser")
	cmd.Flags().StringVar(&deviceLabel, "device-label", "", "Custom device label shown on the Web approval page")
	cmd.Flags().StringVar(&hostPlatform, "host", "", "Override detected agent host platform (e.g. claude-code, codex, workbuddy, cursor)")
	cmd.Flags().StringSliceVar(&scopes, "scopes", defaultOAuthScopes, "OAuth scopes to request")
	return cmd
}

func normalizeHostPlatform(raw string) string {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return ""
	}
	return strings.ReplaceAll(trimmed, "-", "_")
}

func (a *App) newAuthStatusCmd() *cobra.Command {
	var verify bool
	cmd := &cobra.Command{
		Use:         "status",
		Short:       "Inspect local authentication state for the active profile (optionally verify remotely)",
		Args:        cobra.NoArgs,
		Annotations: skipUpdateCheckAnnotations(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			profile, baseURL, cfg, err := a.resolveProfileAndBaseURL()
			if err != nil {
				return err
			}

			p := cfg.Profiles[profile]
			explicitProfile := strings.TrimSpace(a.flags.Profile) != ""
			status := map[string]any{
				"authenticated": false,
				"profile":       profile,
				"baseUrl":       baseURL,
				"source":        "none",
				"authType":      p.AuthType,
				"accountLabel":  p.AccountLabel,
			}

			switch {
			case !explicitProfile && strings.TrimSpace(a.getenv(auth.EnvAPIKey)) != "":
				status["authenticated"] = true
				status["source"] = "env_api_key"
				status["authType"] = auth.AuthTypeAPIKey
				status["keyPrefix"] = maskAPIKey(strings.TrimSpace(a.getenv(auth.EnvAPIKey)))
			case !explicitProfile && strings.TrimSpace(a.getenv(auth.EnvAccessToken)) != "":
				status["authenticated"] = true
				status["source"] = "env_access_token"
				status["authType"] = auth.AuthTypeOAuth
			case a.CredStore != nil:
				creds, getErr := a.CredStore.Get(profile)
				if getErr == nil && creds != nil && creds.BearerToken() != "" {
					status["authenticated"] = true
					status["source"] = "keychain"
					status["authType"] = creds.AuthType
					if len(creds.Scopes) > 0 {
						status["scopes"] = creds.Scopes
					}
					if !creds.ExpiresAt.IsZero() {
						status["expiresAt"] = creds.ExpiresAt.UTC().Format(time.RFC3339)
						status["expired"] = creds.IsExpired(a.clock().Now(), 0)
					}
					if creds.AuthType == auth.AuthTypeAPIKey && creds.APIKey != "" {
						status["keyPrefix"] = maskAPIKey(creds.APIKey)
					}
				} else if getErr != nil && !errors.Is(getErr, auth.ErrNotFound) {
					return exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed reading credentials from keychain", getErr)
				}
			}

			if verify {
				client, _, cErr := a.newAPIClient()
				if cErr != nil {
					return cErr
				}
				var info api.UserProfile
				meta, reqErr := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/me", nil, &info, nil)
				if reqErr != nil {
					return reqErr
				}
				status["authenticated"] = true
				status["verified"] = true
				status["account"] = info
				return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, status)
			}

			return a.emitSuccess(cmd.CommandPath(), profile, "", status)
		},
	}
	cmd.Flags().BoolVar(&verify, "verify", false, "Verify credentials remotely via GET /v1/me")
	return cmd
}

func (a *App) newAuthWaitCmd() *cobra.Command {
	var (
		deviceCode string
		timeout    time.Duration
		interval   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "wait",
		Short: "Wait for an initiated OAuth Device Flow login to be approved in the browser",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(deviceCode) == "" {
				return exitcode.InvalidArg("--device-code is required")
			}
			if a.CredStore == nil {
				return exitcode.New(exitcode.GeneralError, "KEYCHAIN_UNAVAILABLE", "credential store is not configured")
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			_, _, cfg, err := a.resolveProfileAndBaseURL()
			if err != nil {
				return err
			}

			tok, err := auth.WaitForDeviceAuth(cmd.Context(), client, deviceCode, interval, timeout, a.clock(), a.sleeper())
			if err != nil {
				return err
			}

			now := a.clock().Now()
			creds := &auth.Credentials{
				AuthType:     auth.AuthTypeOAuth,
				AccessToken:  tok.AccessToken,
				RefreshToken: tok.RefreshToken,
				ExpiresAt:    now.Add(time.Duration(tok.ExpiresIn) * time.Second),
				Scopes:       tok.Scopes,
				UpdatedAt:    now,
			}
			if err := a.CredStore.Set(profile, creds); err != nil {
				return exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed storing credentials in OS keychain", err)
			}

			p := cfg.EnsureProfile(profile)
			p.AuthType = auth.AuthTypeOAuth
			if tok.AccountLabel != "" {
				p.AccountLabel = tok.AccountLabel
			}
			if strings.TrimSpace(a.flags.BaseURL) != "" {
				p.BaseURL = strings.TrimRight(strings.TrimSpace(a.flags.BaseURL), "/")
			}
			cfg.Profiles[profile] = p
			if strings.TrimSpace(a.flags.Profile) == "" || cfg.ActiveProfile == "" {
				cfg.ActiveProfile = profile
			}
			if a.ConfigStore != nil {
				if err := a.ConfigStore.Save(cfg); err != nil {
					return exitcode.Wrap(exitcode.GeneralError, "CONFIG_SAVE_ERROR", "failed saving CLI profile config", err)
				}
			}

			return a.emitSuccess(cmd.CommandPath(), profile, "", map[string]any{
				"authenticated": true,
				"profile":       profile,
				"authType":      auth.AuthTypeOAuth,
				"accountLabel":  p.AccountLabel,
				"scopes":        tok.Scopes,
				"expiresAt":     creds.ExpiresAt.UTC().Format(time.RFC3339),
			})
		},
	}

	cmd.Flags().StringVar(&deviceCode, "device-code", "", "Device code returned by `pinepix auth login`")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration before exiting with code 20")
	cmd.Flags().DurationVar(&interval, "interval", auth.DefaultDevicePollInterval, "Initial polling interval")
	return cmd
}

func (a *App) newAuthSetKeyCmd() *cobra.Command {
	var fromEnv bool
	cmd := &cobra.Command{
		Use:         "set-key",
		Short:       "Store a Scoped API Key into the OS keychain via stdin or PINEPIX_API_KEY",
		Args:        cobra.NoArgs,
		Annotations: skipUpdateCheckAnnotations(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.CredStore == nil {
				return exitcode.New(exitcode.GeneralError, "KEYCHAIN_UNAVAILABLE", "credential store is not configured")
			}
			var rawKey string
			if fromEnv {
				rawKey = strings.TrimSpace(a.getenv(auth.EnvAPIKey))
			} else if a.In != nil {
				b, err := io.ReadAll(io.LimitReader(a.In, 4096))
				if err != nil {
					return exitcode.Wrap(exitcode.GeneralError, "STDIN_READ_ERROR", "failed reading API key from stdin", err)
				}
				rawKey = strings.TrimSpace(string(b))
			}

			if rawKey == "" {
				return exitcode.InvalidArg("API key is empty; pipe it via stdin or pass --from-env with PINEPIX_API_KEY")
			}
			if !strings.HasPrefix(rawKey, auth.KeyPrefixPrefix) {
				return exitcode.InvalidArg("API key must start with `pk_` (e.g. pk_live_...)")
			}

			profile, _, cfg, err := a.resolveProfileAndBaseURL()
			if err != nil {
				return err
			}

			now := a.clock().Now()
			if err := a.CredStore.Set(profile, &auth.Credentials{
				AuthType:  auth.AuthTypeAPIKey,
				APIKey:    rawKey,
				UpdatedAt: now,
			}); err != nil {
				return exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed storing API key in OS keychain", err)
			}

			p := cfg.EnsureProfile(profile)
			p.AuthType = auth.AuthTypeAPIKey
			if strings.TrimSpace(a.flags.BaseURL) != "" {
				p.BaseURL = strings.TrimRight(strings.TrimSpace(a.flags.BaseURL), "/")
			}
			cfg.Profiles[profile] = p
			if strings.TrimSpace(a.flags.Profile) == "" || cfg.ActiveProfile == "" {
				cfg.ActiveProfile = profile
			}
			if a.ConfigStore != nil {
				if err := a.ConfigStore.Save(cfg); err != nil {
					return exitcode.Wrap(exitcode.GeneralError, "CONFIG_SAVE_ERROR", "failed saving CLI profile config", err)
				}
			}

			return a.emitSuccess(cmd.CommandPath(), profile, "", map[string]any{
				"authenticated": true,
				"profile":       profile,
				"authType":      auth.AuthTypeAPIKey,
				"keyPrefix":     maskAPIKey(rawKey),
			})
		},
	}

	cmd.Flags().BoolVar(&fromEnv, "from-env", false, "Read API key from PINEPIX_API_KEY environment variable")
	return cmd
}

func (a *App) newAuthListCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "list",
		Short:       "List configured local CLI profiles",
		Args:        cobra.NoArgs,
		Annotations: skipUpdateCheckAnnotations(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			profiles := cfg.SortedProfiles()
			items := make([]map[string]any, 0, len(profiles))
			for _, p := range profiles {
				hasCreds := false
				if a.CredStore != nil {
					if _, err := a.CredStore.Get(p.Name); err == nil {
						hasCreds = true
					}
				}
				items = append(items, map[string]any{
					"name":           p.Name,
					"active":         p.Name == cfg.ActiveProfile,
					"baseUrl":        cfg.ResolveBaseURLWithEnv("", p.Name, a.getenv),
					"authType":       p.AuthType,
					"accountLabel":   p.AccountLabel,
					"hasCredentials": hasCreds,
				})
			}
			return a.emitSuccess(cmd.CommandPath(), cfg.ActiveProfile, "", map[string]any{
				"activeProfile": cfg.ActiveProfile,
				"profiles":      items,
			})
		},
	}
}

func (a *App) newAuthUseCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "use <profile>",
		Short:       "Switch the active CLI profile",
		Args:        cobra.ExactArgs(1),
		Annotations: skipUpdateCheckAnnotations(),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := strings.TrimSpace(args[0])
			if target == "" {
				return exitcode.InvalidArg("profile name must not be empty")
			}
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			if _, ok := cfg.Profiles[target]; !ok {
				return exitcode.InvalidArg("profile not found: " + target)
			}
			cfg.ActiveProfile = target
			if a.ConfigStore != nil {
				if err := a.ConfigStore.Save(cfg); err != nil {
					return exitcode.Wrap(exitcode.GeneralError, "CONFIG_SAVE_ERROR", "failed saving CLI config", err)
				}
			}
			return a.emitSuccess(cmd.CommandPath(), target, "", map[string]any{
				"activeProfile": target,
			})
		},
	}
}

func (a *App) newAuthRenameCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "rename <old> <new>",
		Short:       "Rename an existing CLI profile and migrate its keychain credentials",
		Args:        cobra.ExactArgs(2),
		Annotations: skipUpdateCheckAnnotations(),
		RunE: func(cmd *cobra.Command, args []string) error {
			oldName := strings.TrimSpace(args[0])
			newName := strings.TrimSpace(args[1])
			if oldName == "" || newName == "" {
				return exitcode.InvalidArg("both old and new profile names are required")
			}
			if oldName == newName {
				return exitcode.InvalidArg("new profile name must differ from old name")
			}
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			p, ok := cfg.Profiles[oldName]
			if !ok {
				return exitcode.InvalidArg("profile not found: " + oldName)
			}
			if _, exists := cfg.Profiles[newName]; exists {
				return exitcode.InvalidArg("target profile already exists: " + newName)
			}

			migratedCreds := false
			if a.CredStore != nil {
				creds, err := a.CredStore.Get(oldName)
				if err == nil {
					if err := a.CredStore.Set(newName, creds); err != nil {
						return exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed migrating keychain entry", err)
					}
					migratedCreds = true
				} else if !errors.Is(err, auth.ErrNotFound) {
					return exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed reading old keychain entry", err)
				}
			}

			delete(cfg.Profiles, oldName)
			p.Name = newName
			cfg.Profiles[newName] = p
			if cfg.ActiveProfile == oldName {
				cfg.ActiveProfile = newName
			}
			if a.ConfigStore != nil {
				if err := a.ConfigStore.Save(cfg); err != nil {
					if migratedCreds && a.CredStore != nil {
						_ = a.CredStore.Delete(newName)
					}
					return exitcode.Wrap(exitcode.GeneralError, "CONFIG_SAVE_ERROR", "failed saving CLI config", err)
				}
			}
			if migratedCreds && a.CredStore != nil {
				if err := a.CredStore.Delete(oldName); err != nil {
					return exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed cleaning old keychain entry", err)
				}
			}
			return a.emitSuccess(cmd.CommandPath(), cfg.ActiveProfile, "", map[string]any{
				"oldName":       oldName,
				"newName":       newName,
				"activeProfile": cfg.ActiveProfile,
			})
		},
	}
}

func (a *App) newAuthLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Remove stored credentials for the selected profile from the OS keychain",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			profile, _, cfg, err := a.resolveProfileAndBaseURL()
			if err != nil {
				return err
			}
			w, _ := a.writer()
			remoteRevoked := false
			if a.CredStore != nil {
				if creds, getErr := a.CredStore.Get(profile); getErr == nil && creds != nil && creds.AuthType == auth.AuthTypeOAuth && strings.TrimSpace(creds.RefreshToken) != "" {
					if client, _, cErr := a.newAPIClient(); cErr == nil {
						if revErr := client.LogoutDevice(cmd.Context(), creds.RefreshToken); revErr == nil {
							remoteRevoked = true
						} else if w != nil {
							w.Note("warning: remote session revocation failed (local credentials will still be removed): %s", exitcode.SanitizeError(revErr))
						}
					} else if w != nil {
						w.Note("warning: skipped remote session revocation (client init failed; local credentials will still be removed): %s", exitcode.SanitizeError(cErr))
					}
				}
				if err := a.CredStore.Delete(profile); err != nil {
					return exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed deleting credentials from OS keychain", err)
				}
			}
			if p, ok := cfg.Profiles[profile]; ok {
				p.AuthType = ""
				p.AccountLabel = ""
				cfg.Profiles[profile] = p
				if a.ConfigStore != nil {
					if err := a.ConfigStore.Save(cfg); err != nil {
						return exitcode.Wrap(exitcode.GeneralError, "CONFIG_SAVE_ERROR", "failed saving CLI config", err)
					}
				}
			}
			return a.emitSuccess(cmd.CommandPath(), profile, "", map[string]any{
				"profile":       profile,
				"loggedOut":     true,
				"remoteRevoked": remoteRevoked,
				"configPath":    configPathOf(a.ConfigStore),
			})
		},
	}
}

func (a *App) newAuthAccountCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "account",
		Short: "Fetch remote identity profile for the active credential",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var info api.UserProfile
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/me", nil, &info, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, info)
		},
	}
}

func maskAPIKey(key string) string {
	if len(key) <= 12 {
		return "pk_***"
	}
	return key[:12] + "..."
}

func configPathOf(s *config.Store) string {
	if s == nil {
		return ""
	}
	return s.Path
}
