package cli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/output"
	"github.com/pinepix-ai/pinepix-cli/internal/update"
	"github.com/pinepix-ai/pinepix-cli/internal/version"
)

type GlobalFlags struct {
	Output         string
	JQ             string
	DryRun         bool
	Profile        string
	BaseURL        string
	CreditCeiling  int64
	HasCeiling     bool
	IdempotencyKey string
	Task           string
	TaskBudget     int64
	HasTaskBudget  bool
}

// taskKeyPattern matches pinepix-server TaskAttributionContext.
var taskKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:/@-]{1,128}$`)

type App struct {
	In          io.Reader
	Out         io.Writer
	ErrOut      io.Writer
	ConfigStore *config.Store
	CredStore   auth.CredentialStore
	Clock       auth.Clock
	Sleeper     auth.Sleeper
	Browser     auth.BrowserOpener
	HTTPClient  *http.Client
	Getenv      func(string) string
	Updates     *update.Checker  // nil disables the new-version check
	Upgrader    *update.Upgrader // nil constructs a default Upgrader on demand

	flags                GlobalFlags
	updateResult         func() update.Result
	onCommandResolved    func(*cobra.Command)
	suppressUpdateNotice bool
	authRefreshMu        sync.Mutex
}

func NewDefaultApp() (*App, error) {
	cfgStore, err := config.NewStore("")
	if err != nil {
		return nil, err
	}
	var credStore auth.CredentialStore = auth.NewKeyringStore()
	if strings.EqualFold(strings.TrimSpace(os.Getenv(auth.EnvCredStorageMode)), "file") {
		fs, ferr := auth.NewFileStore("")
		if ferr != nil {
			return nil, ferr
		}
		credStore = fs
	}
	var updates *update.Checker
	if os.Getenv(update.EnvDisable) == "" && os.Getenv("CI") == "" {
		updates = &update.Checker{
			Current:   version.Version,
			URL:       update.LatestURL,
			StatePath: filepath.Join(filepath.Dir(cfgStore.Path), "update-check.json"),
			Now:       time.Now,
		}
	}
	return &App{
		In:          os.Stdin,
		Out:         os.Stdout,
		ErrOut:      os.Stderr,
		ConfigStore: cfgStore,
		CredStore:   credStore,
		Clock:       auth.RealClock{},
		Sleeper:     auth.RealSleeper{},
		Browser:     auth.OSBrowserOpener{},
		Getenv:      os.Getenv,
		Updates:     updates,
	}, nil
}

func (a *App) getenv(key string) string {
	if a.Getenv != nil {
		return a.Getenv(key)
	}
	return os.Getenv(key)
}

func (a *App) clock() auth.Clock {
	if a.Clock != nil {
		return a.Clock
	}
	return auth.RealClock{}
}

func (a *App) sleeper() auth.Sleeper {
	if a.Sleeper != nil {
		return a.Sleeper
	}
	return auth.RealSleeper{}
}

func (a *App) browser() auth.BrowserOpener {
	if a.Browser != nil {
		return a.Browser
	}
	return auth.OSBrowserOpener{}
}

func (a *App) writer() (*output.Writer, error) {
	format, err := output.ParseFormat(a.flags.Output)
	if err != nil {
		return nil, err
	}
	return &output.Writer{
		Out:    a.Out,
		ErrOut: a.ErrOut,
		Format: format,
		JQExpr: a.flags.JQ,
	}, nil
}

func (a *App) loadConfig() (*config.Config, error) {
	if a.ConfigStore == nil {
		return config.Default(), nil
	}
	return a.ConfigStore.Load()
}

func (a *App) resolveProfileAndBaseURL() (string, string, *config.Config, error) {
	cfg, err := a.loadConfig()
	if err != nil {
		return "", "", nil, exitcode.Wrap(exitcode.GeneralError, "CONFIG_LOAD_ERROR", "failed loading CLI config", err)
	}
	profileName := strings.TrimSpace(a.flags.Profile)
	if profileName == "" {
		profileName = strings.TrimSpace(a.getenv(config.EnvProfile))
	}
	if profileName == "" {
		profileName = cfg.ResolveProfileName("")
	}

	baseURL := strings.TrimSpace(a.flags.BaseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(a.getenv(config.EnvBaseURL))
	}
	if baseURL == "" {
		baseURL = cfg.ResolveBaseURL("", profileName)
	}
	baseURL = strings.TrimRight(baseURL, "/")
	return profileName, baseURL, cfg, nil
}

func validateTaskKey(taskKey string) error {
	if !taskKeyPattern.MatchString(taskKey) {
		return exitcode.InvalidArg("task key must match ^[A-Za-z0-9._:/@-]{1,128}$")
	}
	return nil
}

func (a *App) resolveTaskKey() (string, error) {
	raw := strings.TrimSpace(a.flags.Task)
	if raw == "" {
		raw = strings.TrimSpace(a.getenv(config.EnvTaskKey))
	}
	if raw == "" {
		return "", nil
	}
	if err := validateTaskKey(raw); err != nil {
		return "", err
	}
	return raw, nil
}

// resolveTaskBudget returns the credit budget shared by every job under the task key, or nil when unset.
func (a *App) resolveTaskBudget(taskKey string) (*int64, error) {
	budget := a.flags.TaskBudget
	if !a.flags.HasTaskBudget {
		raw := strings.TrimSpace(a.getenv(config.EnvTaskBudget))
		if raw == "" {
			return nil, nil
		}
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, exitcode.InvalidArg(config.EnvTaskBudget + " must be a non-negative integer")
		}
		budget = parsed
	}
	if budget < 0 {
		return nil, exitcode.InvalidArg("the task credit budget must be >= 0")
	}
	if taskKey == "" {
		return nil, exitcode.InvalidArg("a task credit budget needs --task (or PINEPIX_TASK) to know which jobs it covers")
	}
	return &budget, nil
}

// addTaskInfo reports the task attribution of a dry run.
func addTaskInfo(dry map[string]any, client *api.Client) map[string]any {
	if client.TaskKey != "" {
		dry["taskKey"] = client.TaskKey
	}
	if client.TaskBudget != nil {
		dry["taskCreditBudget"] = *client.TaskBudget
	}
	return dry
}

func (a *App) newAPIClient() (*api.Client, string, error) {
	profileName, baseURL, _, err := a.resolveProfileAndBaseURL()
	if err != nil {
		return nil, "", err
	}
	taskKey, err := a.resolveTaskKey()
	if err != nil {
		return nil, "", err
	}
	taskBudget, err := a.resolveTaskBudget(taskKey)
	if err != nil {
		return nil, "", err
	}
	client := api.NewClient(baseURL)
	client.HostPlatform = auth.DetectHostPlatformFromLookup(a.getenv)
	client.TaskKey = taskKey
	client.TaskBudget = taskBudget
	if a.HTTPClient != nil {
		client.HTTPClient = a.HTTPClient
		client.UploadClient = a.HTTPClient
	}
	if a.Updates != nil {
		client.OnServerVersionHint = func(latest, _ string) {
			if latest != "" {
				a.Updates.ObserveLatest(latest)
			}
		}
	}

	explicitProfile := strings.TrimSpace(a.flags.Profile) != ""
	client.AuthProvider = func(ctx context.Context) (string, error) {
		if !explicitProfile {
			if envKey := strings.TrimSpace(a.getenv(auth.EnvAPIKey)); envKey != "" {
				return envKey, nil
			}
			if envTok := strings.TrimSpace(a.getenv(auth.EnvAccessToken)); envTok != "" {
				return envTok, nil
			}
		}
		if a.CredStore == nil {
			return "", exitcode.AuthError("AUTH_REQUIRED", "not logged in; run `pinepix auth login` or `pinepix auth set-key`")
		}
		creds, err := a.CredStore.Get(profileName)
		if err != nil {
			if errors.Is(err, auth.ErrNotFound) {
				return "", exitcode.AuthError("AUTH_REQUIRED", "not logged in for profile "+profileName+"; run `pinepix auth login` or `pinepix auth set-key`")
			}
			return "", exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed reading credentials from keychain", err)
		}

		// Proactively refresh OAuth access token when expiring within 60 seconds.
		if creds.AuthType == auth.AuthTypeOAuth && creds.IsExpired(a.clock().Now(), 60*time.Second) {
			return a.refreshOAuthToken(ctx, client, profileName, creds.AccessToken, false)
		}

		token := creds.BearerToken()
		if token == "" {
			return "", exitcode.AuthError("AUTH_REQUIRED", "stored credentials are empty; run `pinepix auth login`")
		}
		return token, nil
	}

	client.OnUnauthorized = func(ctx context.Context) (string, bool, error) {
		if !explicitProfile && (strings.TrimSpace(a.getenv(auth.EnvAPIKey)) != "" || strings.TrimSpace(a.getenv(auth.EnvAccessToken)) != "") {
			return "", false, nil
		}
		if a.CredStore == nil {
			return "", false, nil
		}
		creds, err := a.CredStore.Get(profileName)
		if err != nil {
			if errors.Is(err, auth.ErrNotFound) {
				return "", false, nil
			}
			return "", false, exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed reading credentials from keychain", err)
		}
		if creds.AuthType != auth.AuthTypeOAuth || strings.TrimSpace(creds.RefreshToken) == "" {
			return "", false, nil
		}
		failedToken := api.FailedTokenFromContext(ctx)
		if failedToken == "" {
			failedToken = creds.AccessToken
		}
		newToken, err := a.refreshOAuthToken(ctx, client, profileName, failedToken, true)
		if err != nil {
			return "", false, err
		}
		return newToken, true, nil
	}

	return client, profileName, nil
}

// refreshOAuthToken serializes OAuth token refresh per App, double-checks CredStore under lock so concurrent
// callers reuse an already-refreshed access token, and preserves transient network/5xx errors instead of
// misclassifying them as TOKEN_EXPIRED.
func (a *App) refreshOAuthToken(
	ctx context.Context,
	client *api.Client,
	profileName string,
	staleAccessToken string,
	force bool,
) (string, error) {
	a.authRefreshMu.Lock()
	defer a.authRefreshMu.Unlock()

	creds, err := a.CredStore.Get(profileName)
	if err != nil {
		if errors.Is(err, auth.ErrNotFound) {
			return "", exitcode.AuthError("AUTH_REQUIRED", "not logged in for profile "+profileName+"; run `pinepix auth login` or `pinepix auth set-key`")
		}
		return "", exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed reading credentials from keychain", err)
	}
	if creds.AuthType != auth.AuthTypeOAuth {
		if tok := creds.BearerToken(); tok != "" {
			return tok, nil
		}
		return "", exitcode.AuthError("AUTH_REQUIRED", "stored credentials are empty; run `pinepix auth login`")
	}

	now := a.clock().Now()
	if creds.AccessToken != "" && !creds.IsExpired(now, 60*time.Second) {
		if !force || (staleAccessToken != "" && creds.AccessToken != staleAccessToken) {
			return creds.AccessToken, nil
		}
	}

	if strings.TrimSpace(creds.RefreshToken) == "" {
		return "", exitcode.AuthError("TOKEN_EXPIRED", "session expired; run `pinepix auth login`")
	}

	tok, refreshErr := client.RefreshToken(ctx, creds.RefreshToken)
	if refreshErr != nil {
		if isRefreshAuthFailure(refreshErr) {
			return "", exitcode.AuthError("TOKEN_EXPIRED", "failed refreshing session; run `pinepix auth login`")
		}
		return "", refreshErr
	}
	if strings.TrimSpace(tok.AccessToken) == "" {
		return "", exitcode.New(exitcode.GeneralError, "TOKEN_REFRESH_INVALID", "token refresh response did not include an access token")
	}

	updatedAt := a.clock().Now()
	updated := &auth.Credentials{
		AuthType:     auth.AuthTypeOAuth,
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		Scopes:       tok.Scopes,
		UpdatedAt:    updatedAt,
	}
	if tok.ExpiresIn > 0 {
		updated.ExpiresAt = updatedAt.Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	if updated.RefreshToken == "" {
		updated.RefreshToken = creds.RefreshToken
	}
	if err := a.CredStore.Set(profileName, updated); err != nil {
		return "", exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed saving refreshed token to keychain", err)
	}
	return updated.AccessToken, nil
}

func isRefreshAuthFailure(err error) bool {
	if err == nil {
		return false
	}
	ce := exitcode.AsCoded(err)
	switch ce.Code {
	case exitcode.AuthRequired, exitcode.InvalidArgs:
		return true
	}
	switch ce.ErrCode {
	case "AUTH_REQUIRED", "UNAUTHORIZED", "TOKEN_EXPIRED", "TOKEN_REVOKED",
		"INVALID_GRANT", "INVALID_TOKEN", "INVALID_REFRESH_TOKEN",
		"REFRESH_TOKEN_EXPIRED", "REFRESH_TOKEN_REVOKED":
		return true
	}
	return false
}

func (a *App) emitSuccess(command, profile, requestID string, data any) error {
	w, err := a.writer()
	if err != nil {
		return err
	}
	return w.WriteSuccess(data, &output.Meta{
		RequestID: requestID,
		Profile:   profile,
		Command:   command,
		DryRun:    a.flags.DryRun,
		Update:    a.currentUpdateNotice(),
	})
}

func (a *App) currentVersion() string {
	if a.Updates != nil && strings.TrimSpace(a.Updates.Current) != "" {
		return strings.TrimSpace(a.Updates.Current)
	}
	return version.Version
}

func (a *App) latestAvailableVersion() string {
	if a.Updates == nil {
		return ""
	}
	current := a.currentVersion()
	latest := ""
	if a.updateResult != nil {
		latest = a.updateResult().Latest
	}
	if obs := a.Updates.CachedNewer(); update.Newer(obs, latest) || (latest == "" && obs != "") {
		latest = obs
	}
	if !update.Newer(latest, current) {
		return ""
	}
	return latest
}

func (a *App) currentUpdateNotice() *output.UpdateNotice {
	if a.suppressUpdateNotice {
		return nil
	}
	latest := a.latestAvailableVersion()
	if latest == "" {
		return nil
	}
	current := a.currentVersion()
	return &output.UpdateNotice{
		CurrentVersion: current,
		LatestVersion:  latest,
		UpgradeCommand: update.UpgradeCommand(),
		Message:        upgradeHint(current, latest),
	}
}

func (a *App) creditCeilingPtr() *int64 {
	if !a.flags.HasCeiling {
		return nil
	}
	v := a.flags.CreditCeiling
	return &v
}
