# Pine Pix Auth & Safety Reference

## OAuth 2.0 Device Flow (Default)

Use Device Flow in interactive desktop hosts (Claude Code, Codex, WorkBuddy, Cursor, OpenCode) and remote sandboxes:

```bash
# 1. Start device authorization (add --no-browser in headless environments)
pinepix auth login --output json

# 2. Share verificationUriComplete and userCode with the user, then wait:
pinepix auth wait --device-code <deviceCode> --timeout 5m --output json
```

- If `auth wait` exits `20` (`DEVICE_AUTH_WAIT_TIMEOUT`), resume with the **same** `--device-code`. Do not poll `auth account` in a loop.
- If `auth wait` exits `11` (`DEVICE_CODE_EXPIRED` or `DEVICE_AUTHORIZATION_DENIED`), run `pinepix auth login` again.
- Credentials are stored in the OS keychain (`go-keyring`) and never written to project files or config JSON.
- On headless Linux/Docker/SSH without D-Bus Secret Service, either export `PINEPIX_API_KEY` directly per invocation or opt into `0600`-protected file storage via `export PINEPIX_CREDENTIAL_STORAGE=file`.
- `pinepix auth logout --output json` revokes the remote OAuth CLI session (`POST /v1/auth/device/logout`) before deleting local credentials.

## Scoped API Key (CI / Headless Automation)

When Device Flow is unavailable, read the key from `PINEPIX_API_KEY` or `stdin`:

```bash
pinepix auth set-key --from-env --output json
# or
printf '%s' "$PINEPIX_API_KEY" | pinepix auth set-key --output json
```

Never pass raw API keys on the command line or log them.

## Server-Enforced Credit Ceiling (Exit Code 10)

All billable `POST` commands support `--credit-ceiling <n>` (`X-Credit-Ceiling`) and `--idempotency-key <key>` (`Idempotency-Key`):

1. If a request exceeds the server's auto-approval threshold or the supplied ceiling, the backend rejects without holding credits or enqueuing work and the CLI exits `10`.
2. Show the user `error.details.estimatedCredits`, `error.details.minimumCreditCeiling`, and `error.details.currentAvailableCredits`.
3. Once the user approves, rerun the exact command with `--credit-ceiling <approved>` and `--idempotency-key <returned-key>`.

## Task Credit Budget (Exit Code 10)

`--credit-ceiling` limits one request. `--task <key> --task-credit-budget <n>` limits the total of all jobs under that key: credits on hold, plus credits spent, minus refunds.

1. Pass both on every command of the task, or export `PINEPIX_TASK` and `PINEPIX_TASK_CREDIT_BUDGET`. A command without the budget is not limited by it, but its cost still counts.
2. A job that would exceed the budget is rejected with `TASK_BUDGET_EXCEEDED` before any credits are held.
3. `TASK_BUDGET_UNSUPPORTED` (exit `1`) means the server did not confirm that it enforces budgets. Nothing was submitted.

## Multi-Profile Isolation

- List profiles: `pinepix auth list --output json`
- Switch active profile: `pinepix auth use <profile> --output json`
- One-off override: append `--profile <name>` to any command
- Inspect remote workspace & team role: `pinepix auth account --output json`, `pinepix space info --output json`
