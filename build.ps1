<#
.SYNOPSIS
    Builds sshfs-win.exe and sshfs.exe and, when WiX 3 is available, the MSI.

.DESCRIPTION
    Executables go to .build\x64-go\root\bin, WiX intermediates to
    .build\x64-go\wix, and the MSI is copied to
    .build\x64\dist\sshfs-win-<version>-x64.msi.
    The version is 4.0.<yy><ddd> (two-digit year, day of the year).

    WiX is looked up in this order: -WixDir, the WIX environment variable,
    candle.exe on the PATH. Without WiX the MSI step is skipped.

.PARAMETER WixDir
    WiX 3 directory (the one containing bin\candle.exe, or bin itself).

.PARAMETER Go
    Path of go.exe. Default: go on the PATH, then the standard Go install
    location under Program Files.

.PARAMETER NoMsi
    Build the executables only.
#>
[CmdletBinding()]
param(
    [string]$WixDir,
    [string]$Go,
    [switch]$NoMsi
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$PrjDir = $PSScriptRoot
$ProductName = 'SSHFS-Win'
$CompanyName = 'Navimatics LLC'
$Description = 'SSHFS for Windows'
$ProductVersion = '2026 Alpha'
$ProductStage = 'Beta'
$Arch = 'x64'

$now = Get-Date
$Version = '4.0.{0}{1:D3}' -f $now.ToString('yy'), $now.DayOfYear

$BldDir = Join-Path $PrjDir ".build\$Arch-go"
$RootDir = Join-Path $BldDir 'root'
$WixOut = Join-Path $BldDir 'wix'
$DistDir = Join-Path $PrjDir ".build\$Arch\dist"

function Invoke-Tool {
    param([string]$Exe, [string[]]$Arguments)
    & $Exe @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "$Exe failed with exit code $LASTEXITCODE"
    }
}

function Find-Go {
    if ($Go) { return $Go }
    $cmd = Get-Command go.exe -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }
    $std = Join-Path $env:ProgramFiles 'Go\bin\go.exe'
    if (Test-Path $std) { return $std }
    throw 'go.exe not found; pass -Go <path to go.exe>'
}

function Find-WixBin {
    $candidates = @()
    if ($WixDir) { $candidates += $WixDir }
    if ($env:WIX) { $candidates += $env:WIX }
    foreach ($dir in $candidates) {
        foreach ($d in @((Join-Path $dir 'bin'), $dir)) {
            if (Test-Path (Join-Path $d 'candle.exe')) { return $d }
        }
    }
    $cmd = Get-Command candle.exe -ErrorAction SilentlyContinue
    if ($cmd) { return (Split-Path $cmd.Source) }
    return $null
}

# --- executables ---------------------------------------------------------

$goExe = Find-Go
Write-Host "go: $goExe"
Write-Host "version: $Version"

if (Test-Path $RootDir) { Remove-Item -Recurse -Force $RootDir }
New-Item -ItemType Directory -Force (Join-Path $RootDir 'bin') | Out-Null

$env:CGO_ENABLED = '0'
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'
$ldflags = "-s -w -X github.com/winfsp/sshfs-win/internal/app.Version=$Version"

Push-Location $PrjDir
try {
    foreach ($name in @('sshfs-win', 'sshfs')) {
        $out = Join-Path $RootDir "bin\$name.exe"
        Invoke-Tool $goExe @('build', '-trimpath', '-ldflags', $ldflags, '-o', $out, "./cmd/$name")
        Write-Host "built $out"
    }
}
finally {
    Pop-Location
}

if ($NoMsi) { return }

# --- MSI -----------------------------------------------------------------

$wixBin = Find-WixBin
if (-not $wixBin) {
    Write-Warning 'WiX 3 (candle.exe) not found via -WixDir, $env:WIX or PATH; skipping the MSI.'
    return
}
Write-Host "wix: $wixBin"
$candle = Join-Path $wixBin 'candle.exe'
$heat = Join-Path $wixBin 'heat.exe'
$light = Join-Path $wixBin 'light.exe'

if (Test-Path $WixOut) { Remove-Item -Recurse -Force $WixOut }
New-Item -ItemType Directory -Force $WixOut | Out-Null

$defines = @(
    "-dMyProductName=$ProductName",
    "-dMyCompanyName=$CompanyName",
    "-dMyDescription=$Description",
    "-dMyProductVersion=$ProductVersion",
    "-dMyProductStage=$ProductStage",
    "-dMyVersion=$Version",
    "-dMyArch=$Arch"
)
$msiName = "sshfs-win-$Version-$Arch.msi"

Push-Location $PrjDir
try {
    Invoke-Tool $candle (@('-nologo', '-arch', $Arch, '-pedantic') + $defines +
        @('-o', (Join-Path $WixOut 'sshfs-win.wixobj'), (Join-Path $PrjDir 'sshfs-win.wxs')))
    Invoke-Tool $heat @('dir', $RootDir, '-nologo', '-dr', 'INSTALLDIR', '-cg', 'C.Main',
        '-srd', '-ke', '-sreg', '-gg', '-sfrag', '-o', (Join-Path $WixOut 'root.wxs'))
    Invoke-Tool $candle (@('-nologo', '-arch', $Arch, '-pedantic') + $defines +
        @('-o', (Join-Path $WixOut 'root.wixobj'), (Join-Path $WixOut 'root.wxs')))
    Invoke-Tool $light @('-nologo', '-o', (Join-Path $WixOut $msiName), '-ext', 'WixUIExtension',
        '-b', $RootDir, (Join-Path $WixOut 'root.wixobj'), (Join-Path $WixOut 'sshfs-win.wixobj'))
}
finally {
    Pop-Location
}

New-Item -ItemType Directory -Force $DistDir | Out-Null
Copy-Item -Force (Join-Path $WixOut $msiName) (Join-Path $DistDir $msiName)
Write-Host "MSI: $(Join-Path $DistDir $msiName)"
