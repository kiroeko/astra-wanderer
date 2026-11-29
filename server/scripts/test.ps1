# Remove explicitly named, stopped Windows load-test fixtures.
[CmdletBinding(SupportsShouldProcess)]
param(
    [Parameter(Mandatory)]
    [ValidatePattern('^astra-(host-profile-[a-z0-9_]{8}|(two-machine|mac-soak-runner)-[a-f0-9]{32})$')]
    [string[]] $FixtureName
)

$ErrorActionPreference = 'Stop'
$temp = Get-Item -Force -LiteralPath ([System.IO.Path]::GetTempPath())
if ($temp.Attributes -band [System.IO.FileAttributes]::ReparsePoint) {
    throw "Unexpected link at the temporary directory: $($temp.FullName)"
}
$tempRoot = $temp.FullName.TrimEnd('\')

foreach ($name in $FixtureName) {
    $fixture = [System.IO.Path]::GetFullPath((Join-Path $tempRoot $name))
    if ([System.IO.Path]::GetDirectoryName($fixture) -ne $tempRoot) {
        throw "Expected a direct child of the current user's temporary directory."
    }
    if (-not (Test-Path -LiteralPath $fixture)) {
        Write-Output "Already clean: $fixture"
        continue
    }
    if (-not (Test-Path -LiteralPath $fixture -PathType Container)) {
        throw "Expected a fixture directory: $fixture"
    }

    # Inspect the fixture without descending through filesystem links.
    $pending = [System.Collections.Generic.Stack[string]]::new()
    $pending.Push($fixture)
    while ($pending.Count -gt 0) {
        $entry = Get-Item -Force -LiteralPath $pending.Pop()
        if ($entry.Attributes -band [System.IO.FileAttributes]::ReparsePoint) {
            throw "Unexpected link in the fixture: $($entry.FullName)"
        }
        if ($entry.PSIsContainer) {
            foreach ($child in (Get-ChildItem -Force -LiteralPath $entry.FullName)) {
                $pending.Push($child.FullName)
            }
        }
    }

    $markers = switch -Wildcard ($name) {
        'astra-host-profile-*' { 'astra-profile.exe', 'profile.json', 'sdk-0.log' }
        'astra-two-machine-*' { 'fixture.json', 'mixed-soak-map.json', 'stage.py' }
        'astra-mac-soak-runner-*' { 'releases-8.json', 'worker/Astra.Network.Tests.dll' }
    }
    foreach ($marker in $markers) {
        if (-not (Test-Path -LiteralPath (Join-Path $fixture $marker) -PathType Leaf)) {
            throw "Missing load-test marker `"$marker`" in $fixture"
        }
    }

    $filter = "Name='astra-profile.exe' OR Name='astra-mixed-soak.exe' OR Name='dotnet.exe' OR Name='python.exe' OR Name='powershell.exe' OR Name='pwsh.exe'"
    foreach ($process in (Get-CimInstance Win32_Process -Filter $filter)) {
        if ("$($process.ExecutablePath) $($process.CommandLine)".IndexOf(
            "$fixture\", [StringComparison]::OrdinalIgnoreCase) -ge 0) {
            throw "Load-test process $($process.ProcessId) is still using this fixture."
        }
    }
    if ($PSCmdlet.ShouldProcess($fixture, 'Remove stopped load-test fixture')) {
        Remove-Item -LiteralPath $fixture -Recurse -Force
        if (Test-Path -LiteralPath $fixture) { throw "Directory still exists: $fixture" }
        Write-Output "Removed $fixture"
    }

    if ($name -like 'astra-two-machine-*' -and ($WhatIfPreference -or -not (Test-Path -LiteralPath $fixture))) {
        $pointer = Get-Item -LiteralPath (Join-Path $tempRoot 'astra-two-machine-current.txt') -ErrorAction SilentlyContinue
        if ($pointer -and -not $pointer.PSIsContainer -and
            -not ($pointer.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -and
            (Get-Content -LiteralPath $pointer.FullName -Raw).Trim() -eq $fixture -and
            $PSCmdlet.ShouldProcess($pointer.FullName, 'Remove test fixture pointer')) {
            Remove-Item -LiteralPath $pointer.FullName -Force
        }
    }
}
