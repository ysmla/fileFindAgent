param([switch]$Installer, [switch]$InstallDependencies, [string]$MakeNSIS)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$out = Join-Path $PSScriptRoot 'bin'
$resource = Join-Path $root 'cmd/filefindagent/app_windows_amd64.syso'

function Assert-NativeSuccess([string]$stage) {
    if ($LASTEXITCODE -ne 0) { throw "$stage failed (exit $LASTEXITCODE)" }
}

Push-Location $root
try {
    if ((go env GOOS) -ne 'windows' -or (go env GOARCH) -ne 'amd64') {
        throw 'Windows amd64 Go environment required'
    }
    if ($InstallDependencies -or !(Test-Path -LiteralPath 'frontend/node_modules')) {
        npm.cmd --prefix frontend ci
        Assert-NativeSuccess 'npm ci'
    }
    npm.cmd --prefix frontend run build
    Assert-NativeSuccess 'Frontend build'
    if (!(Test-Path -LiteralPath 'frontend/dist/index.html')) { throw 'Missing frontend index' }
    New-Item -ItemType Directory -Path $out -Force | Out-Null
    windres.exe --target=pe-x86-64 -I build -i build/app.rc -o $resource -O coff
    Assert-NativeSuccess 'Windows resources'
    go build -trimpath -tags production -ldflags '-s -w -H windowsgui' -o "$out/FileFindAgent.exe" ./cmd/filefindagent
    Assert-NativeSuccess 'Desktop application'
    Get-Item -LiteralPath "$out/FileFindAgent.exe" | Select-Object FullName, Length
    if ($Installer) {
        if (!$MakeNSIS) {
            $portable = Join-Path $out 'tools/nsis/Bin/makensis.exe'
            if (Test-Path -LiteralPath $portable) { $MakeNSIS = $portable }
            else { $MakeNSIS = (Get-Command makensis.exe -ErrorAction Stop).Source }
        }
        & $MakeNSIS '/V2' '/INPUTCHARSET' 'UTF8' 'build/installer.nsi'
        Assert-NativeSuccess 'Installer'
        Get-Item -LiteralPath "$out/FileFindAgent-Setup.exe" | Select-Object FullName, Length
    }
} finally {
    Pop-Location
}
