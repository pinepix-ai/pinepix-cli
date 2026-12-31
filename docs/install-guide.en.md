# Pine Pix CLI Installation Guide

These steps are written for AI Agents. Step 2 requires the user to confirm authorization in their browser.

## Prerequisites

`pinepix` ships as a zero-dependency static Go binary (no Node.js or Python runtime required):

- **macOS / Linux**: `curl` + `bash`
- **Windows**: PowerShell

## Step 1: Install CLI & Official Agent Skills

First check whether `pinepix` is already installed (`pinepix version --check`). If an older version is installed, ask the user for confirmation and run `pinepix upgrade --yes --output json` to verify SHA-256, upgrade the binary, and refresh official skills; if missing (or an older build lacks `pinepix upgrade`), run the installer for the current OS (it installs the `pinepix` binary and automatically links the official Pine Pix Agent Skills):

### macOS / Linux

```shell
curl -fsSL https://www.pinepixai.com/cli/install.sh | bash
```

> Installed to `~/.local/bin/pinepix` by default. If not on `PATH` yet, run `export PATH="$HOME/.local/bin:$PATH"` in the current session.

### Windows (PowerShell)

```powershell
irm https://www.pinepixai.com/cli/install.ps1 | iex
```

> Installed to `%LOCALAPPDATA%\Programs\pinepix\bin\pinepix.exe` by default. Add it to `PATH` for the current session if needed.

## Step 2: Sign In

Check current authentication status:

```shell
pinepix auth status --output json
```

If not signed in (or exit code `11`), start OAuth Device Flow, send the returned **verification URL** and **user code** to the user, and wait for browser approval:

```shell
pinepix auth login --output json
```

Then wait for approval using the returned `deviceCode`:

```shell
pinepix auth wait --device-code <deviceCode> --timeout 5m --output json
```

> For headless or CI environments where the user supplies an API key, use the `PINEPIX_API_KEY` environment variable or pipe the key via stdin into `pinepix auth set-key`. Never write credentials into workspace files or logs.

## Step 3: Verify

Once authorized, confirm the signed-in account and credit balance:

```shell
pinepix auth account --output json
pinepix credits summary --output json
```

Report readiness to the user and remind them: **restart your AI Agent to load the installed Pine Pix Skills and start creating.**

## References

- Setup page: https://www.pinepixai.com/cli
- Source repository: https://github.com/pinepix-ai/pinepix-cli
- Changelog / Releases: https://github.com/pinepix-ai/pinepix-cli/releases
- Command discovery: run `pinepix briefing --output json` or `pinepix schema <subcmd> --output json`
