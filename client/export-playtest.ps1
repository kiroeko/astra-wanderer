param(
    [string]$Godot = 'C:/public/Godot_v472/Godot_v4.7.2-stable_mono_win64_console.exe',
    [string]$RuntimeDirectory,
    [ValidatePattern('^[A-Za-z0-9_.-]{1,96}$')][string]$Release,
    [switch]$CleanOnly
)

$ErrorActionPreference = 'Stop'

function Remove-OldPlaytests([string]$OutputDirectory, [string]$PackageKind, [string]$Keep) {
    $versionPattern = "AstraWanderer-$PackageKind-Win64-[0-9]{8}-[0-9]{9}"
    $artifacts = Get-ChildItem -LiteralPath $OutputDirectory -Force | Where-Object {
        ($_.PSIsContainer -and $_.Name -match "^$versionPattern$") -or
        (!$_.PSIsContainer -and $_.Name -match "^$versionPattern(\.partial)?\.zip$")
    }
    if (!$Keep) {
        $latestArchive = $artifacts | Where-Object {
            !$_.PSIsContainer -and $_.Name -match "^$versionPattern\.zip$" -and $_.Length -gt 0 -and
            !($_.Attributes -band [IO.FileAttributes]::ReparsePoint)
        } | Sort-Object Name -Descending | Select-Object -First 1
        if (!$latestArchive) { return }
        $Keep = $latestArchive.BaseName
    }

    $older = @($artifacts | Where-Object { $_.Name -ne $Keep -and $_.Name -ne "$Keep.zip" })
    if (!$older) { return }
    $running = Get-Process -Name AstraPlaytest,AstraArenaServer,AstraWanderer,'AstraWanderer.console' -ErrorAction SilentlyContinue
    foreach ($artifact in $older) {
        $version = $artifact.BaseName -replace '\.partial$'
        $prefix = (Join-Path $OutputDirectory $version) + [IO.Path]::DirectorySeparatorChar
        if ($running | Where-Object { $_.Path -and $_.Path.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase) }) {
            continue
        }

        try {
            if ($artifact.Attributes -band [IO.FileAttributes]::ReparsePoint) { continue }
            $path = (Resolve-Path -LiteralPath $artifact.FullName).ProviderPath
            if ([IO.Path]::GetDirectoryName($path) -ine $OutputDirectory) {
                throw 'The path is outside the playtest output directory.'
            }
            if ($artifact.PSIsContainer -and (Get-ChildItem -LiteralPath $path -Recurse -Force -Attributes ReparsePoint | Select-Object -First 1)) {
                throw 'The directory contains a filesystem link.'
            }
            Remove-Item -LiteralPath $path -Recurse:$artifact.PSIsContainer -Force
        } catch {
            Write-Warning "Could not remove $($artifact.Name). $($_.Exception.Message)"
        }
    }
}

$output = Join-Path $PSScriptRoot 'out'
$packageKind = if ($Release) { 'Client' } else { 'Playtest' }
if ($CleanOnly -and !(Test-Path -LiteralPath $output)) { return }
$outputDirectory = [IO.Directory]::CreateDirectory($output)
if ($outputDirectory.Attributes -band [IO.FileAttributes]::ReparsePoint) {
    throw 'The playtest output directory must be a local directory.'
}
$output = (Resolve-Path -LiteralPath $output).ProviderPath
try {
    $outputLock = [IO.FileStream]::new(
        (Join-Path $output '.playtest-export.lock'), [IO.FileMode]::CreateNew,
        [IO.FileAccess]::Write, [IO.FileShare]::None, 1, [IO.FileOptions]::DeleteOnClose
    )
} catch [IO.IOException] {
    throw "Could not lock the playtest output directory. $($_.Exception.Message)"
}

try {
    if ($CleanOnly) {
        Remove-OldPlaytests $output $packageKind
        return
    }

    $godotPath = (Resolve-Path -LiteralPath $Godot).Path
    $gamePath = Join-Path $PSScriptRoot 'game'
    $serverPath = (Resolve-Path (Join-Path $PSScriptRoot '../server')).Path
    $nativePath = Join-Path $serverPath 'out/bridge/Release/astra_native.dll'
    if (!(Test-Path -LiteralPath $nativePath)) {
        throw 'Build astra_native.dll using the Windows x64 instructions in docs/server/README.md.'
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

    $packageName = "AstraWanderer-$packageKind-Win64-$(Get-Date -Format 'yyyyMMdd-HHmmssfff')"
    $package = Join-Path $output $packageName
    New-Item -ItemType Directory -Path $package | Out-Null
    $game = Join-Path $package 'AstraWanderer.exe'
    & $godotPath --headless --path $gamePath --export-release 'Windows Desktop' $game
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    if (!(Test-Path -LiteralPath $game) -or !(Get-ChildItem -LiteralPath $package -Recurse -Filter 'Astra.Game.dll' -File)) {
        throw 'Godot did not export the Windows game and its .NET assemblies.'
    }

    if (!$Release) {
        Push-Location -LiteralPath $serverPath
        try {
            go build -o (Join-Path $package 'AstraArenaServer.exe') ./cmd/arena
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            go build -ldflags '-H windowsgui' -o (Join-Path $package 'AstraPlaytest.exe') ./cmd/playtest
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        } finally {
            Pop-Location
        }
    }

    Copy-Item -LiteralPath $nativePath -Destination $package
    Get-ChildItem -LiteralPath $RuntimeDirectory -File -Filter '*.dll' | Copy-Item -Destination $package
    if ($Release) {
        $files = [ordered]@{}
        foreach ($member in Get-ChildItem -LiteralPath $package -File -Recurse | Sort-Object FullName -CaseSensitive) {
            $relative = [IO.Path]::GetRelativePath($package, $member.FullName).Replace('\', '/')
            $files[$relative] = (Get-FileHash -LiteralPath $member.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
        }
        $manifest = [ordered]@{ format_version = 1; protocol_version = 1; release = $Release; files = $files }
        $manifestPath = Join-Path $package 'astra-release.json'
        [IO.File]::WriteAllText($manifestPath, ($manifest | ConvertTo-Json -Depth 4))
        $consoleGame = Join-Path $package 'AstraWanderer.console.exe'
        & $consoleGame --headless -- --verify-release
        if ($LASTEXITCODE -ne 0) { throw 'The independently exported client did not pass release verification.' }
    } else {
        Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'playtest-readme.txt') -Destination (Join-Path $package '试玩说明.txt')
    }
    $archive = Join-Path $output "$packageName.zip"
    $pendingArchive = Join-Path $output "$packageName.partial.zip"
    Compress-Archive -LiteralPath $package -DestinationPath $pendingArchive -CompressionLevel Fastest
    Move-Item -LiteralPath $pendingArchive -Destination $archive
    Remove-OldPlaytests $output $packageKind $packageName
    Write-Output $archive
} finally {
    $outputLock.Dispose()
}
