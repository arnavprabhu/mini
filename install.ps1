# Install mini on Windows. Runs in Windows PowerShell 5.1 and in PowerShell 7.
# Environment: MINI_VERSION, MINI_INSTALL_DIR, MINI_DOWNLOAD_URL, MINI_NO_MODIFY_PATH,
#              MINI_FROM_SOURCE, MINI_REPO_URL.
#
# The whole body runs in one script block: when this file is piped to
# Invoke-Expression (irm ... | iex) nothing leaks into the caller's session and
# a failure throws instead of exiting, which would close an interactive window.
& {
    $ErrorActionPreference = 'Stop'

    function Fail([string]$Message) {
        throw "error: $Message"
    }

    $repo = 'arnavprabhu/mini'
    $repoUrl = 'https://github.com/arnavprabhu/mini.git'
    if ($env:MINI_REPO_URL) { $repoUrl = $env:MINI_REPO_URL }
    $downloadUrl = 'https://github.com/arnavprabhu/mini/releases'
    if ($env:MINI_DOWNLOAD_URL) { $downloadUrl = $env:MINI_DOWNLOAD_URL.TrimEnd('/') }
    $version = ''
    if ($env:MINI_VERSION) { $version = $env:MINI_VERSION }
    $noModifyPath = $env:MINI_NO_MODIFY_PATH -eq '1'
    $fromSource = $env:MINI_FROM_SOURCE -eq '1'

    $installDir = $env:MINI_INSTALL_DIR
    if (-not $installDir) { $installDir = Join-Path $env:LOCALAPPDATA 'Programs\mini' }
    $installDir = $installDir.TrimEnd('\')

    $rawArch = $env:PROCESSOR_ARCHITEW6432
    if (-not $rawArch) { $rawArch = $env:PROCESSOR_ARCHITECTURE }
    if (-not $rawArch) { Fail "PROCESSOR_ARCHITECTURE is not set" }
    switch ($rawArch.ToUpperInvariant()) {
        'AMD64' { $arch = 'amd64' }
        'ARM64' { $arch = 'arm64' }
        default { Fail "unsupported architecture: $rawArch" }
    }
    $asset = "mini-windows-$arch.exe"

    if ($version) { $base = "$downloadUrl/download/$version" } else { $base = "$downloadUrl/latest/download" }

    # TLS 1.2 is not the default in Windows PowerShell 5.1.
    try {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    } catch { }

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('mini-install-' + [guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    $staged = $null
    try {
        function FindBlood() {
            $cmd = Get-Command blood -ErrorAction SilentlyContinue
            if ($cmd) { return $cmd.Source }
            $defaultBin = Join-Path $env:LOCALAPPDATA 'Programs\Blood\bin\blood.exe'
            if (Test-Path $defaultBin) { return $defaultBin }
            return $null
        }

        function Fetch([string]$File) {
            $dest = Join-Path $tmp $File
            $url = "$base/$File"
            Remove-Item -Path $dest -Force -ErrorAction SilentlyContinue
            $ok = $false
            try {
                Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $dest
                $ok = $true
            } catch {
                Write-Host "download failed: $url"
            }
            if (-not $ok) {
                Remove-Item -Path $dest -Force -ErrorAction SilentlyContinue
                if (Get-Command gh -ErrorAction SilentlyContinue) {
                    if ($version) {
                        & gh release download $version --repo $repo --pattern $File --dir $tmp
                    } else {
                        & gh release download --repo $repo --pattern $File --dir $tmp
                    }
                    if ($LASTEXITCODE -eq 0 -and (Test-Path $dest)) { $ok = $true }
                }
            }
            if (-not $ok) {
                Fail "download failed: $url`nCheck your network connection and the URL, or build from source with Blood (`$env:MINI_FROM_SOURCE = '1')."
            }
        }

        if ($fromSource) {
            $bloodBin = FindBlood
            if (-not $bloodBin) {
                Fail "Blood compiler not found. Install Blood from https://github.com/anomalyco/blood and re-run with `$env:MINI_FROM_SOURCE = '1'."
            }
            if (-not (Get-Command git -ErrorAction SilentlyContinue)) {
                Fail "git is required when building from source (`$env:MINI_FROM_SOURCE = '1')."
            }
            $srcDir = Join-Path $tmp 'src'
            $bloodVer = & $bloodBin --version
            Write-Host "building mini from source with $bloodVer..."
            if ($version) {
                & git clone --depth 1 --branch $version $repoUrl $srcDir
            } else {
                & git clone --depth 1 $repoUrl $srcDir
            }
            if ($LASTEXITCODE -ne 0) { Fail 'git clone failed' }
            Push-Location $srcDir
            try {
                & $bloodBin pkg fetch
                if ($LASTEXITCODE -ne 0) {
                    & $bloodBin pkg update
                    if ($LASTEXITCODE -ne 0) { Fail 'blood pkg fetch/update failed' }
                }
                & $bloodBin build -o (Join-Path $tmp $asset)
                if ($LASTEXITCODE -ne 0) { Fail 'blood build failed' }
            } finally {
                Pop-Location
            }
        } else {
            Fetch $asset
            Fetch 'checksums.txt'

            $expected = $null
            foreach ($line in Get-Content -Path (Join-Path $tmp 'checksums.txt')) {
                $parts = $line.Trim() -split '\s+', 2
                if ($parts.Count -eq 2 -and $parts[1] -eq $asset) {
                    $expected = $parts[0].ToLowerInvariant()
                    break
                }
            }
            if (-not $expected) { Fail "checksums.txt has no line for $asset" }
            $actual = (Get-FileHash -Algorithm SHA256 -Path (Join-Path $tmp $asset)).Hash.ToLowerInvariant()
            if ($actual -ne $expected) { Fail "checksum mismatch for ${asset}: expected $expected, got $actual" }
        }

        # Install beside the old binary and rename over it, so a running mini is safe.
        New-Item -ItemType Directory -Force -Path $installDir | Out-Null
        $target = Join-Path $installDir 'mini.exe'
        $backup = Join-Path $installDir 'mini.exe.old'
        $staged = Join-Path $installDir ('mini.exe.new.' + [guid]::NewGuid().ToString('N'))
        Copy-Item -Path (Join-Path $tmp $asset) -Destination $staged -Force
        if (Test-Path $target) {
            Remove-Item -Path $target -Force -ErrorAction SilentlyContinue
            if (Test-Path $target) {
                # The old mini is running: a running exe can be renamed but not overwritten.
                if (Test-Path $backup) { Remove-Item -Path $backup -Force -ErrorAction SilentlyContinue }
                Move-Item -Path $target -Destination $backup -Force
            }
        }
        Move-Item -Path $staged -Destination $target -Force
        $staged = $null
        if (Test-Path $backup) { Remove-Item -Path $backup -Force -ErrorAction SilentlyContinue }

        # PATH: the user Path for new terminals, and this session's Path.
        $dir = $installDir.TrimEnd('\')
        $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        if (-not $userPath) { $userPath = '' }
        $inUserPath = @(($userPath -split ';') | Where-Object { $_ -and $_.TrimEnd('\') -ieq $dir }).Count -gt 0
        $inSessionPath = @(($env:Path -split ';') | Where-Object { $_ -and $_.TrimEnd('\') -ieq $dir }).Count -gt 0
        $changed = $false
        if (-not $noModifyPath) {
            if (-not $inUserPath) {
                if ($userPath.Trim()) {
                    $newPath = $userPath.TrimEnd(';') + ';' + $installDir
                } else {
                    $newPath = $installDir
                }
                [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
                $changed = $true
            }
            if (-not $inSessionPath) { $env:Path = "$installDir;$env:Path" }
        }

        $versionLine = & $target -version 2>$null
        if ($versionLine) { Write-Host $versionLine }
        Write-Host "installed to $target"
        if ($changed) {
            Write-Host "added $installDir to your user PATH"
            Write-Host "open a new terminal for PATH to take effect"
        } elseif (-not $inUserPath -and -not $inSessionPath) {
            if ($noModifyPath) {
                Write-Host "PATH was not modified (MINI_NO_MODIFY_PATH=1); add $installDir to PATH yourself"
            } else {
                Write-Host "add $installDir to PATH to run mini from any directory"
            }
        }
    } finally {
        if ($staged) { Remove-Item -Path $staged -Force -ErrorAction SilentlyContinue }
        Remove-Item -Path $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
}
