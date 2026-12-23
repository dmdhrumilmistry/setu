# setu installer for Windows (PowerShell 5.1 or 7+).
#
#   irm https://raw.githubusercontent.com/dmdhrumilmistry/setu/main/install.ps1 | iex
#
# Downloads the latest release for this machine, checks it against the
# release's SHA256SUMS, makes sure it runs, installs it to
# %LOCALAPPDATA%\Programs\setu and adds that folder to your PATH. No
# administrator rights needed, and setu can update itself later. (setu checks
# release signatures on every update. Windows has no Ed25519 of its own, so
# this first download's signature is checked with OpenSSL 3 where there is one,
# such as the copy in Git for Windows; otherwise it relies on the checksum
# over https.)
#
# Settings (environment variables): SETU_VERSION (e.g. v0.1.0),
# SETU_INSTALL_DIR, SETU_BASE_URL (a release mirror with GitHub's layout),
# SETU_REQUIRE_SIGNATURE=1 (fail when there is no OpenSSL 3 to check the
# signature with), SETU_ALLOW_UNSIGNED=1 (install a release that has no
# signature file, from an unsigned mirror of your own).

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue' # Invoke-WebRequest is much faster without the progress bar
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

# The release signing key (internal/update.ReleaseKeys), as an Ed25519 SPKI.
$pubKey = 'MCowBQYDK2VwAyEA4n/cWcdrCUpMYyqHsyEICBUzL+PkN2qWplBXIQPMnMo='

# Runs a program and returns its output; its exit code is in $LASTEXITCODE.
# Windows PowerShell turns anything a program writes to stderr into an error,
# which would stop the script.
function Invoke-Tool($exe, [string[]]$arguments) {
    $ErrorActionPreference = 'Continue'
    & $exe @arguments 2>&1 | ForEach-Object { "$_" }
}

function Find-OpenSSL {
    $places = @((Get-Command openssl -CommandType Application -ErrorAction SilentlyContinue | ForEach-Object { $_.Source }))
    foreach ($root in @($env:ProgramFiles, ${env:ProgramFiles(x86)}, (Join-Path $env:LOCALAPPDATA 'Programs'))) {
        if ($root) { $places += (Join-Path $root 'Git\mingw64\bin\openssl.exe'), (Join-Path $root 'Git\usr\bin\openssl.exe') }
    }
    foreach ($p in $places) {
        if ($p -and (Test-Path $p) -and "$(Invoke-Tool $p @('version'))" -match '^OpenSSL [3-9]') { return $p }
    }
}

function Fail($msg) { Write-Host "setu install: $msg" -ForegroundColor Red; throw $msg }

$base = if ($env:SETU_BASE_URL) { $env:SETU_BASE_URL.TrimEnd('/') } else { 'https://github.com/dmdhrumilmistry/setu/releases' }
if (-not $base.StartsWith('https://')) { Fail 'SETU_BASE_URL must be an https:// URL' }

$cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
$arch = switch ($cpu) { 'AMD64' { 'amd64' } 'ARM64' { 'arm64' } default { Fail "no release for $cpu" } }

# The latest version, from <base>/latest: a redirect to .../tag/<version> on
# GitHub (not the REST API, which allows only 60 requests an hour per IP and
# fails behind shared addresses), or a text file holding it on a mirror.
function Get-LatestVersion {
    $req = [Net.HttpWebRequest]::Create("$base/latest")
    $req.AllowAutoRedirect = $false
    $req.UserAgent = 'setu-installer'
    $resp = $null
    try {
        try { $resp = $req.GetResponse() } catch [Net.WebException] { $resp = $_.Exception.Response }
        if (-not $resp) { Fail "cannot reach $base" }
        $code = [int]$resp.StatusCode
        if ($code -ge 300 -and $code -lt 400) { return ($resp.Headers['Location'] -split '/')[-1] }
        if ($code -eq 200) {
            $reader = New-Object IO.StreamReader($resp.GetResponseStream())
            try { return $reader.ReadToEnd().Trim() } finally { $reader.Dispose() }
        }
        Fail "checking for the latest release: HTTP $code from $base/latest"
    } finally {
        if ($resp) { $resp.Dispose() }
    }
}

$version = $env:SETU_VERSION
if (-not $version) { $version = Get-LatestVersion }
if ($version -notmatch '^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$') { Fail "could not find the latest release (got '$version')" }

$asset = "setu-$version-windows-$arch.exe"
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("setu-install-" + [Guid]::NewGuid())
New-Item -ItemType Directory $tmp | Out-Null
try {
    Write-Host "Downloading setu $version for windows/$arch..."
    $exe = Join-Path $tmp 'setu.exe'
    Invoke-WebRequest -UseBasicParsing "$base/download/$version/$asset" -OutFile $exe
    $sumsFile = Join-Path $tmp 'SHA256SUMS'
    Invoke-WebRequest -UseBasicParsing "$base/download/$version/SHA256SUMS" -OutFile $sumsFile

    # SHA256SUMS must be signed by the setu release key.
    $ossl = Find-OpenSSL
    if ($ossl) {
        $sigFile = Join-Path $tmp 'SHA256SUMS.sig'
        $haveSig = $true
        try { Invoke-WebRequest -UseBasicParsing "$base/download/$version/SHA256SUMS.sig" -OutFile $sigFile } catch { $haveSig = $false }
        if ($haveSig) {
            [IO.File]::WriteAllBytes((Join-Path $tmp 'key.der'), [Convert]::FromBase64String($pubKey))
            [IO.File]::WriteAllBytes((Join-Path $tmp 'sig.bin'), [Convert]::FromBase64String([IO.File]::ReadAllText($sigFile).Trim()))
            Invoke-Tool $ossl @('pkeyutl', '-verify', '-pubin', '-inkey', (Join-Path $tmp 'key.der'), '-keyform', 'DER', '-rawin',
                '-in', $sumsFile, '-sigfile', (Join-Path $tmp 'sig.bin')) | Out-Null
            if ($LASTEXITCODE -ne 0) { Fail 'the release signature does not verify: refusing to install' }
            Write-Host 'The release signature is valid.'
        } elseif ($env:SETU_ALLOW_UNSIGNED -eq '1') {
            Write-Host 'WARNING: this release has no signature; installing it because SETU_ALLOW_UNSIGNED=1 is set' -ForegroundColor Yellow
        } else {
            # Every release is signed. A missing signature is what a tampered
            # mirror or connection would show, so it must not turn the check off.
            Fail 'could not download the release signature (SHA256SUMS.sig); try again, or set SETU_ALLOW_UNSIGNED=1 if this mirror has none'
        }
    } elseif ($env:SETU_REQUIRE_SIGNATURE -eq '1') {
        Fail 'cannot check the release signature (needs OpenSSL 3, for example from Git for Windows)'
    } else {
        Write-Host 'note: signature not checked here (needs OpenSSL 3, for example from Git for Windows); the checksum is verified over https, and setu checks signatures on every update'
    }
    $sums = [IO.File]::ReadAllText($sumsFile)

    $want = $null
    foreach ($line in $sums -split "`n") {
        $f = $line.Trim() -split '\s+'
        if ($f.Count -eq 2 -and $f[1].TrimStart('*') -eq $asset) { $want = $f[0].ToLower() }
    }
    if (-not $want) { Fail "SHA256SUMS has no entry for $asset" }
    $got = (Get-FileHash -Algorithm SHA256 $exe).Hash.ToLower()
    if ($got -ne $want) { Fail "checksum mismatch for ${asset}: the download is corrupt or was tampered with" }

    $out = & $exe version 2>&1
    if ($LASTEXITCODE -ne 0 -or "$out" -notmatch [regex]::Escape($version)) { Fail 'the downloaded setu does not run on this machine' }

    $dir = if ($env:SETU_INSTALL_DIR) { $env:SETU_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\setu' }
    New-Item -ItemType Directory -Force $dir | Out-Null
    $dest = Join-Path $dir 'setu.exe'
    # A running setu.exe cannot be overwritten, but it can be renamed.
    if (Test-Path $dest) {
        Remove-Item -Force "$dest.old" -ErrorAction SilentlyContinue
        Move-Item -Force $dest "$dest.old"
    }
    Move-Item -Force $exe $dest
    Remove-Item -Force "$dest.old" -ErrorAction SilentlyContinue

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (-not (($userPath -split ';') -contains $dir)) {
        [Environment]::SetEnvironmentVariable('Path', ((@($userPath, $dir) | Where-Object { $_ }) -join ';'), 'User')
        Write-Host "Added $dir to your PATH (open a new terminal to use it)."
    }
    if (-not (($env:Path -split ';') -contains $dir)) { $env:Path = "$env:Path;$dir" }

    Write-Host ''
    Write-Host "Installed $(& $dest version) to $dest" -ForegroundColor Green
    Write-Host ''
    Write-Host 'Next:'
    Write-Host '  setu share -- claude              share Claude Code (or any command); scan the QR code with your phone'
    Write-Host '  setu service add claude -- claude always-on access from your phone'
    Write-Host '  setu doctor                       check your setup'
} finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
