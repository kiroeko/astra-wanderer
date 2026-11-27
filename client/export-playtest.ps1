param(
    [string]$Godot = 'C:/public/Godot_v472/Godot_v4.7.2-stable_mono_win64_console.exe',
    [string]$RuntimeDirectory
)

$ErrorActionPreference = 'Stop'
$godotPath = (Resolve-Path -LiteralPath $Godot).Path
$gamePath = Join-Path $PSScriptRoot 'game'
$serverPath = (Resolve-Path (Join-Path $PSScriptRoot '../server')).Path
$nativePath = Join-Path $serverPath 'out/bridge/Release/astra_native.dll'
if (!(Test-Path -LiteralPath $nativePath)) {
    throw 'Build astra_native.dll using the Windows x64 instructions in server/README.md.'
}

if (!$RuntimeDirectory) {
    $vswhere = Join-Path ${env:ProgramFiles(x86)} 'Microsoft Visual Studio/Installer/vswhere.exe'
    if (Test-Path -LiteralPath $vswhere) {
        $vs = & $vswhere -latest -products '*' -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 -property installationPath
        if ($vs) {
            $redistRoot = Join-Path $vs 'VC/Redist/MSVC'
            if (Test-Path -LiteralPath $redistRoot) {
                $runtime = Get-ChildItem -LiteralPath $redistRoot -Directory |
                    Where-Object { $_.Name -match '^\d+(\.\d+){1,3}$' } |
                    Sort-Object { [version]$_.Name } -Descending |
                    ForEach-Object {
                        Get-ChildItem -Path (Join-Path $_.FullName 'x64/Microsoft.VC*.CRT') -Directory -ErrorAction SilentlyContinue
                    } |
                    Select-Object -First 1
                if ($runtime) { $RuntimeDirectory = $runtime.FullName }
            }
        }
    }
}
if (!$RuntimeDirectory -or !(Test-Path -LiteralPath (Join-Path $RuntimeDirectory 'vcruntime140.dll'))) {
    throw 'Give -RuntimeDirectory the x64 Visual C++ redistributable DLL directory.'
}

dotnet build (Join-Path $gamePath 'Astra.Game.csproj') --nologo
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
& $godotPath --headless --path $gamePath --editor --import
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$output = Join-Path $PSScriptRoot 'out'
$packageName = "AstraWanderer-Playtest-Win64-$(Get-Date -Format 'yyyyMMdd-HHmmssfff')"
$package = Join-Path $output $packageName
New-Item -ItemType Directory -Path $package | Out-Null
$game = Join-Path $package 'AstraWanderer.exe'
& $godotPath --headless --path $gamePath --export-release 'Windows Desktop' $game
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
if (!(Test-Path -LiteralPath $game) -or !(Get-ChildItem -LiteralPath $package -Recurse -Filter 'Astra.Game.dll' -File)) {
    throw 'Godot did not export the Windows game and its .NET assemblies.'
}

Push-Location -LiteralPath $serverPath
try {
    go build -o (Join-Path $package 'AstraArenaServer.exe') ./cmd/arena
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    go build -ldflags '-H windowsgui' -o (Join-Path $package 'AstraPlaytest.exe') ./cmd/playtest
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}

Copy-Item -LiteralPath $nativePath -Destination $package
Get-ChildItem -LiteralPath $RuntimeDirectory -File -Filter '*.dll' | Copy-Item -Destination $package
Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'playtest-readme.txt') -Destination (Join-Path $package '试玩说明.txt')
$archive = Join-Path $output "$packageName.zip"
Compress-Archive -LiteralPath $package -DestinationPath $archive -CompressionLevel Fastest
Write-Output $archive
