param(
    [string]$Godot = 'C:/public/Godot_v472/Godot_v4.7.2-stable_mono_win64_console.exe'
)

$ErrorActionPreference = 'Stop'
$godotPath = (Resolve-Path -LiteralPath $Godot).Path
$gamePath = Join-Path $PSScriptRoot 'game'
$serverPath = (Resolve-Path (Join-Path $PSScriptRoot '../server')).Path
$nativePath = Join-Path $serverPath 'out/bridge/Release/astra_native.dll'
if (!(Test-Path -LiteralPath $nativePath)) {
    throw 'Build astra_native.dll using the Windows x64 instructions in docs/server/README.md.'
}

dotnet build (Join-Path $gamePath 'Astra.Game.csproj') --nologo
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
& $godotPath --headless --path $gamePath --editor --import
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$outputPath = Join-Path $serverPath 'out/client-arena'
New-Item -ItemType Directory -Path $outputPath -Force | Out-Null
$arenaPath = Join-Path $outputPath 'arena.exe'
Push-Location -LiteralPath $serverPath
try {
    go build -o $arenaPath ./cmd/arena
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}

$stdout = Join-Path $outputPath "arena-$PID.stdout.log"
$stderr = Join-Path $outputPath "arena-$PID.stderr.log"
$launch = @{
    FilePath = $arenaPath
    WorkingDirectory = $serverPath
    ArgumentList = @('-port', '0')
    RedirectStandardOutput = $stdout
    RedirectStandardError = $stderr
    WindowStyle = 'Hidden'
    PassThru = $true
}
$arenaProcess = Start-Process @launch
try {
    $arenaAddress = $null
    for ($attempt = 0; $attempt -lt 60; $attempt++) {
        if ($arenaProcess.HasExited) { throw "Arena server exited. See $stderr." }
        $line = Get-Content -LiteralPath $stdout -First 1 -ErrorAction SilentlyContinue
        if ($line -match '^Listening on (127\.0\.0\.1:\d+)') {
            $arenaAddress = $Matches[1]
            break
        }
        Start-Sleep -Milliseconds 100
    }
    if (!$arenaAddress) { throw "Arena server did not open a UDP port. See $stderr." }
    & $godotPath --path $gamePath -- "--address=$arenaAddress"
    $gameExitCode = $LASTEXITCODE
} finally {
    if (!$arenaProcess.HasExited) { Stop-Process -InputObject $arenaProcess }
}
exit $gameExitCode
