[CmdletBinding()]
param(
    [string]$Version = "latest",
    [ValidateSet("cdn", "github")]
    [string]$Source = "cdn",
    [string]$CdnBaseUrl = "https://statics.pinepixai.com/cli",
    [string]$Repo = "pinepix-ai/pinepix-cli",
    [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "Programs\pinepix\bin"),
    [string]$BaseUrl = "",
    [switch]$NoSkills
)

$ErrorActionPreference = "Stop"

if ($PSBoundParameters.ContainsKey("Repo") -and -not $PSBoundParameters.ContainsKey("Source")) {
    $Source = "github"
}

function Resolve-Arch {
    $arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
    switch ($arch) {
        "x64"   { return "amd64" }
        "arm64" { return "arm64" }
        default { throw "Unsupported Windows architecture: $arch" }
    }
}

function Resolve-VersionTag {
    param([string]$Requested, [string]$DownloadSource, [string]$CdnBase, [string]$Repository)
    if ($Requested -ne "latest") {
        return $Requested
    }
    if ($DownloadSource -eq "github") {
        $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repository/releases/latest" -TimeoutSec 30
        if (-not $release.tag_name) {
            throw "Unable to resolve latest release tag from $Repository"
        }
        return $release.tag_name
    }
    $latestUrl = "$($CdnBase.TrimEnd('/'))/latest.txt"
    $tag = (Invoke-RestMethod -Uri $latestUrl -TimeoutSec 30).ToString().Trim()
    if ([string]::IsNullOrWhiteSpace($tag)) {
        throw "Unable to resolve latest release tag from $latestUrl"
    }
    return $tag
}

$arch = Resolve-Arch
$tag = Resolve-VersionTag -Requested $Version -DownloadSource $Source -CdnBase $CdnBaseUrl -Repository $Repo
if (-not $tag.StartsWith("v")) {
    $tag = "v$tag"
}
if ($tag -notmatch '^v\d+\.\d+\.\d+([+-][A-Za-z0-9._-]+)?$') {
    throw "Invalid release tag: '$tag' (expected vX.Y.Z)"
}
$cleanVer = $tag.TrimStart("v")

if ([string]::IsNullOrWhiteSpace($BaseUrl)) {
    if ($Source -eq "github") {
        $BaseUrl = "https://github.com/$Repo/releases/download/$tag"
    } else {
        $BaseUrl = "$($CdnBaseUrl.TrimEnd('/'))/releases/$tag"
    }
}
$BaseUrl = $BaseUrl.TrimEnd('/')

$archiveName = "pinepix_${cleanVer}_windows_${arch}.zip"
$archiveUrl = "$BaseUrl/$archiveName"
$checksumsUrl = "$BaseUrl/checksums.txt"

$workDir = Join-Path ([System.IO.Path]::GetTempPath()) ("pinepix-install-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $workDir | Out-Null
$stagedPath = $null

try {
    $archivePath = Join-Path $workDir $archiveName
    $checksumsPath = Join-Path $workDir "checksums.txt"

    Write-Host "Downloading $archiveName ($arch, source=$Source)..."
    Invoke-WebRequest -Uri $archiveUrl -OutFile $archivePath -TimeoutSec 120
    Invoke-WebRequest -Uri $checksumsUrl -OutFile $checksumsPath -TimeoutSec 30

    $expectedLine = Get-Content $checksumsPath | Where-Object { $_ -match ("\s\*?" + [regex]::Escape($archiveName) + "$") } | Select-Object -First 1
    if (-not $expectedLine) {
        throw "Missing SHA-256 entry for $archiveName in checksums.txt"
    }
    $expectedSha = ($expectedLine -split '\s+')[0].ToLowerInvariant()
    $actualSha = (Get-FileHash -Path $archivePath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actualSha -ne $expectedSha) {
        throw "SHA-256 mismatch for $archiveName (expected $expectedSha, got $actualSha)"
    }
    Write-Host "Verified SHA-256 checksum ($actualSha)."

    $extractDir = Join-Path $workDir "extract"
    Expand-Archive -Path $archivePath -DestinationPath $extractDir -Force

    $binSrc = Join-Path $extractDir "pinepix.exe"
    if (-not (Test-Path $binSrc)) {
        throw "Archive did not contain pinepix.exe"
    }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $binDst = Join-Path $InstallDir "pinepix.exe"

    # Best-effort sweep of stale backups left behind by earlier in-use upgrades.
    Get-ChildItem -Path $InstallDir -Filter "pinepix.exe.old*" -ErrorAction SilentlyContinue | ForEach-Object {
        Remove-Item -Path $_.FullName -Force -ErrorAction SilentlyContinue
    }

    # Stage inside InstallDir with an .exe suffix so smoke verification runs before touching the live binary.
    $stagedPath = Join-Path $InstallDir (".pinepix-install-" + [System.Guid]::NewGuid().ToString("N") + ".exe")
    Copy-Item -Path $binSrc -Destination $stagedPath -Force

    $prevNoUpdateCheck = $env:PINEPIX_NO_UPDATE_CHECK
    try {
        $env:PINEPIX_NO_UPDATE_CHECK = "1"
        & $stagedPath version --output json | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "Staged pinepix.exe failed smoke check with exit code $LASTEXITCODE"
        }
    } finally {
        if ($null -eq $prevNoUpdateCheck) {
            Remove-Item Env:PINEPIX_NO_UPDATE_CHECK -ErrorAction SilentlyContinue
        } else {
            $env:PINEPIX_NO_UPDATE_CHECK = $prevNoUpdateCheck
        }
    }

    # Windows permits renaming a running .exe aside even when overwriting it directly is locked.
    $oldPath = $null
    if (Test-Path $binDst) {
        $oldPath = Join-Path $InstallDir ("pinepix.exe.old." + $PID + "." + [System.Guid]::NewGuid().ToString("N").Substring(0, 8))
        Move-Item -Path $binDst -Destination $oldPath -Force
    }
    try {
        Move-Item -Path $stagedPath -Destination $binDst -Force
        $stagedPath = $null
    } catch {
        if ($oldPath -and (Test-Path $oldPath) -and -not (Test-Path $binDst)) {
            Move-Item -Path $oldPath -Destination $binDst -Force -ErrorAction SilentlyContinue
        }
        throw
    }
    if ($oldPath -and (Test-Path $oldPath)) {
        Remove-Item -Path $oldPath -Force -ErrorAction SilentlyContinue
    }

    if (-not $NoSkills) {
        $skillsRoot = Join-Path $extractDir "skills"
        if (Test-Path $skillsRoot) {
            $skillDirs = Get-ChildItem -Path $skillsRoot -Directory | Where-Object { Test-Path (Join-Path $_.FullName "SKILL.md") }
            foreach ($skillDir in $skillDirs) {
                $skillName = $skillDir.Name
                $targets = @(
                    (Join-Path $env:USERPROFILE ".agents\skills\$skillName")
                )
                foreach ($hostDir in @(".codex", ".claude", ".workbuddy", ".cursor", ".trae", ".codeium\windsurf", ".copilot", ".config\opencode", ".gemini")) {
                    $base = Join-Path $env:USERPROFILE $hostDir
                    if (Test-Path $base) {
                        $targets += (Join-Path $base "skills\$skillName")
                    }
                }
                foreach ($dst in $targets) {
                    $parent = Split-Path -Parent $dst
                    New-Item -ItemType Directory -Path $parent -Force | Out-Null
                    $tmpSkill = Join-Path $parent (".pinepix-skill-" + [System.Guid]::NewGuid().ToString("N"))
                    $bakSkill = $null
                    Copy-Item -Path $skillDir.FullName -Destination $tmpSkill -Recurse -Force
                    try {
                        if (Test-Path $dst) {
                            $bakSkill = Join-Path $parent (".pinepix-skill-bak-" + $PID + "-" + [System.Guid]::NewGuid().ToString("N").Substring(0, 8))
                            Move-Item -Path $dst -Destination $bakSkill -Force
                        }
                        Move-Item -Path $tmpSkill -Destination $dst -Force
                        $tmpSkill = $null
                        if ($bakSkill -and (Test-Path $bakSkill)) {
                            Remove-Item -Path $bakSkill -Recurse -Force -ErrorAction SilentlyContinue
                        }
                    } catch {
                        if ($bakSkill -and (Test-Path $bakSkill) -and -not (Test-Path $dst)) {
                            Move-Item -Path $bakSkill -Destination $dst -Force -ErrorAction SilentlyContinue
                        }
                        if ($tmpSkill -and (Test-Path $tmpSkill)) {
                            Remove-Item -Path $tmpSkill -Recurse -Force -ErrorAction SilentlyContinue
                        }
                        throw
                    }
                }
            }
            Write-Host "Installed Pine Pix skills into detected agent skill directories."
        }
    }

    $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
    if ($userPath -notlike "*$InstallDir*") {
        Write-Host "Add $InstallDir to your User PATH to run 'pinepix' from any shell."
    }
    Write-Host "Installed pinepix $tag to $binDst"
    if (-not (Get-Command ffmpeg -ErrorAction SilentlyContinue) -or -not (Get-Command ffprobe -ErrorAction SilentlyContinue)) {
        Write-Host "Optional: install ffmpeg (e.g. 'winget install Gyan.FFmpeg') for local multi-shot tail-frame extraction and loudness-normalized video concat."
    }
} finally {
    if ($stagedPath -and (Test-Path $stagedPath)) {
        Remove-Item -Path $stagedPath -Force -ErrorAction SilentlyContinue
    }
    if (Test-Path $workDir) {
        Remove-Item -Path $workDir -Recurse -Force
    }
}
