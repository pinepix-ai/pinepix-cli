[CmdletBinding()]
param(
    [string]$Version = "latest",
    [string]$Repo = "pinepix-ai/pinepix-cli",
    [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "Programs\pinepix\bin"),
    [string]$BaseUrl = "",
    [switch]$NoSkills
)

$ErrorActionPreference = "Stop"

function Resolve-Arch {
    $arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
    switch ($arch) {
        "x64"   { return "amd64" }
        "arm64" { return "arm64" }
        default { throw "Unsupported Windows architecture: $arch" }
    }
}

function Resolve-VersionTag {
    param([string]$Requested, [string]$Repository)
    if ($Requested -ne "latest") {
        return $Requested
    }
    $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repository/releases/latest"
    if (-not $release.tag_name) {
        throw "Unable to resolve latest release tag from $Repository"
    }
    return $release.tag_name
}

$arch = Resolve-Arch
$tag = Resolve-VersionTag -Requested $Version -Repository $Repo
$cleanVer = $tag.TrimStart("v")

if ([string]::IsNullOrWhiteSpace($BaseUrl)) {
    $BaseUrl = "https://github.com/$Repo/releases/download/$tag"
}

$archiveName = "pinepix_${cleanVer}_windows_${arch}.zip"
$archiveUrl = "$BaseUrl/$archiveName"
$checksumsUrl = "$BaseUrl/checksums.txt"

$workDir = Join-Path ([System.IO.Path]::GetTempPath()) ("pinepix-install-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $workDir | Out-Null

try {
    $archivePath = Join-Path $workDir $archiveName
    $checksumsPath = Join-Path $workDir "checksums.txt"

    Write-Host "Downloading $archiveName..."
    Invoke-WebRequest -Uri $archiveUrl -OutFile $archivePath
    Invoke-WebRequest -Uri $checksumsUrl -OutFile $checksumsPath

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
    $backupPath = Join-Path $workDir "pinepix.exe.bak"
    if (Test-Path $binDst) {
        Copy-Item -Path $binDst -Destination $backupPath -Force
    }

    try {
        Copy-Item -Path $binSrc -Destination $binDst -Force
        & $binDst version --output json | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "Installed pinepix.exe failed smoke check with exit code $LASTEXITCODE"
        }
    } catch {
        if (Test-Path $backupPath) {
            Copy-Item -Path $backupPath -Destination $binDst -Force
        }
        throw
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
                foreach ($hostDir in @(".codex", ".claude", ".workbuddy", ".cursor", ".gemini")) {
                    $base = Join-Path $env:USERPROFILE $hostDir
                    if (Test-Path $base) {
                        $targets += (Join-Path $base "skills\$skillName")
                    }
                }
                foreach ($dst in $targets) {
                    $parent = Split-Path -Parent $dst
                    New-Item -ItemType Directory -Path $parent -Force | Out-Null
                    if (Test-Path $dst) {
                        Remove-Item -Path $dst -Recurse -Force
                    }
                    Copy-Item -Path $skillDir.FullName -Destination $dst -Recurse -Force
                }
            }
            Write-Host "Installed PinePix skills into detected agent skill directories."
        }
    }

    $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
    if ($userPath -notlike "*$InstallDir*") {
        Write-Host "Add $InstallDir to your User PATH to run 'pinepix' from any shell."
    }
    Write-Host "Installed pinepix $tag to $binDst"
} finally {
    if (Test-Path $workDir) {
        Remove-Item -Path $workDir -Recurse -Force
    }
}
