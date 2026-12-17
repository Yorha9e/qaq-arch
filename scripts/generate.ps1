param(
    [switch]$Check
)

$ErrorActionPreference = "Stop"
$Root = Split-Path -Parent $PSScriptRoot
Push-Location $Root
try {
    $ProtoRoot = Join-Path $Root "api/proto"
    $ProtoFiles = @(Get-ChildItem -Path $ProtoRoot -Filter *.proto -Recurse -File -ErrorAction SilentlyContinue)
    if ($ProtoFiles.Count -eq 0) {
        Write-Host "[generate] scaffold skip: no .proto files under api/proto"
        return
    }

    $BufInput = $null
    $RootBufYaml = Join-Path $Root "buf.yaml"
    $RootBufGenYaml = Join-Path $Root "buf.gen.yaml"
    $ProtoBufYaml = Join-Path $ProtoRoot "buf.yaml"
    $ProtoBufGenYaml = Join-Path $ProtoRoot "buf.gen.yaml"
    if ((Test-Path $RootBufYaml) -and (Test-Path $RootBufGenYaml)) {
        $BufInput = "."
    } elseif ((Test-Path $ProtoBufYaml) -and (Test-Path $ProtoBufGenYaml)) {
        $BufInput = "api/proto"
    } else {
        throw "root or api/proto buf.yaml and buf.gen.yaml are required before generation"
    }

    $Buf = Join-Path $Root ".tools/bin/buf.exe"
    if (-not (Test-Path $Buf)) {
        throw "buf is not installed; run scripts/bootstrap-tools.ps1 or make tools"
    }
    $env:PATH = (Join-Path $Root ".tools/bin") + ";" + $env:PATH

    function Get-GeneratedHash {
        $GeneratedRoot = Join-Path $Root "api/gen/go"
        if (-not (Test-Path $GeneratedRoot)) { return "" }
        $Lines = @(Get-ChildItem -Path $GeneratedRoot -Recurse -File | Sort-Object FullName | ForEach-Object {
            $Hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $_.FullName).Hash
            "$Hash  $($_.FullName.Substring($Root.Length).TrimStart('\'))"
        })
        return ($Lines -join "`n")
    }

    $Before = ""
    if ($Check) { $Before = Get-GeneratedHash }

    if ($BufInput -eq ".") {
        & $Buf lint
    } else {
        & $Buf lint $BufInput
    }
    if ($LASTEXITCODE -ne 0) { throw "buf lint failed" }

    if ($BufInput -eq ".") {
        & $Buf generate
    } else {
        & $Buf generate $BufInput
    }
    if ($LASTEXITCODE -ne 0) { throw "buf generate failed" }

    if ($Check) {
        $After = Get-GeneratedHash
        if ($Before -ne $After) {
            throw "generated files differ from the checked-in contract outputs; run generate and review changes"
        }
    }

    Write-Host "[generate] ok"
}
finally {
    Pop-Location
}
