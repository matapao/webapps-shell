# Installs the test package for this user and records how WebApps behaves inside it. It runs on a computer made for
# the test alone, on test ports and with a stand-in for Claude Code. Every step is recorded, also after one fails.
param(
    [Parameter(Mandatory)][string]$First,
    [Parameter(Mandatory)][string]$Second,
    [Parameter(Mandatory)][string]$Probe,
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

Add-Type -AssemblyName System.Windows.Forms, System.Drawing
Add-Type @'
using System; using System.Runtime.InteropServices; using System.Text;
public static class Pkg {
  [DllImport("kernel32.dll")] static extern IntPtr OpenProcess(uint access, bool inherit, uint pid);
  [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr h);
  [DllImport("kernel32.dll", CharSet = CharSet.Unicode)] static extern int GetPackageFullName(IntPtr h, ref uint n, StringBuilder s);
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
function Stop-Shell($port) {
    foreach ($p in (Named 'webapps-shell.exe')) {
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
    $shellProc = Named 'webapps-shell.exe' | Where-Object { $_.CommandLine -like '*serve*' -and $_.CommandLine -like "*127.0.0.1:$port*" } | Select-Object -First 1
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

# A: the data where the installer's WebApps keeps it.
Step 'A, data in AppData' {
    $r = Run $alias "open -data `"$local`" -addr 127.0.0.1:4722"
    Note 'A, data in AppData, opens' ($r.code -eq 0) "exit $($r.code) $($r.text)"
    $real = if (Test-Path "$local\token") { $local } elseif (Test-Path "$cache\token") { $cache } else { throw "no data in $local or $cache" }
    Check-Shell 'A, data in AppData' 4722 $real $local
}
Stop-Shell 4722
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

# An update, while the background service runs, then as the Store forces it.
Step 'update' {
    Stop-Browsers
    $before = [IO.File]::ReadAllText("$own\token")
    $ways = @(
        @{ name = 'plain'; options = @{} },
        @{ name = 'told it may close WebApps'; options = @{ ForceApplicationShutdown = $true } },
        @{ name = 'asked to wait'; options = @{ DeferRegistrationWhenPackagesAreInUse = $true } })
    foreach ($way in $ways) {
        $options = $way.options; $said = 'accepted'
        try { Add-AppxPackage -Path $Second @options } catch { $said = ($_.Exception.Message -split "`n")[0] }
        $now = (Get-AppxPackage -Name WebAppsTest).Version
        $alive = Listening 4721
        Stop-Shell 4721
        Start-Process "shell:AppsFolder\$($pkg.PackageFamilyName)!WebApps"
        [void](Wait-For 40 { Listening 4721 })
        $later = Wait-For 10 { $v = (Get-AppxPackage -Name WebAppsTest).Version; if ($v -eq '0.0.2.0') { $v } }
        Note "update, $($way.name)" $null "Windows: $said Version at once: $now, WebApps kept running: $alive, version after closing and opening it: $((Get-AppxPackage -Name WebAppsTest).Version)"
        if ($later) { break }
    }
    Note 'the update is there once WebApps has been closed and opened' ((Get-AppxPackage -Name WebAppsTest).Version -eq '0.0.2.0') ''
    $up = Wait-For 40 { Listening 4721 }
    $proc = Named 'webapps-shell.exe' | Where-Object { $_.CommandLine -like '*serve*' } | Select-Object -First 1
    $apps = ''
    if ($up) { $apps = (Invoke-WebRequest 'http://127.0.0.1:4721/shell/apps' -Headers @{ Authorization = "Bearer $($before.Trim())" } -UseBasicParsing -TimeoutSec 20).Content }
    Note 'the update keeps the data and the apps' ($up -and $before -eq [IO.File]::ReadAllText("$own\token") -and $apps -like "*$appId*") "service: $([Pkg]::Of($proc.ProcessId))"
}
Stop-Shell 4721
Stop-Browsers

# The real programs, for their version and sign-in state alone.
Step 'real agents' {
    Remove-Item "$env:USERPROFILE\.local\bin\claude.exe"
    & cmd.exe /c 'npm install -g @anthropic-ai/claude-code @openai/codex >nul 2>&1'
    $r = Run $alias 'runtimes http://127.0.0.1:4721/mcp' 180
    [IO.File]::WriteAllText((Join-Path $Out 'runtimes.txt'), $r.text)
    Note 'the real Claude Code starts inside the package' ($r.text -match 'Claude Code \d') (($r.text -split "`n" | Select-String '^Claude Code') -join ' ')
    Note 'the real Codex starts inside the package' ($r.text -match 'Codex \S*\s*\S*\d') (($r.text -split "`n" | Select-String '^Codex') -join ' ')
}

Step 'uninstall' {
    Get-AppxPackage -Name WebAppsTest | Remove-AppxPackage
    Note 'uninstall' (-not (Get-AppxPackage -Name WebAppsTest)) ''
    Note 'uninstall keeps the data outside AppData' (Test-Path "$own\token") $own
    Note 'uninstall and the data in AppData' $null "in the package's folder: $(Test-Path "$cache\token"), in AppData itself: $(Test-Path "$local\token")"
}

foreach ($log in @("$own\shell.log")) { if (Test-Path $log) { Copy-Item $log $Out } }
$results | ConvertTo-Json | Set-Content (Join-Path $Out 'results.json')
if ($env:GITHUB_STEP_SUMMARY) {
    $rows = @('| Result | Check | Detail |', '| --- | --- | --- |') + ($results | ForEach-Object { "| $($_.result) | $($_.check) | $($_.detail -replace '\|', '/') |" })
    ($rows -join "`n") + "`n" | Out-File -Append -Encoding utf8 $env:GITHUB_STEP_SUMMARY
}
