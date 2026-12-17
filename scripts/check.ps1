param(
    [ValidateSet("check", "test", "race", "audit")]
    [string]$Mode = "check"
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
try {
    $env:GOFLAGS = "-mod=readonly"
    $env:GOTOOLCHAIN = "auto"
    $env:GOENV = "off"
    $env:GOPROXY = $Versions.GOPROXY

    function Invoke-Checked {
        param(
            [string]$FilePath,
            [string[]]$Arguments
        )
        & $FilePath @Arguments
        if ($LASTEXITCODE -ne 0) {
            throw "command failed ($LASTEXITCODE): $FilePath $($Arguments -join ' ')"
        }
    }

    function Require-Go {
        $Go = Get-Command go -ErrorAction Stop
        $Text = (& $Go.Source version | Out-String).Trim()
        if ($Text -notmatch "(?:^|\s)go$([regex]::Escape($Versions.GO_VERSION))(?:\s|$)") {
            throw "Go $($Versions.GO_VERSION) is required; found: $Text"
        }
    }

    function Require-Module {
        if (-not (Test-Path (Join-Path $Root "go.mod"))) {
            throw "go.mod is missing; initialize the Go module before running Go checks"
        }
    }

    function Invoke-Python {
        $Python = $env:PYTHON
        $Prefix = @()
        if (-not $Python) {
            $PythonCommand = Get-Command python -ErrorAction SilentlyContinue
            if ($PythonCommand) {
                $Python = $PythonCommand.Source
            } else {
                $PyCommand = Get-Command py -ErrorAction SilentlyContinue
                if ($PyCommand) {
                    $Python = $PyCommand.Source
                    $Prefix = @("-3")
                } else {
                    throw "Python 3.11+ is required for static audit"
                }
            }
        }
        Invoke-Checked -FilePath $Python -Arguments ($Prefix + @("scripts/audit_static.py"))
    }

    switch ($Mode) {
        "check" {
            Require-Go
            Require-Module
            $GoFiles = @(Get-ChildItem -Path $Root -Filter *.go -Recurse -File | Where-Object {
                $_.FullName -notmatch '[\\/]\.tools[\\/]' -and
                $_.FullName -notmatch '[\\/]\.git[\\/]' -and
                $_.FullName -notmatch '[\\/]bin[\\/]'
            } | Select-Object -ExpandProperty FullName)
            if ($GoFiles.Count -gt 0) {
                $Unformatted = @(gofmt -l @GoFiles)
                if ($LASTEXITCODE -ne 0) { throw "gofmt failed" }
                if ($Unformatted.Count -gt 0) {
                    throw "gofmt required for:\n$($Unformatted -join "`n")"
                }
            }
            Write-Host "[check] go build ./..."
            Invoke-Checked -FilePath "go" -Arguments @("build", "./...")
            Write-Host "[check] go vet ./..."
            Invoke-Checked -FilePath "go" -Arguments @("vet", "./...")
        }
        "test" {
            Require-Go
            Require-Module
            Write-Host "[test] go test ./... -count=1"
            Invoke-Checked -FilePath "go" -Arguments @("test", "./...", "-count=1")
        }
        "race" {
            Require-Go
            Require-Module
            Write-Host "[race] go test -race ./... -count=1"
            Invoke-Checked -FilePath "go" -Arguments @("test", "-race", "./...", "-count=1")
        }
        "audit" {
            Write-Host "[audit] static workflow/config audit"
            Invoke-Python
            Require-Go
            Require-Module
            Write-Host "[audit] go mod tidy -diff"
            Invoke-Checked -FilePath "go" -Arguments @("mod", "tidy", "-diff")
            Write-Host "[audit] go mod verify"
            Invoke-Checked -FilePath "go" -Arguments @("mod", "verify")
            Write-Host "[audit] qaqctl contract audit"
            Invoke-Checked -FilePath "go" -Arguments @("run", "./cmd/qaqctl", "contract", "audit", "--root", $Root)
            $Govulncheck = Join-Path $Root ".tools/bin/govulncheck.exe"
            if (-not (Test-Path $Govulncheck)) {
                throw "govulncheck is missing; run make tools"
            }
            Write-Host "[audit] govulncheck ./..."
            Invoke-Checked -FilePath $Govulncheck -Arguments @("./...")
        }
    }

    Write-Host "[$Mode] ok"
}
finally {
    Pop-Location
}
