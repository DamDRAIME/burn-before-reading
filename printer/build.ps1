# Builds bbr-printer for the Raspberry Pi, in this folder.
#   .\build.ps1        for the Pi Zero (ARMv6)
#   .\build.ps1 -Pi5   for the Pi 5 (ARM64)
param([switch]$Pi5)

Push-Location $PSScriptRoot
try {
    $env:GOOS = 'linux'
    $env:CGO_ENABLED = '0'
    if ($Pi5) {
        $env:GOARCH = 'arm64'
    } else {
        $env:GOARCH = 'arm'
        $env:GOARM = '6' # an ARMv7 program crashes on a Pi Zero
    }
    go build -trimpath -ldflags '-s -w' -o bbr-printer ./cmd/bbr-printer
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    Write-Host "Built bbr-printer for $(if ($Pi5) { 'the Pi 5' } else { 'the Pi Zero' })"
} finally {
    # Otherwise `go test` would build for the Pi too.
    'GOOS', 'GOARCH', 'GOARM', 'CGO_ENABLED' | ForEach-Object { Remove-Item "Env:$_" -ErrorAction SilentlyContinue }
    Pop-Location
}
