param(
    [switch]$Force
)

$ErrorActionPreference = "Stop"
$Root = Split-Path -Parent $PSScriptRoot
$Versions = @{}

Get-Content (Join-Path $PSScriptRoot "tools.versions.env") | ForEach-Object {
    if ($_ -match '^([A-Z0-9_]+)=(.+)$') {
        $Versions[$matches[1]] = $matches[2].Trim()
    }
}

$Go = Get-Command go -ErrorAction Stop
$GoVersionText = (& $Go.Source version | Out-String).Trim()
if ($GoVersionText -notmatch "(?:^|\s)go$([regex]::Escape($Versions.GO_VERSION))(?:\s|$)") {
    throw "Go $($Versions.GO_VERSION) is required; found: $GoVersionText"
}

$ToolRoot = Join-Path $Root ".tools"
$BinDir = Join-Path $ToolRoot "bin"
$ModCache = Join-Path $ToolRoot "gomodcache"
$BuildCache = Join-Path $ToolRoot "gocache"
$TempDir = Join-Path $ToolRoot "tmp"
$GoPath = Join-Path $ToolRoot "gopath"
$LockFile = Join-Path $ToolRoot "tools.lock"

@($BinDir, $ModCache, $BuildCache, $TempDir, $GoPath) | ForEach-Object {
    New-Item -ItemType Directory -Path $_ -Force | Out-Null
}

$env:GOBIN = $BinDir
$env:GOMODCACHE = $ModCache
$env:GOCACHE = $BuildCache
$env:GOTMPDIR = $TempDir
$env:GOPATH = $GoPath
$env:GOTOOLCHAIN = "auto"
$env:GOENV = "off"
$env:GOPROXY = $Versions.GOPROXY

$Tools = @(
    @{ Name = "buf"; Module = "github.com/bufbuild/buf/cmd/buf"; Version = $Versions.BUF_VERSION },
    @{ Name = "protoc-gen-go"; Module = "google.golang.org/protobuf/cmd/protoc-gen-go"; Version = $Versions.PROTOC_GEN_GO_VERSION },
    @{ Name = "protoc-gen-go-grpc"; Module = "google.golang.org/grpc/cmd/protoc-gen-go-grpc"; Version = $Versions.PROTOC_GEN_GO_GRPC_VERSION },
    @{ Name = "govulncheck"; Module = "golang.org/x/vuln/cmd/govulncheck"; Version = $Versions.GOVULNCHECK_VERSION }
)

$Locked = @{}
if (Test-Path $LockFile) {
    Get-Content $LockFile | ForEach-Object {
        if ($_ -match '^([^=]+)=(.+)$') {
            $Locked[$matches[1]] = $matches[2].Trim()
        }
    }
}

foreach ($Tool in $Tools) {
    $Exe = Join-Path $BinDir ($Tool.Name + ".exe")
    if ((Test-Path $Exe) -and (-not $Force) -and $Locked[$Tool.Name] -eq $Tool.Version) {
        Write-Host "[tools] $($Tool.Name) $($Tool.Version) already installed"
        continue
    }

    Write-Host "[tools] installing $($Tool.Name) $($Tool.Version) into $BinDir"
    & $Go.Source install "$($Tool.Module)@$($Tool.Version)"
    if ($LASTEXITCODE -ne 0) {
        throw "go install failed for $($Tool.Name) $($Tool.Version)"
    }
    if (-not (Test-Path $Exe)) {
        throw "Expected tool binary was not created: $Exe"
    }
    $Locked[$Tool.Name] = $Tool.Version
}

$LockLines = $Tools | ForEach-Object { "$($_.Name)=$($_.Version)" }
Set-Content -Path $LockFile -Value $LockLines -Encoding ASCII

Write-Host "[tools] ready: $BinDir"
Write-Host "[tools] no global binaries were installed"
