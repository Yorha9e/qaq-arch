param()
$ErrorActionPreference = "Stop"
$Root = Split-Path -Parent $PSScriptRoot
$Versions = @{}
Get-Content (Join-Path $PSScriptRoot "tools.versions.env") | ForEach-Object {
    if ($_ -match '^([A-Z0-9_]+)=(.+)$') { $Versions[$matches[1]] = $matches[2].Trim() }
}
Push-Location $Root
try {
    $env:GOTOOLCHAIN = "auto"
    $env:GOENV = "off"
    $env:GOFLAGS = "-mod=readonly"
    $env:GOPROXY = $Versions.GOPROXY
    New-Item -ItemType Directory -Path var -Force | Out-Null
    & go test ./tests/parity -count=1 -json | Tee-Object -FilePath var/parity-test.jsonl
    $Code = $LASTEXITCODE
    $Report = [ordered]@{
        generated_at = [DateTime]::UtcNow.ToString("o")
        status = if ($Code -eq 0) { "passed" } else { "failed" }
        exit_code = $Code
        golden = "tests/parity/golden/golden.json"
    }
    $Report | ConvertTo-Json -Depth 8 | Set-Content -Path var/parity-report.json -Encoding UTF8
    if ($Code -ne 0) { throw "parity failed with exit code $Code" }
    Write-Host "[parity] report: var/parity-report.json"
}
finally { Pop-Location }
