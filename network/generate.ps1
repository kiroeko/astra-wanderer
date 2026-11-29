param(
    [string]$Protoc = 'C:/public/protoc-36.2-win64/bin/protoc.exe'
)

$ErrorActionPreference = 'Stop'
$compiler = (Resolve-Path -LiteralPath $Protoc).Path
python -B (Join-Path $PSScriptRoot 'generate_state_graphs.py')
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
# go_package selects the Go destination relative to this module prefix.
$module = 'github.com/kiroeko/astra-wanderer/server'
$schema = Join-Path $PSScriptRoot 'astra/v1/network.proto'
$managedOutput = Join-Path $PSScriptRoot '../client/network/Astra.Network/Wire'
$toolDirectory = Join-Path $PSScriptRoot '../server/out/tools'
New-Item -ItemType Directory -Force $toolDirectory, $managedOutput | Out-Null
$plugin = Join-Path $toolDirectory 'protoc-gen-go.exe'

Push-Location (Join-Path $PSScriptRoot '../server')
try {
    go build -o $plugin google.golang.org/protobuf/cmd/protoc-gen-go
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    & $compiler "-I$PSScriptRoot" "--plugin=protoc-gen-go=$plugin" --go_out=. "--go_opt=module=$module" "--csharp_out=$managedOutput" $schema
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    $gameOutput = Join-Path $managedOutput '../Gameplay'
    New-Item -ItemType Directory -Force $gameOutput | Out-Null
    & $compiler "-I$PSScriptRoot" "--plugin=protoc-gen-go=$plugin" --go_out=. "--go_opt=module=$module" "--csharp_out=$gameOutput" (Join-Path $PSScriptRoot 'astra/game/v1/combat.proto')
    exit $LASTEXITCODE
} finally {
    Pop-Location
}
