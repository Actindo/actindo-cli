# Installs the actindo CLI on Windows.
#
#   irm https://github.com/actindo/actindo-cli/releases/latest/download/install.ps1 | iex
#
# To pin a version, set ACTINDO_VERSION first:
#
#   $env:ACTINDO_VERSION = "1.4.0"; irm https://github.com/actindo/actindo-cli/releases/latest/download/install.ps1 | iex
#
# or run the saved script with parameters: .\install.ps1 -Version 1.4.0 [-NoModifyPath]
#
# Environment: ACTINDO_INSTALL_DIR (default %LOCALAPPDATA%\actindo\bin),
# ACTINDO_RELEASES_URL (default the GitHub Releases of actindo/actindo-cli).
#
# The archive is checked against the release's SHA-256 checksums before it is
# installed. No administrator rights are needed.
param(
    [string]$Version = $env:ACTINDO_VERSION,
    [switch]$NoModifyPath
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

function Fail([string]$Message) {
    throw "actindo install: $Message"
}

$releases = $env:ACTINDO_RELEASES_URL
if (-not $releases) { $releases = 'https://github.com/actindo/actindo-cli/releases' }
$installDir = $env:ACTINDO_INSTALL_DIR
if (-not $installDir) { $installDir = Join-Path $env:LOCALAPPDATA 'actindo\bin' }

$cpu = $env:PROCESSOR_ARCHITEW6432
if (-not $cpu) { $cpu = $env:PROCESSOR_ARCHITECTURE }
switch ($cpu) {
    'AMD64' { $arch = 'amd64' }
    'ARM64' { $arch = 'arm64' }
    default { Fail "unsupported architecture $cpu" }
}

if ($Version) {
    $Version = $Version.TrimStart('v')
    if ($Version -notmatch '^[0-9A-Za-z.+-]+$') { Fail "invalid version $Version" }
    $base = "$releases/download/v$Version"
} else {
    $base = "$releases/latest/download"
}
$asset = "actindo_windows_$arch.zip"

$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("actindo-" + [System.Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    Write-Host "Downloading $asset ..."
    Invoke-WebRequest -UseBasicParsing -Uri "$base/$asset" -OutFile (Join-Path $tmp $asset)
    Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt" -OutFile (Join-Path $tmp 'checksums.txt')

    $expected = $null
    foreach ($line in Get-Content (Join-Path $tmp 'checksums.txt')) {
        $fields = $line -split '\s+'
        if ($fields.Count -ge 2 -and $fields[1].TrimStart('*') -eq $asset) { $expected = $fields[0].ToLowerInvariant() }
    }
    if (-not $expected) { Fail "checksums.txt lists no $asset" }
    $actual = (Get-FileHash -Algorithm SHA256 -Path (Join-Path $tmp $asset)).Hash.ToLowerInvariant()
    if ($actual -ne $expected) { Fail "checksum mismatch for ${asset}: expected $expected, got $actual" }

    Expand-Archive -Path (Join-Path $tmp $asset) -DestinationPath (Join-Path $tmp 'x') -Force
    New-Item -ItemType Directory -Force -Path $installDir | Out-Null
    $target = Join-Path $installDir 'actindo.exe'
    if (Test-Path $target) {
        # A running actindo.exe cannot be overwritten, but it can be renamed.
        Move-Item -Force $target "$target.old"
    }
    Copy-Item -Force (Join-Path $tmp 'x\actindo.exe') $target
    Remove-Item -Force "$target.old" -ErrorAction SilentlyContinue
} finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}

Write-Host "Installed actindo to $target (checksum verified)."

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$entries = @()
if ($userPath) { $entries = $userPath -split ';' | Where-Object { $_ } }
if ($entries -contains $installDir) { return }
if ($NoModifyPath) {
    Write-Host "$installDir is not on your PATH. Add it with:"
    Write-Host "  [Environment]::SetEnvironmentVariable('Path', `"$installDir;`" + [Environment]::GetEnvironmentVariable('Path', 'User'), 'User')"
    return
}
[Environment]::SetEnvironmentVariable('Path', (@($installDir) + $entries) -join ';', 'User')
$env:Path = "$installDir;$env:Path"
Write-Host "Added $installDir to your user PATH. Open a new terminal to use it everywhere."
