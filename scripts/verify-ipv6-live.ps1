param(
    [string]$Executable = "",
    [int]$HttpPort = 18890
)

$ErrorActionPreference = "Stop"

$resultPath = Join-Path $env:TEMP "splixo-ipv6-live-result.json"
$errorPath = Join-Path $env:TEMP "splixo-ipv6-live-error.json"
Remove-Item -LiteralPath $resultPath -Force -ErrorAction SilentlyContinue
Remove-Item -LiteralPath $errorPath -Force -ErrorAction SilentlyContinue

$currentIdentity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($currentIdentity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    $arguments = @(
        "-NoProfile"
        "-ExecutionPolicy", "Bypass"
        "-File", "`"$PSCommandPath`""
        "-HttpPort", "$HttpPort"
    )
    if ($Executable) {
        $arguments += @("-Executable", "`"$Executable`"")
    }
    Start-Process -FilePath "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe" `
        -ArgumentList $arguments -Verb RunAs -Wait
    exit $LASTEXITCODE
}

if (-not $Executable) {
    $candidate = Join-Path (Split-Path -Parent $PSScriptRoot) "dist\Splixo-1.2.0-windows-x64\Splixo.exe"
    if (-not (Test-Path $candidate)) {
        throw "Executable not found. Pass -Executable C:\path\to\Splixo.exe"
    }
    $Executable = $candidate
}
if (-not (Test-Path $Executable)) {
    throw "Executable not found: $Executable"
}

$service = $null
$baseURL = "http://127.0.0.1:$HttpPort"
$headers = @{ "X-Splixo-Request" = "1" }

function Invoke-SplixoRouter([bool]$Enabled) {
    return Invoke-RestMethod -Method Post -Uri "$baseURL/api/local-router" `
        -Headers $headers -ContentType "application/json" `
        -Body (ConvertTo-Json @{ enabled = $Enabled }) -TimeoutSec 30
}

function Test-IPv4Reachable {
    foreach ($url in @(
        "http://1.1.1.1/",
        "http://8.8.8.8/",
        "http://clients3.google.com/generate_204"
    )) {
        try {
            $response = Invoke-WebRequest -UseBasicParsing -Uri $url -TimeoutSec 10
            if ($response.StatusCode -ge 200 -and $response.StatusCode -lt 400) {
                return $true
            }
        } catch {}
    }
    foreach ($address in @("1.1.1.1", "8.8.8.8")) {
        if (Test-Connection -ComputerName $address -Count 1 -Quiet -ErrorAction SilentlyContinue) {
            return $true
        }
    }
    return $false
}

try {
    $ready = $false
    try {
        Invoke-RestMethod -Uri "$baseURL/api/status" -TimeoutSec 2 | Out-Null
        $ready = $true
    } catch {}

    $ownedService = -not $ready
    if ($ownedService) {
        & $Executable --cleanup-routes
        if ($LASTEXITCODE -ne 0) {
            throw "Initial --cleanup-routes failed with exit code $LASTEXITCODE"
        }

        $service = Start-Process -FilePath $Executable `
            -ArgumentList "--http", "$($baseURL.Replace('http://',''))", "--no-browser", "--service" `
            -PassThru -WindowStyle Hidden

        for ($attempt = 0; $attempt -lt 30; $attempt++) {
            try {
                Invoke-RestMethod -Uri "$baseURL/api/status" -TimeoutSec 2 | Out-Null
                $ready = $true
                break
            } catch {
                Start-Sleep -Milliseconds 200
            }
        }
    }
    if (-not $ready) {
        throw "Splixo service did not become ready on $baseURL"
    }

    $enabled = Invoke-SplixoRouter $true
    if (-not $enabled.active) {
        throw "Router API did not report active after enable"
    }

    $ipv6RouteOutput = route print -6 2>$null
    $ipv6Matches = @($ipv6RouteOutput | Select-String -Pattern "::/1|8000::/1")
    $ipv6Routes = @($ipv6Matches | ForEach-Object { $_.ToString() })
    $ipv6OnRoutes = $ipv6Routes.Count -ge 2

    $ipv4 = Test-IPv4Reachable

    $ipv6FailedFast = $false
    $ipv6Elapsed = [TimeSpan]::Zero
    $ipv6Watch = [Diagnostics.Stopwatch]::StartNew()
    try {
        Invoke-WebRequest -UseBasicParsing -Uri "http://[2606:4700:4700::1111]/" -TimeoutSec 3 | Out-Null
    } catch {
        $ipv6Elapsed = $ipv6Watch.Elapsed
        $ipv6FailedFast = $ipv6Elapsed.TotalSeconds -lt 3
    }
    $ipv6Watch.Stop()

    $disabled = Invoke-SplixoRouter $false
    if ($disabled.active) {
        throw "Router API still reported active after disable"
    }

    $remainingOutput = route print -6 2>$null
    $remainingMatches = @($remainingOutput | Select-String -Pattern "::/1|8000::/1")
    $remaining = @($remainingMatches | ForEach-Object { $_.ToString() })
    $staleRoutesRemoved = $remaining.Count -eq 0

    $cleanupExitCode = 0
    if ($ownedService) {
        & $Executable --cleanup-routes
        $cleanupExitCode = $LASTEXITCODE
        if ($cleanupExitCode -ne 0) {
            throw "Final --cleanup-routes failed with exit code $cleanupExitCode"
        }
    } else {
        $cleanupExitCode = $null
    }

    $result = [PSCustomObject]@{
        IPv6RoutesInstalled = $ipv6OnRoutes
        IPv4Works = $ipv4
        IPv6FailedFast = $ipv6FailedFast
        IPv6FailureSeconds = [math]::Round($ipv6Elapsed.TotalSeconds, 3)
        IPv6RoutesRemoved = $staleRoutesRemoved
        CleanupExitCode = $cleanupExitCode
    }
    $result | ConvertTo-Json -Depth 3 | Set-Content -Path $resultPath -Encoding ascii
    $result | ConvertTo-Json -Depth 3
}
catch {
    $errorPath = Join-Path $env:TEMP "splixo-ipv6-live-error.json"
    [PSCustomObject]@{
        Error = $_.Exception.Message
        Position = $_.InvocationInfo.PositionMessage
    } | ConvertTo-Json -Depth 3 | Set-Content -Path $errorPath -Encoding ascii
    throw
}
finally {
    if ($service -and -not $service.HasExited) {
        Stop-Process -Id $service.Id -Force -ErrorAction SilentlyContinue
    }
}
