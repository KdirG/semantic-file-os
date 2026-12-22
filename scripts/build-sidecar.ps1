# Semantic File OS — Windows Sidecar & ONNX Runtime Bundle Script (CGO_ENABLED=0)
$ErrorActionPreference = "Stop"

$Root = Split-Path -Parent $PSScriptRoot
$CoreDir = Join-Path $Root "core"
$CoreBinDir = Join-Path $CoreDir "bin"
$TauriBinDir = Join-Path $Root "app\src-tauri\binaries"
$TauriResDir = Join-Path $Root "app\src-tauri\resources"

New-Item -ItemType Directory -Force -Path $CoreBinDir | Out-Null
New-Item -ItemType Directory -Force -Path $TauriBinDir | Out-Null
New-Item -ItemType Directory -Force -Path $TauriResDir | Out-Null

Push-Location $CoreDir
try {
    $env:CGO_ENABLED = "0"
    if (Test-Path "$env:LOCALAPPDATA\Programs\Go\bin") {
        $env:Path = "$env:LOCALAPPDATA\Programs\Go\bin;$env:Path"
    }

    Write-Host "Building sfos-cli.exe..."
    go build -ldflags="-s -w" -o (Join-Path $CoreBinDir "sfos-cli.exe") ./cmd/sfos-cli
    if ($LASTEXITCODE -ne 0) { throw "sfos-cli build failed" }

    Write-Host "Building sfos-daemon.exe..."
    $daemonBin = Join-Path $CoreBinDir "sfos-daemon.exe"
    go build -ldflags="-s -w" -o $daemonBin ./cmd/sfos-daemon
    if ($LASTEXITCODE -ne 0) { throw "sfos-daemon build failed" }

    $sidecarDest = Join-Path $TauriBinDir "sfos-daemon-x86_64-pc-windows-msvc.exe"
    Copy-Item -Force $daemonBin $sidecarDest
    Write-Host "Copied sidecar: $sidecarDest"

    $ortCache = Join-Path $env:APPDATA "SemanticFileOS\models\ort-runtime\1.23.1"
    $dllSrc = Join-Path $ortCache "onnxruntime.dll"
    if (Test-Path $dllSrc) {
        Copy-Item -Force $dllSrc (Join-Path $TauriResDir "onnxruntime.dll")
        Copy-Item -Force $dllSrc (Join-Path $TauriBinDir "onnxruntime.dll")
        $provSrc = Join-Path $ortCache "onnxruntime_providers_shared.dll"
        if (Test-Path $provSrc) {
            Copy-Item -Force $provSrc (Join-Path $TauriResDir "onnxruntime_providers_shared.dll")
            Copy-Item -Force $provSrc (Join-Path $TauriBinDir "onnxruntime_providers_shared.dll")
        }
        Write-Host "Bundled onnxruntime.dll into app\src-tauri\resources and binaries."
    } else {
        Write-Warning "onnxruntime.dll not found in cache ($dllSrc). Run sfos-cli once to download it."
    }
} finally {
    Pop-Location
}
