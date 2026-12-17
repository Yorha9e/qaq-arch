param(
    [string]$Config = "deploy/config.example.toml"
)

$ErrorActionPreference = "Stop"
$Root = Split-Path -Parent $PSScriptRoot
$Versions = @{}
Get-Content (Join-Path $PSScriptRoot "tools.versions.env") | ForEach-Object {
    if ($_ -match '^([A-Z0-9_]+)=(.+)$') {
        $Versions[$matches[1]] = $matches[2].Trim()
    }
}

Push-Location $Root
$Processes = @()
try {
    $Go = Get-Command go -ErrorAction Stop
    $GoVersionText = (& $Go.Source version | Out-String).Trim()
    if ($GoVersionText -notmatch "(?:^|\s)go$([regex]::Escape($Versions.GO_VERSION))(?:\s|$)") {
        throw "Go $($Versions.GO_VERSION) is required; found: $GoVersionText"
    }
    if (-not (Test-Path "go.mod")) {
        throw "go.mod is missing; initialize the Go module first"
    }
    if ([string]::IsNullOrWhiteSpace($env:QAQ_TOKENS_JSON)) {
        throw "QAQ_TOKENS_JSON is required"
    }
    if (-not (Test-Path $Config)) {
        throw "config not found: $Config"
    }
    foreach ($Name in @("qaqd", "qaq-worker", "qaq-index")) {
        if (-not (Test-Path "cmd/$Name/main.go")) {
            throw "missing cmd/$Name/main.go"
        }
    }

    $env:GOFLAGS = "-mod=readonly"
    $env:GOTOOLCHAIN = "auto"
    $env:GOENV = "off"
    $env:GOPROXY = $Versions.GOPROXY
    New-Item -ItemType Directory -Path bin, var -Force | Out-Null

    foreach ($Name in @("qaqd", "qaq-worker", "qaq-index")) {
        Write-Host "[run] building $Name"
        & $Go.Source build -o "bin/$Name.exe" "./cmd/$Name"
        if ($LASTEXITCODE -ne 0) { throw "go build failed for $Name" }
    }

    $Order = @("qaq-worker", "qaq-index", "qaqd")
    foreach ($Name in $Order) {
        Write-Host "[run] starting $Name"
        $Binary = Join-Path $Root "bin/$Name.exe"
        $Stdout = Join-Path $Root "var/$Name.out.log"
        $Stderr = Join-Path $Root "var/$Name.err.log"
        $Process = Start-Process -FilePath $Binary -ArgumentList @("--config", "`"$Config`"") -WorkingDirectory $Root -PassThru -RedirectStandardOutput $Stdout -RedirectStandardError $Stderr
        $Processes += $Process
        if ($Name -eq "qaq-worker") {
            $DbPath = Join-Path $Root "var/qaq.db"
            for ($Attempt = 0; $Attempt -lt 100 -and -not (Test-Path $DbPath); $Attempt++) {
                Start-Sleep -Milliseconds 100
            }
            if (-not (Test-Path $DbPath)) { throw "worker did not create SQLite database" }
        }
    }

    Write-Host "[run] qaqd/qaq-worker/qaq-index started; logs: var/*.log"
    Write-Host "[run] press Ctrl+C to stop all processes"

    while ($true) {
        $Exited = @($Processes | Where-Object { $_.HasExited })
        if ($Exited.Count -gt 0) {
            $Code = $Exited[0].ExitCode
            Write-Host "[run] a process exited (status $Code); stopping the remaining processes"
            exit $Code
        }
        Start-Sleep -Milliseconds 500
    }
}
finally {
    foreach ($Process in $Processes) {
        if (-not $Process.HasExited) {
            Stop-Process -Id $Process.Id -Force -ErrorAction SilentlyContinue
        }
    }
    Pop-Location
}
