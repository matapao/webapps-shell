# Opens the WebApps installed in Dir as its Start menu entry, a link and a package file do, on a test port and with
# temporary data, and fails if a terminal shows. It runs on a computer made for the test alone.
param([Parameter(Mandatory)][string]$Dir)
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot\terminals.ps1"
Start-Watch

$data = Join-Path $env:RUNNER_TEMP "open-$([Guid]::NewGuid())"
$test = "-addr 127.0.0.1:4721 -data `"$data`""
function Mine { @(Get-CimInstance Win32_Process | Where-Object { $_.ProcessId -ne $PID -and $_.CommandLine -like "*$data*" }) }
function Wait-For($what, $script) {
    $until = (Get-Date).AddSeconds(60)
    while (-not (& $script)) {
        if ((Get-Date) -gt $until) { throw "$what did not come: $((Mine).CommandLine -join '; ')" }
        Start-Sleep -Milliseconds 250
    }
}
try {
    # A copy of the entry, with the test's port and data added to what it opens.
    $link = Join-Path $env:RUNNER_TEMP 'WebApps.lnk'
    Copy-Item (Join-Path $env:APPDATA 'Microsoft\Windows\Start Menu\Programs\WebApps.lnk') $link -Force
    $entry = (New-Object -ComObject WScript.Shell).CreateShortcut($link)
    if ($entry.TargetPath -ne "$Dir\WebApps.exe" -or $entry.Arguments -ne 'open' -or $entry.WindowStyle -ne 1) {
        throw "the entry opens $($entry.TargetPath) $($entry.Arguments), style $($entry.WindowStyle)"
    }
    $entry.Arguments += " $test"
    $entry.Save()
    Start-Process $link
    Wait-For 'the window' { (Mine).CommandLine -like '*--app=*' }

    $offers = @{ 'webapps' = 'webapps:https://apps.example.invalid/probe.webapp'; 'WebApps.App' = "$Dir\icon.ico" }
    foreach ($key in $offers.Keys) {
        $command = (Get-Item "HKCU:\Software\Classes\$key\shell\open\command").GetValue('')
        if ($command -ne "`"$Dir\WebApps.exe`" open `"%1`"") { throw "$key opens $command" }
        $opened = Start-Process "$Dir\WebApps.exe" "open $test `"$($offers[$key])`"" -PassThru
        # What can't be offered is said in a message, which is no terminal.
        Wait-For "the end of $key" { $opened.Refresh(); $opened.HasExited -or $opened.MainWindowTitle -eq 'WebApps' }
        "$key opened, ended: $($opened.HasExited)"
    }
    $seen = [Terminals]::Take()
    if ($seen) { throw "a terminal: $($seen -join '; ')" }
    "No terminal. The computer's own: $([Terminals]::Others() -join '; ')"
} finally {
    Mine | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
    Wait-For 'the end' { -not (Mine) }
}
