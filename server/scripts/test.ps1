# Remove a stopped Windows load-test fixture left by profile_expedition.py.
[CmdletBinding(SupportsShouldProcess)]
param(
    [Parameter(Mandatory)]
    [ValidatePattern('^astra-host-profile-[a-z0-9_]{8}$')]
    [string] $FixtureName
)

$ErrorActionPreference = 'Stop'
$tempRoot = (Get-Item -LiteralPath ([System.IO.Path]::GetTempPath())).FullName.TrimEnd('\')
$fixture = [System.IO.Path]::GetFullPath((Join-Path $tempRoot $FixtureName))
if ([System.IO.Path]::GetDirectoryName($fixture) -ne $tempRoot) {
    throw "Expected a direct child of the current user's temporary directory."
}
if (-not (Test-Path -LiteralPath $fixture)) {
    Write-Output "Already clean: $fixture"
    return
}
foreach ($marker in 'astra-profile.exe', 'profile.json', 'sdk-0.log') {
    if (-not (Test-Path -LiteralPath (Join-Path $fixture $marker) -PathType Leaf)) {
        throw "Missing load-test marker: $marker"
    }
}

# Refuse links anywhere inside the directory before requesting recursive removal.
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
$filter = "Name='astra-profile.exe' OR Name='mysqld.exe' OR Name='dotnet.exe'"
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
