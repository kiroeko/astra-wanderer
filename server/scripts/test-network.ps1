param(
    [string]$NativeDll = (Join-Path $PSScriptRoot '../out/bridge/Release/astra_native.dll')
)

$ErrorActionPreference = 'Stop'
$serverDirectory = Split-Path -Parent $PSScriptRoot
$nativePath = (Resolve-Path -LiteralPath $NativeDll).Path
$clientProject = Join-Path $serverDirectory '../client/network/Astra.Network.Tests'
dotnet build $clientProject -c Release --nologo "-p:AstraNativeDll=$nativePath"
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$previousNative = $env:ASTRA_NATIVE_DLL
$previousClient = $env:ASTRA_CLIENT_TEST_DLL
Push-Location -LiteralPath $serverDirectory
try {
    $env:ASTRA_NATIVE_DLL = $nativePath
    $env:ASTRA_CLIENT_TEST_DLL = (Resolve-Path (Join-Path $clientProject 'bin/Release/net8.0/Astra.Network.Tests.dll')).Path
    go test -count=1 -v ./... github.com/kiroeko/astra-wanderer/server/platform/...
    $testExitCode = $LASTEXITCODE
} finally {
    Pop-Location
    $env:ASTRA_NATIVE_DLL = $previousNative
    $env:ASTRA_CLIENT_TEST_DLL = $previousClient
}
exit $testExitCode
