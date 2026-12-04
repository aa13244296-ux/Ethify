$ErrorActionPreference = "Stop"

$RepoRoot = Split-Path -Parent $PSScriptRoot
$Version = "1.2.0"
$OutputDir = Join-Path $RepoRoot "dist\Splixo-$Version-windows-x64"
$LegacyOutputDir = Join-Path $RepoRoot "dist\Ethify-$Version-windows-x64"
$StageDir = Join-Path $RepoRoot "dist\win-stage"
$PortableStageDir = Join-Path $RepoRoot "dist\portable-stage"
$InstallerOutputDir = Join-Path $RepoRoot "dist\installers"
$OutputExe = Join-Path $OutputDir "Splixo.exe"
$OutputNativeHostExe = Join-Path $OutputDir "EthifyNativeHost.exe"
$ResourceOutput = Join-Path $RepoRoot "cmd\ethify-client\resource.syso"
$Icon = Join-Path $RepoRoot "assets\icon.ico"
$Manifest = Join-Path $RepoRoot "assets\Ethifi.manifest"
$WintunDll = Join-Path $RepoRoot "pkg\client\wintun_amd64.dll"
$Rsrc = Join-Path $env:USERPROFILE "go\bin\rsrc.exe"
$Iscc = Get-Command "ISCC.exe" -ErrorAction SilentlyContinue
if (-not $Iscc) {
    foreach ($candidate in @(
        (Join-Path $env:LOCALAPPDATA "Programs\Inno Setup 6\ISCC.exe"),
        (Join-Path ${env:ProgramFiles(x86)} "Inno Setup 6\ISCC.exe"),
        (Join-Path $env:ProgramFiles "Inno Setup 6\ISCC.exe")
    )) {
        if (Test-Path $candidate) {
            $Iscc = @{ Source = $candidate }
            break
        }
    }
}

if (-not (Test-Path $Rsrc)) {
    throw "Windows resource compiler not found. Run: go install github.com/akavel/rsrc@v0.10.2"
}
if (-not $Iscc) {
    throw "Inno Setup 6 compiler not found. Install Inno Setup 6 to build the Windows installer."
}
if (-not (Test-Path $Icon)) {
    throw "Application icon not found: $Icon"
}
foreach ($directory in @($LegacyOutputDir, $OutputDir)) {
    if (-not (Test-Path $directory)) {
        continue
    }
    $runningProcesses = Get-CimInstance Win32_Process | Where-Object {
        ($_.ExecutablePath -and $_.ExecutablePath.StartsWith($directory, [StringComparison]::OrdinalIgnoreCase)) -or
        ($_.CommandLine -and $_.CommandLine.IndexOf($directory, [StringComparison]::OrdinalIgnoreCase) -ge 0)
    }
    if ($runningProcesses) {
        throw "Close the app process before replacing its build folder: $directory"
    }
    if ($directory -eq $LegacyOutputDir) {
        Remove-Item -LiteralPath $directory -Recurse -Force
    }
}
& $Rsrc "-arch" "amd64" "-ico" $Icon "-manifest" $Manifest "-o" $ResourceOutput
if ($LASTEXITCODE -ne 0) {
    throw "Failed to compile Windows resources."
}

Push-Location $RepoRoot
try {
    Remove-Item -LiteralPath $OutputDir -Recurse -Force -ErrorAction SilentlyContinue
    New-Item -ItemType Directory -Path $OutputDir -Force | Out-Null
    $env:GOOS = "windows"
    $env:GOARCH = "amd64"
    $env:CGO_ENABLED = "0"
    go build -tags production -trimpath "-ldflags=-s -w -H=windowsgui -X main.version=$Version" -o $OutputExe ./cmd/ethify-client
    if ($LASTEXITCODE -ne 0) {
        throw "Splixo build failed."
    }
    go build -tags production -trimpath "-ldflags=-s -w -X main.version=$Version" -o $OutputNativeHostExe ./cmd/ethify-client
    if ($LASTEXITCODE -ne 0) {
        throw "Splixo Native Messaging host build failed."
    }

    Copy-Item (Join-Path $RepoRoot "README.md") (Join-Path $OutputDir "README.txt") -Force
    Copy-Item (Join-Path $RepoRoot "LICENSE") $OutputDir -Force
    Copy-Item $Icon $OutputDir -Force
    Copy-Item $WintunDll (Join-Path $OutputDir "wintun.dll") -Force
    Copy-Item (Join-Path $RepoRoot "configs") $OutputDir -Recurse -Force
    $ExtensionOutput = Join-Path $OutputDir "browser-extension"
    if (Test-Path $ExtensionOutput) {
        Remove-Item $ExtensionOutput -Recurse -Force
    }
    New-Item -ItemType Directory -Path $ExtensionOutput -Force | Out-Null
    Copy-Item (Join-Path $RepoRoot "browser-extension\*") $ExtensionOutput -Recurse -Force
    if (Test-Path $PortableStageDir) {
        Remove-Item $PortableStageDir -Recurse -Force
    }
    $PortableRoot = Join-Path $PortableStageDir "Splixo-$Version-windows-x64"
    New-Item -ItemType Directory -Path $PortableRoot -Force | Out-Null
    foreach ($name in @("Splixo.exe", "EthifyNativeHost.exe", "README.txt", "LICENSE", "icon.ico", "wintun.dll", "configs", "browser-extension")) {
        Copy-Item (Join-Path $OutputDir $name) $PortableRoot -Recurse -Force
    }

    $Zip = Join-Path $RepoRoot "dist\Splixo-$Version-windows-x64.zip"
    if (Test-Path $Zip) {
        Remove-Item $Zip -Force
    }
    Compress-Archive -Path $PortableRoot -DestinationPath $Zip -Force
    $Hash = (Get-FileHash $Zip -Algorithm SHA256).Hash
    Set-Content -Path "$Zip.sha256" -Value "$Hash  $(Split-Path -Leaf $Zip)" -Encoding ascii

    if (Test-Path $StageDir) {
        Remove-Item $StageDir -Recurse -Force
    }
    New-Item -ItemType Directory -Path $StageDir -Force | Out-Null
    Copy-Item (Join-Path $PortableRoot "*") $StageDir -Recurse -Force
    New-Item -ItemType Directory -Path $InstallerOutputDir -Force | Out-Null
    & $Iscc.Source "/DAppVersion=$Version" (Join-Path $RepoRoot "installer\Ethify.iss")
    if ($LASTEXITCODE -ne 0) {
        throw "Inno Setup installer build failed."
    }
    $Installer = Join-Path $InstallerOutputDir "Splixo-$Version-windows-x64-setup.exe"
}
finally {
    Remove-Item Env:\GOOS -ErrorAction SilentlyContinue
    Remove-Item Env:\GOARCH -ErrorAction SilentlyContinue
    Remove-Item Env:\CGO_ENABLED -ErrorAction SilentlyContinue
    Pop-Location
}

Write-Host "Built: $OutputExe"
Write-Host "Package: $Zip"
Write-Host "Installer: $Installer"
Write-Host "SHA256: $Hash"
Remove-Item -LiteralPath $StageDir -Recurse -Force -ErrorAction SilentlyContinue
Remove-Item -LiteralPath $PortableStageDir -Recurse -Force -ErrorAction SilentlyContinue
Remove-Item -LiteralPath $OutputDir -Recurse -Force -ErrorAction SilentlyContinue
