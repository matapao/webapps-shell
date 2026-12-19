# Installs the test package for this user and records how WebApps behaves inside it. It runs on a computer made for
# the test alone, on test ports and with a stand-in for Claude Code. Every step is recorded, also after one fails.
param(
    [Parameter(Mandatory)][string]$First,
    [Parameter(Mandatory)][string]$Second,
    [Parameter(Mandatory)][string]$Probe,
    [Parameter(Mandatory)][string]$Program,
    [Parameter(Mandatory)][string]$Windowed,
    [Parameter(Mandatory)][string]$Model,
    [Parameter(Mandatory)][string]$Old,
    [Parameter(Mandatory)][string]$Out
)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
New-Item -ItemType Directory -Force -Path $Out | Out-Null
$results = New-Object Collections.ArrayList

function Note($name, $ok, $detail) {
    $mark = if ($null -eq $ok) { 'INFO' } elseif ($ok) { 'PASS' } else { 'FAIL' }
    $detail = ("$detail" -replace '\s+', ' ').Trim()
    [void]$results.Add([pscustomobject]@{ check = $name; result = $mark; detail = $detail })
    Write-Host "$mark  $name  $detail"
}
function Step($name, $script) {
    try { & $script } catch { Note $name $false "$($_.Exception.Message) (line $($_.InvocationInfo.ScriptLineNumber))" }
}
function Wait-For($seconds, $script) {
    $until = (Get-Date).AddSeconds($seconds)
    do {
        $value = & $script
        if ($value) { return $value }
        Start-Sleep -Milliseconds 250
    } while ((Get-Date) -lt $until)
    return $null
}

. "$PSScriptRoot\..\windows\terminals.ps1"
# Nothing WebApps or an agent does may show a terminal, not even a minimised one.
function No-Terminal($label) {
    $seen = [Terminals]::Take()
    Note "$label, no terminal" (-not $seen) ($seen -join '; ')
    $others = [Terminals]::Others()
    if ($others) { Note "$label, terminals of the computer's own" $null ($others -join '; ') }
}

Add-Type -AssemblyName System.Windows.Forms, System.Drawing
Add-Type @'
using System; using System.Runtime.InteropServices; using System.Text;
public static class Pkg {
  [DllImport("kernel32.dll")] static extern IntPtr OpenProcess(uint access, bool inherit, uint pid);
  [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr h);
  [DllImport("kernel32.dll", CharSet = CharSet.Unicode)] static extern int GetPackageFullName(IntPtr h, ref uint n, StringBuilder s);
  [DllImport("user32.dll")] static extern IntPtr GetForegroundWindow();
  [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr w, out uint pid);
  public static uint InFront() { uint pid; GetWindowThreadProcessId(GetForegroundWindow(), out pid); return pid; }
  public static string Of(uint pid) {
    IntPtr h = OpenProcess(0x1000, false, pid);
    if (h == IntPtr.Zero) return "?";
    try { uint n = 512; var s = new StringBuilder(512); int r = GetPackageFullName(h, ref n, s); return r == 0 ? s.ToString() : ""; }
    finally { CloseHandle(h); }
  }
}
'@

function Shot($name) {
    try {
        $b = [Windows.Forms.SystemInformation]::VirtualScreen
        $image = New-Object Drawing.Bitmap $b.Width, $b.Height
        $g = [Drawing.Graphics]::FromImage($image)
        $g.CopyFromScreen($b.Location, [Drawing.Point]::Empty, $b.Size)
        $image.Save((Join-Path $Out "$name.png"), [Drawing.Imaging.ImageFormat]::Png)
        $g.Dispose(); $image.Dispose()
    } catch { Note "screenshot $name" $null $_.Exception.Message }
}
# Runs a program for its output, and waits for it alone: not for what it leaves running.
function Run($file, $arguments, $seconds = 60) {
    $i = New-Object Diagnostics.ProcessStartInfo $file, $arguments
    $i.UseShellExecute = $false; $i.RedirectStandardOutput = $true; $i.RedirectStandardError = $true
    $p = [Diagnostics.Process]::Start($i)
    $o = $p.StandardOutput.ReadToEndAsync(); $e = $p.StandardError.ReadToEndAsync()
    if (-not $p.WaitForExit($seconds * 1000)) { $p.Kill(); throw "$file $arguments did not end" }
    [void][Threading.Tasks.Task]::WaitAll(@($o, $e), 5000)
    $text = ''
    if ($o.IsCompleted) { $text += $o.Result }
    if ($e.IsCompleted) { $text += $e.Result }
    return [pscustomobject]@{ code = $p.ExitCode; text = $text }
}
function Named($name) { @(Get-CimInstance Win32_Process -Filter "Name='$name'") }
# WebApps.exe from the package's icon, webapps-shell.exe from the installer or the command line.
function Shells { @(Named 'WebApps.exe') + @(Named 'webapps-shell.exe') }
function Stop-Shell($port) {
    foreach ($p in (Shells)) {
        if ($p.CommandLine -like "*127.0.0.1:$port*") { Stop-Process -Id $p.ProcessId -Force -ErrorAction SilentlyContinue }
    }
}
function Stop-Browsers { foreach ($n in 'msedge.exe', 'chrome.exe') { foreach ($p in (Named $n)) { Stop-Process -Id $p.ProcessId -Force -ErrorAction SilentlyContinue } }; Start-Sleep 2 }
function Listening($port) { [bool](Get-NetTCPConnection -State Listen -LocalPort $port -ErrorAction SilentlyContinue) }

# What holds for one running WebApps, whose files are at $real on the disk.
function Check-Shell($label, $port, $real, $asked) {
    $base = "http://127.0.0.1:$port"
    $token = ([IO.File]::ReadAllText("$real\token")).Trim()
    $h = @{ Authorization = "Bearer $token" }
    $shellProc = Shells | Where-Object { $_.CommandLine -like '*serve*' -and $_.CommandLine -like "*127.0.0.1:$port*" } | Select-Object -First 1
    Note "$label, the background service" ([bool]$shellProc) "package: $([Pkg]::Of($shellProc.ProcessId))"

    Step "$label, browser window" {
        $window = Wait-For 20 { Named 'msedge.exe' | Where-Object { $_.CommandLine -like '*--app=*' -and $_.CommandLine -like "*127.0.0.1:$port*" } | Select-Object -First 1 }
        if (-not $window) { throw 'no Edge window' }
        $dir = if ($window.CommandLine -match '--user-data-dir="?([^"]+?)"?(\s--|$)') { $Matches[1] } else { '?' }
        $leaf = Split-Path $dir -Leaf
        $wrote = Wait-For 20 { Test-Path (Join-Path "$real\$leaf" 'Local State') }
        $literal = Test-Path -LiteralPath (Join-Path $dir 'Local State')
        Note "$label, Edge uses the profile WebApps made" ([bool]$wrote) "package: '$([Pkg]::Of($window.ProcessId))', at the path it was given: $literal, beside WebApps' own files: $([bool]$wrote)"
        Start-Sleep 8
        Shot ($label -replace '\W+', '-')
    }
    Step "$label, making an app" {
        # The switches in Settings: a new WebApps has none of them on, and one from before them keeps them all.
        $parts = (Invoke-RestMethod "$base/shell/apps" -Headers $h -TimeoutSec 30).parts
        Note "$label, Creator and the agents as they were" ($parts.creator -and $parts.agents -contains 'claude-code') ($parts | ConvertTo-Json -Compress)
        $app = Invoke-RestMethod "$base/shell/apps/new" -Method Post -Headers $h -ContentType 'application/json' -Body '{"name":"Probe app"}' -TimeoutSec 30
        $script:appId = $app.id
        Note "$label, making an app" ([bool]$app.id) "id $($app.id)"
        $report = "$env:USERPROFILE\msix-probe\agent.json"
        Remove-Item $report -ErrorAction SilentlyContinue
        $turn = @{ app = 'shell'; runtime = 'claude-code'; make = $app.id; prompt = 'Edit it' } | ConvertTo-Json
        $stream = ''
        try { $stream = (Invoke-WebRequest "$base/shell/turns" -Method Post -Headers $h -ContentType 'application/json' -Body $turn -UseBasicParsing -TimeoutSec 60).Content }
        catch {
            $stream = "request: $($_.Exception.Message) $($_.ErrorDetails.Message)"
            $body = $_.Exception.Response
            if ($body) { try { $s = $body.GetResponseStream(); $s.Position = 0; $stream += (New-Object IO.StreamReader $s).ReadToEnd() } catch { } }
        }
        if ($stream -is [byte[]]) { $stream = [Text.Encoding]::UTF8.GetString($stream) }
        [IO.File]::WriteAllText((Join-Path $Out "$($label -replace '\W+', '-')-turn.txt"), $stream)
        if (-not (Test-Path $report)) { throw "the agent did not report: $($stream.Substring(0, [Math]::Min(400, $stream.Length)))" }
        $raw = [IO.File]::ReadAllText($report)
        [IO.File]::WriteAllText((Join-Path $Out "$($label -replace '\W+', '-')-agent.json"), $raw)
        $a = $raw | ConvertFrom-Json
        Note "$label, the agent sees the app's files" ($a.sees -contains 'index.html') "package: '$($a.identity)', folder $($a.cwd), sees: $($a.sees -join ', ') $($a.listError)"
        Note "$label, the agent reads its settings and reaches WebApps' tools" ($a.mcpConfigReadable -and "$($a.mcp)" -like '200*') "read: $($a.mcpConfigReadable), tools: $($a.mcp), temp: $($a.temp)"
        $have = (Invoke-RestMethod "$base/shell/apps" -Headers $h -TimeoutSec 30).apps | Where-Object id -EQ $app.id
        # An app made here has no installation yet, and the editor sends that as an empty header.
        $which = if ($have.installation) { "X-WebApps-Installation: $($have.installation)" } else { 'X-WebApps-Installation;' }
        $files = "$(& curl.exe -s -m 30 -H "Authorization: Bearer $token" -H $which "$base/shell/apps/$($app.id)/source")"
        $back = $files -like '*agent.txt*'
        Note "$label, WebApps sees what the agent wrote" $back "write: $(if ($a.writeError) { $a.writeError } else { 'ok' }), WebApps lists: $($files.Substring(0, [Math]::Min(200, $files.Length)))"
    }
    Note "$label, files on the disk" $null "asked for $asked, found $real"
}

$local = "$env:LOCALAPPDATA\webapps-shell"
$own = "$env:USERPROFILE\.webapps-shell"
$alias = "$env:LOCALAPPDATA\Microsoft\WindowsApps\webapps-shell.exe"
$os = Get-CimInstance Win32_OperatingSystem
Note 'Windows' $null "$($os.Caption) $($os.Version), $env:PROCESSOR_ARCHITECTURE, session $([Diagnostics.Process]::GetCurrentProcess().SessionId)"

Step 'the watch for terminals' { Note 'the watch for terminals sees one' $true "$(Start-Watch)" }

# Where the official installer puts Claude Code.
New-Item -ItemType Directory -Force -Path "$env:USERPROFILE\.local\bin" | Out-Null
Copy-Item $Probe "$env:USERPROFILE\.local\bin\claude.exe"
Note 'another claude on PATH' $null "$((Get-Command claude -ErrorAction SilentlyContinue).Source)"

Step 'install' {
    Add-AppxPackage -Path $First
    $script:pkg = Get-AppxPackage -Name WebAppsTest
    $script:cache = "$env:LOCALAPPDATA\Packages\$($pkg.PackageFamilyName)\LocalCache\Local\webapps-shell"
    Note 'install' ([bool]$pkg) "$($pkg.PackageFullName), status $($pkg.Status)"
}

# A: someone who has WebApps 0.1.9 from its own installer, with an app and an open window, gets the packaged one.
$installed = "$env:LOCALAPPDATA\Programs\WebApps\webapps-shell.exe"
function Open-Store { Start-Process "shell:AppsFolder\$($pkg.PackageFamilyName)!WebApps" }
# As a person does, with the keyboard: Windows lets a window come to the front after a person's input alone.
function Open-WithKeys {
    [Windows.Forms.SendKeys]::SendWait('^{ESC}'); Start-Sleep 3
    [Windows.Forms.SendKeys]::SendWait('WebApps'); Start-Sleep 5
    Shot 'start-menu'
    [Windows.Forms.SendKeys]::SendWait('{ENTER}')
    [bool](Wait-For 30 { Listening 4721 })
}
function Message { Get-Process WebApps, webapps-shell -ErrorAction SilentlyContinue | Where-Object { $_.MainWindowTitle -eq 'WebApps' } | Select-Object -First 1 }
function Windows-Of($port) { @(Named 'msedge.exe' | Where-Object { $_.CommandLine -like '*--app=*' -and $_.CommandLine -like "*127.0.0.1:$port*" }) }
# As a person closes it, with its close button.
function Close-Window($port) {
    foreach ($p in (Windows-Of $port)) { [void](Get-Process -Id $p.ProcessId).CloseMainWindow() }
    [bool](Wait-For 20 { -not (Windows-Of $port) })
}
Step 'A, the move' {
    New-Item -ItemType Directory -Force -Path (Split-Path $installed) | Out-Null
    Copy-Item $Old $installed
    $r = Run $installed 'open -addr 127.0.0.1:4721'
    if (-not (Wait-For 30 { (Listening 4721) -and (Test-Path "$local\token") })) { throw "the installer's WebApps did not start: $($r.text)" }
    $script:oldToken = [IO.File]::ReadAllText("$local\token")
    $h = @{ Authorization = "Bearer $($oldToken.Trim())" }
    $kept = Invoke-RestMethod 'http://127.0.0.1:4721/shell/apps/new' -Method Post -Headers $h -ContentType 'application/json' -Body '{"name":"Kept app"}' -TimeoutSec 30
    $script:keptId = $kept.id
    $profileDir = Wait-For 20 { Get-ChildItem $local -Directory -Filter 'window-*' | Where-Object { Test-Path "$($_.FullName)\lockfile" } | Select-Object -First 1 }
    Note 'A, the browser marks its open window' ([bool]$profileDir) "$($profileDir.Name)"

    Open-Store
    $box = Wait-For 30 { Message }
    Start-Sleep 1; Shot 'A-message'
    Note 'A, under the open window it says why, and moves nothing' ([bool]$box -and (Test-Path "$local\token") -and -not (Test-Path "$own\token") -and (Listening 4721)) "message: $([bool]$box)"
    if ($box) {
        Stop-Process -Id $box.Id -Force
    }

    $closed = Close-Window 4721
    Note 'A, closing the window removes its mark' ($closed -and [bool](Wait-For 20 { -not (Test-Path "$($profileDir.FullName)\lockfile") })) "window closed: $closed"
    Open-Store
    $moved = Wait-For 40 { (Test-Path "$own\token") -and (Listening 4721) }
    Start-Sleep 3
    $box = Message
    if ($box) { Shot 'A-second-message'; Stop-Process -Id $box.Id -Force }
    $same = $moved -and $oldToken -eq [IO.File]::ReadAllText("$own\token")
    $left = @(Get-ChildItem $local -Force -ErrorAction SilentlyContinue).Count
    $apps = if ($same) { (Invoke-WebRequest 'http://127.0.0.1:4721/shell/apps' -Headers $h -UseBasicParsing -TimeoutSec 20).Content } else { '' }
    $service = Shells | Where-Object { $_.CommandLine -like '*serve*' } | Select-Object -First 1
    Note 'A, once closed, the apps and data move' ($same -and $apps -like "*$keptId*") "left behind: $left files, in the package's folder: $(Test-Path $cache), service: '$([Pkg]::Of($service.ProcessId))', message: $([bool]$box)"
    Note 'A, its browser profile moved too' (Test-Path "$own\$($profileDir.Name)\Local State") "$own\$($profileDir.Name)"
}
No-Terminal 'A'
Stop-Shell 4721
Stop-Browsers
Step 'A, the old program afterwards' {
    Copy-Item $Program $installed -Force
    $r = Run $installed 'open -addr 127.0.0.1:4721'
    [void](Wait-For 30 { Listening 4721 })
    $service = Shells | Where-Object { $_.CommandLine -like '*serve*' } | Select-Object -First 1
    Note "A, the installer's next version goes on with the moved data" ($service.CommandLine -like '*.webapps-shell*' -and -not (Test-Path "$local\token")) "$($service.CommandLine)"
    No-Terminal "A, the installer's next version"

    # A shortcut to 0.1.9 that someone keeps on the taskbar opens the command-line program, minimised. Windows makes
    # its terminal before the program runs: it has to be gone at once.
    Stop-Shell 4721
    Stop-Browsers
    $before = [Terminals]::Open
    Start-Process $installed 'open -addr 127.0.0.1:4721' -WindowStyle Minimized
    $gone = Wait-For 5 { [Terminals]::Open -le $before -and [Terminals]::Take() }
    Note "A, an old shortcut's terminal closes at once" ([bool]$gone -and [bool](Wait-For 30 { Listening 4721 })) "$gone"
}
# The move again from the start, five times. The first time a file in the folder stays open for a while, as the
# old program's log does until it has ended.
Step 'A, the move again' {
    $done = 0; $waited = $false; $said = @()
    foreach ($n in 1..5) {
        Stop-Shell 4721
        Stop-Browsers
        Copy-Item $Old $installed -Force
        if (@(Get-ChildItem $local -Force -ErrorAction SilentlyContinue).Count) { throw "time ${n}: $local is not empty" }
        if (-not (Wait-For 20 { try { if (Test-Path $local) { Remove-Item $local }; [IO.Directory]::Move($own, $local); $true } catch { $false } })) { throw "time ${n}: not moved back" }
        [void](Run $installed 'open -addr 127.0.0.1:4721')
        if (-not (Wait-For 30 { (Listening 4721) -and (Windows-Of 4721) -and (Get-ChildItem $local -Directory -Filter 'window-*' | Where-Object { Test-Path "$($_.FullName)\lockfile" }) })) { throw "time ${n}: the installer's WebApps did not open" }
        [void](Close-Window 4721)
        [void](Wait-For 20 { -not (Get-ChildItem $local -Directory -Filter 'window-*' | Where-Object { Test-Path "$($_.FullName)\lockfile" }) })
        $held = if ($n -eq 1) { [IO.File]::Open("$local\held", 'Create', 'ReadWrite', 'None') }
        Open-Store
        if ($held) {
            $gone = Wait-For 20 { -not (Listening 4721) }
            Start-Sleep 3
            $waited = $gone -and (Test-Path "$local\token") -and -not (Test-Path "$own\token") -and -not (Message)
            $held.Close()
        }
        if (Wait-For 40 { (Message) -or ((Test-Path "$own\token") -and (Listening 4721)) }) {
            $box = Message
            if ($box) { $said += $n; Stop-Process -Id $box.Id -Force } elseif (-not (Test-Path "$local\token")) { $done++ }
        }
    }
    Note 'A, the move waits for a file that is still open' $waited ''
    Note 'A, the move works every time' ($done -eq 5) "$done of 5, a message at: $($said -join ', ')"
}
No-Terminal 'A, the move again'
Stop-Shell 4721
Stop-Browsers

# As a new person opens it: nothing here before. Then the data of A is put back.
Step 'new, no data before' {
    if (Test-Path $local) { throw "$local is still there" }
    $aside = "$env:USERPROFILE\msix-probe-aside"
    if (-not (Wait-For 20 { try { [IO.Directory]::Move($own, $aside); $true } catch { $false } })) { throw 'the data is in use' }
    $keys = Open-WithKeys
    if (-not $keys) { Open-Store }
    if (-not (Wait-For 40 { (Listening 4721) -and (Test-Path "$own\token") -and (Windows-Of 4721) })) { throw 'not open' }
    $h = @{ Authorization = "Bearer $(([IO.File]::ReadAllText("$own\token")).Trim())" }
    $first = Invoke-RestMethod 'http://127.0.0.1:4721/shell/apps' -Headers $h -TimeoutSec 30
    Start-Sleep 8; Shot 'new'
    $front = Get-CimInstance Win32_Process -Filter "ProcessId=$([Pkg]::InFront())"
    $inFront = $front.Name -eq 'msedge.exe' -and $front.CommandLine -like '*127.0.0.1:4721*'
    # The ARM64 runner is behind Windows' own setup page, where the Start menu doesn't open.
    Note 'new, opened with the keyboard, its window is in front' $(if ($keys) { $inFront }) "by the keys: $keys, in front: $($front.Name)"
    Note 'new, it starts with apps alone' (-not $first.parts.creator -and -not @($first.parts.agents).Count -and $first.parts) ($first.parts | ConvertTo-Json -Compress)
    $on = Invoke-RestMethod 'http://127.0.0.1:4721/shell/parts' -Method Put -Headers $h -ContentType 'application/json' -Body '{"creator":true,"agents":{"claude-code":true}}' -TimeoutSec 30
    Note 'new, Settings turns on Creator and Claude Code' ($on.creator -and $on.agents -contains 'claude-code') ($on | ConvertTo-Json -Compress)
    Stop-Shell 4721
    Stop-Browsers
    if (-not (Wait-For 20 { try { if (Test-Path $own) { [IO.Directory]::Delete($own, $true) }; [IO.Directory]::Move($aside, $own); $true } catch { $false } })) { throw 'the data of A is not back' }
}
No-Terminal 'new'
Stop-Shell 4721
Stop-Browsers

# B: as a person opens it, from the Start menu, with the data outside AppData.
Step 'B, data outside AppData' {
    Start-Process "shell:AppsFolder\$($pkg.PackageFamilyName)!WebApps"
    if (-not (Wait-For 40 { (Listening 4721) -and (Test-Path "$own\token") })) { throw "not started: port $(Listening 4721), data $(Test-Path "$own\token")" }
    Note 'B, data outside AppData, opens from the Start menu' $true ''
    Check-Shell 'B, data outside AppData' 4721 $own $own
}
Step 'B, a webapps: link' {
    Stop-Browsers
    Start-Process 'webapps:https://apps.example.invalid/probe.webapp'
    $page = Wait-For 25 { Get-CimInstance Win32_Process | Where-Object { $_.CommandLine -like '*127.0.0.1:4721/*add=*' } | Select-Object -First 1 }
    Start-Sleep 5; Shot 'B-link'
    Note 'B, a webapps: link opens WebApps on the offer' ([bool]$page) "$($page.Name)"
}
Step 'B, a .webapp file' {
    Stop-Browsers
    $token = ([IO.File]::ReadAllText("$own\token")).Trim()
    $file = "$env:USERPROFILE\msix-probe\probe.webapp"
    Invoke-WebRequest "http://127.0.0.1:4721/shell/apps/$appId/package" -Headers @{ Authorization = "Bearer $token" } -OutFile $file -UseBasicParsing
    Start-Process $file
    $page = Wait-For 25 { Get-CimInstance Win32_Process | Where-Object { $_.CommandLine -like '*127.0.0.1:4721/*offer=*' } | Select-Object -First 1 }
    Start-Sleep 5; Shot 'B-file'
    Note 'B, a .webapp file opens WebApps on the offer' ([bool]$page) "$($page.Name)"
}
No-Terminal 'B, opening, an agent, a link and a file'

# An update comes while the window is open, waits, and is there at the next opening after the window has been closed.
Step 'update' {
    Stop-Browsers
    Stop-Shell 4721 # it counts a tab of the link above as use
    Open-Store
    if (-not (Wait-For 40 { (Listening 4721) -and (Windows-Of 4721) })) { throw 'not open' }
    $before = [IO.File]::ReadAllText("$own\token")
    $said = 'accepted'
    try { Add-AppxPackage -Path $Second -DeferRegistrationWhenPackagesAreInUse } catch { $said = ($_.Exception.Message -split "`n")[0] }
    Note 'update, with the window open' ($said -eq 'accepted' -and (Listening 4721)) "Windows: $said, still runs: $(Listening 4721), version $((Get-AppxPackage -Name WebAppsTest).Version)"
    Start-Sleep 60
    Note 'WebApps stays while its window is open' (Listening 4721) ''
    $closed = Close-Window 4721
    $at = Get-Date
    Start-Sleep 60
    $early = -not (Listening 4721)
    $ended = Wait-For 480 { -not (Listening 4721) -and -not (Shells) }
    $took = [int]((Get-Date) - $at).TotalSeconds
    Note 'WebApps closes by itself once the window has been closed' ($closed -and $ended -and -not $early) "window closed: $closed, ended: $([bool]$ended) after $took seconds"
    Open-Store
    [void](Wait-For 40 { Listening 4721 })
    $now = Wait-For 10 { $v = (Get-AppxPackage -Name WebAppsTest).Version; if ($v -eq '0.0.2.0') { $v } }
    Note 'the next opening has the update' ([bool]$now) "version $((Get-AppxPackage -Name WebAppsTest).Version)"
    $up = Wait-For 40 { Listening 4721 }
    $proc = Shells | Where-Object { $_.CommandLine -like '*serve*' } | Select-Object -First 1
    $apps = ''
    if ($up) { $apps = (Invoke-WebRequest 'http://127.0.0.1:4721/shell/apps' -Headers @{ Authorization = "Bearer $($before.Trim())" } -UseBasicParsing -TimeoutSec 20).Content }
    Note 'the update keeps the data and the apps' ($up -and $before -eq [IO.File]::ReadAllText("$own\token") -and $apps -like "*$appId*" -and $apps -like "*$keptId*") "service: $([Pkg]::Of($proc.ProcessId))"
}
No-Terminal 'update'
Stop-Shell 4721
Stop-Browsers

# The real programs, where npm puts them for a person: first their version and sign-in state.
Step 'real agents' {
    Remove-Item "$env:USERPROFILE\.local\bin\claude.exe"
    & cmd.exe /c 'npm install -g --prefix "%APPDATA%\npm" @anthropic-ai/claude-code @openai/codex >nul 2>&1'
    $r = Run $alias 'runtimes http://127.0.0.1:4721/mcp' 180
    [IO.File]::WriteAllText((Join-Path $Out 'runtimes.txt'), $r.text)
    Note 'the real Claude Code starts inside the package' ($r.text -match 'Claude Code \d') (($r.text -split "`n" | Select-String '^Claude Code') -join ' ')
    Note 'the real Codex starts inside the package' ($r.text -match 'Codex \S*\s*\S*\d') (($r.text -split "`n" | Select-String '^Codex') -join ' ')
}

No-Terminal 'real agents, found'

# Then at work on an app, each running a command. The service they think with is a stand-in on this computer.
$modelLog = "$env:USERPROFILE\msix-probe\model.jsonl"
function Asked {
    $f = [IO.File]::Open($modelLog, 'Open', 'Read', 'ReadWrite')
    try { @((New-Object IO.StreamReader $f).ReadToEnd() -split "`n" | Where-Object { $_ }) } finally { $f.Close() }
}
$claudeCode = @{ name = 'Claude Code'; runtime = 'claude-code'; sandbox = '' }
$codex = @{ name = 'Codex'; runtime = 'codex'; sandbox = 'sandbox_mode = "danger-full-access"' }
$sandboxed = foreach ($kind in 'unelevated', 'elevated') {
    @{ name = "Codex in its $kind sandbox"; runtime = 'codex'; sandbox = "sandbox_mode = `"workspace-write`"`nwindows.sandbox = `"$kind`"" }
}
function Agents-Work($label, $agents) {
    if (-not (Wait-For 40 { (Listening 4721) -and (Test-Path "$own\token") })) { throw 'not open' }
    $h = @{ Authorization = "Bearer $(([IO.File]::ReadAllText("$own\token")).Trim())" }
    $base = 'http://127.0.0.1:4721'
    [void](Invoke-RestMethod "$base/shell/parts" -Method Put -Headers $h -ContentType 'application/json' -Body '{"creator":true,"agents":{"claude-code":true,"codex":true}}' -TimeoutSec 30)
    [void](Invoke-WebRequest "$base/shell/runtimes" -Headers $h -UseBasicParsing -TimeoutSec 90)
    No-Terminal "$label, WebApps looks for the agents"
    foreach ($a in $agents) {
        $provider = "`n[model_providers.standin]`nname = `"stand-in`"`nbase_url = `"http://127.0.0.1:4790/v1`"`nwire_api = `"responses`"`n"
        [IO.File]::WriteAllText("$env:USERPROFILE\.codex\config.toml", "model = `"stand-in`"`nmodel_provider = `"standin`"`napproval_policy = `"never`"`n$($a.sandbox)`n$provider")
        $before = @(Asked).Count
        $turn = @{ app = 'shell'; runtime = $a.runtime; make = $appId; prompt = 'Run it' } | ConvertTo-Json
        try { $stream = (Invoke-WebRequest "$base/shell/turns" -Method Post -Headers $h -ContentType 'application/json' -Body $turn -UseBasicParsing -TimeoutSec 150).Content } catch { $stream = "request: $($_.Exception.Message) $($_.ErrorDetails.Message)" }
        if ($stream -is [byte[]]) { $stream = [Text.Encoding]::UTF8.GetString($stream) }
        $new = @(Asked | Select-Object -Skip $before)
        $file = "$label $($a.name)" -replace '\W+', '-'
        [IO.File]::WriteAllText((Join-Path $Out "$file.txt"), "$stream`n$($new -join "`n")")
        $ran = [bool]($new | Where-Object { $_ -like "*$($a.runtime)*" -and $_ -like '*r42*' })
        Note "$label, $($a.name) runs a command" $ran $stream.Substring([Math]::Max(0, $stream.Length - 160))
        No-Terminal "$label, $($a.name) at work"
    }
}
Step 'real agents at work' {
    New-Item -ItemType Directory -Force "$env:USERPROFILE\.claude", "$env:USERPROFILE\.codex" | Out-Null
    $settings = @{ env = @{ ANTHROPIC_BASE_URL = 'http://127.0.0.1:4790'; ANTHROPIC_API_KEY = 'stand-in'; CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC = '1' }; permissions = @{ allow = @('Bash', 'PowerShell') } }
    [IO.File]::WriteAllText("$env:USERPROFILE\.claude\settings.json", ($settings | ConvertTo-Json -Depth 5))
    # Each runs Git, a program that takes a second, and a sum, whose answer is in no request before it ran.
    $i = New-Object Diagnostics.ProcessStartInfo (Resolve-Path $Model).Path, "127.0.0.1:4790 `"$modelLog`" `"git --version; ping -n 2 127.0.0.1; echo r`$((6*7))`""
    $i.UseShellExecute = $false
    $script:service = [Diagnostics.Process]::Start($i)
    if (-not (Wait-For 20 { Listening 4790 })) { throw 'the stand-in did not start' }
    Open-Store
    Agents-Work 'Store version' (@($claudeCode, $codex) + $sandboxed)
    Shot 'agents'
}
Stop-Shell 4721
Stop-Browsers

Step 'uninstall' {
    Get-AppxPackage -Name WebAppsTest | Remove-AppxPackage
    Note 'uninstall' (-not (Get-AppxPackage -Name WebAppsTest)) ''
    Note 'uninstall keeps the data outside AppData' (Test-Path "$own\token") $own
    Note 'uninstall and the data in AppData' $null "in the package's folder: $(Test-Path "$cache\token"), in AppData itself: $(Test-Path "$local\token")"
}

# The same from the installer's two programs: the Start menu's, then the one for the command line.
Step "the installer's version, agents at work" {
    Copy-Item $Program $installed -Force
    Copy-Item $Windowed "$(Split-Path $installed)\WebApps.exe" -Force
    Start-Process "$(Split-Path $installed)\WebApps.exe" 'open -addr 127.0.0.1:4721'
    Agents-Work 'installed version' @($claudeCode, $codex)
    Stop-Shell 4721
    Stop-Browsers
    [void](Run $installed 'open -addr 127.0.0.1:4721')
    Agents-Work 'from the command line' @($claudeCode, $codex)
}
Stop-Shell 4721
Stop-Browsers
if ($service -and -not $service.HasExited) { $service.Kill() }

foreach ($log in @("$own\shell.log")) { if (Test-Path $log) { Copy-Item $log $Out } }
$results | ConvertTo-Json | Set-Content (Join-Path $Out 'results.json')
if ($env:GITHUB_STEP_SUMMARY) {
    $rows = @('| Result | Check | Detail |', '| --- | --- | --- |') + ($results | ForEach-Object { "| $($_.result) | $($_.check) | $($_.detail -replace '\|', '/') |" })
    ($rows -join "`n") + "`n" | Out-File -Append -Encoding utf8 $env:GITHUB_STEP_SUMMARY
}
$failed = @($results | Where-Object result -EQ 'FAIL')
if ($failed) { throw "failed: $($failed.check -join '; ')" }
