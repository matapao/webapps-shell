# Watches this desktop for terminal windows, also minimised ones. Dot-source it, and call Start-Watch: it opens
# terminals to test the watch, and fails if the watch misses one that stays a second. One that ends at once can be
# gone before Windows has drawn it: it says how many of those it saw. Get-Terminals then gives those seen since the
# last time, and Get-OtherTerminals those the computer itself opened: started by Windows' own programs, with nothing
# of WebApps or the test between. Windows logs every program's start for this, as what opened one may have ended:
# run it as an administrator, on a computer made for the test alone.
Add-Type -IgnoreWarnings @'
using System; using System.Collections.Generic; using System.Runtime.InteropServices; using System.Text; using System.Threading;
public static class Terminals {
  delegate bool Each(IntPtr w, IntPtr p);
  [DllImport("user32.dll")] static extern bool EnumWindows(Each each, IntPtr p);
  [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr w);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetClassName(IntPtr w, StringBuilder s, int n);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetWindowText(IntPtr w, StringBuilder s, int n);
  [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr w, out uint pid);
  [DllImport("winmm.dll")] static extern uint timeBeginPeriod(uint ms);
  static HashSet<IntPtr> open = new HashSet<IntPtr>();
  public class Terminal { public DateTime At; public uint Pid; public string Title; }
  static readonly List<Terminal> seen = new List<Terminal>();
  [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)] struct Entry {
    public uint size, usage, pid; public IntPtr heap; public uint module, threads, parent; public int priority; public uint flags;
    [MarshalAs(UnmanagedType.ByValTStr, SizeConst = 260)] public string name;
  }
  [DllImport("kernel32.dll")] static extern IntPtr CreateToolhelp32Snapshot(uint what, uint pid);
  [DllImport("kernel32.dll", CharSet = CharSet.Unicode)] static extern bool Process32FirstW(IntPtr h, ref Entry e);
  [DllImport("kernel32.dll", CharSet = CharSet.Unicode)] static extern bool Process32NextW(IntPtr h, ref Entry e);
  [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr h);
  // The program and those that started it, the nearest first, as far back as they still run.
  public static string[] Line(uint pid) {
    var all = new Dictionary<uint, Entry>(); var line = new List<string>();
    IntPtr h = CreateToolhelp32Snapshot(2, 0);
    var e = new Entry(); e.size = (uint)Marshal.SizeOf(typeof(Entry));
    for (bool more = Process32FirstW(h, ref e); more; more = Process32NextW(h, ref e)) all[e.pid] = e;
    CloseHandle(h);
    while (line.Count < 20 && pid != 0 && all.TryGetValue(pid, out e)) { line.Add(e.name.ToLowerInvariant()); pid = e.parent; }
    return line.ToArray();
  }
  static int count;
  static void Saw(IntPtr w) {
    uint pid; GetWindowThreadProcessId(w, out pid);
    var title = new StringBuilder(300); GetWindowText(w, title, 300);
    lock (seen) seen.Add(new Terminal { At = DateTime.Now, Pid = pid, Title = title.ToString() });
  }
  static void Look(bool first) {
    var now = new HashSet<IntPtr>();
    EnumWindows((w, p) => {
      var kind = new StringBuilder(64); GetClassName(w, kind, 64);
      string k = kind.ToString();
      if ((k == "ConsoleWindowClass" || k == "CASCADIA_HOSTING_WINDOW_CLASS") && IsWindowVisible(w)) {
        now.Add(w);
        if (!first && !open.Contains(w)) Saw(w);
      }
      return true;
    }, IntPtr.Zero);
    open = now; count = now.Count;
  }
  public static int Open { get { return count; } }
  public static void Watch() {
    timeBeginPeriod(1); // else a short sleep takes 16 ms
    Look(true);
    var t = new Thread(() => { while (true) { Look(false); Thread.Sleep(3); } });
    t.IsBackground = true; t.Priority = ThreadPriority.Highest; t.Start();
  }
  public static Terminal[] Take() { lock (seen) { var all = seen.ToArray(); seen.Clear(); return all; } }
}
'@

$hosts = 'conhost.exe', 'openconsole.exe', 'windowsterminal.exe'
$ours = 'webapps.exe', 'webapps-shell.exe', 'claude.exe', 'codex.exe', 'node.exe', 'msedge.exe', 'chrome.exe', 'powershell.exe', 'pwsh.exe'
$theirs = New-Object Collections.Generic.List[string]
# The program and those that started it, the nearest first, from the log, and from where the log begins, what still runs.
function Get-Line($id, $at) {
    $until = (Get-Date).AddSeconds(10)
    do { # the log can be a moment behind
        $starts = @(Get-WinEvent -FilterHashtable @{ LogName = 'Security'; Id = 4688; StartTime = $began } -ErrorAction SilentlyContinue)
        $logged = $starts | Where-Object { [uint32]$_.Properties[4].Value -eq $id -and $_.TimeCreated -le $at } | Select-Object -First 1
        if (-not $logged) { Start-Sleep -Milliseconds 250 }
    } until ($logged -or (Get-Date) -gt $until)
    $line = @(); $commands = @(); $parent = $null
    while ($line.Count -lt 20) {
        $start = $starts | Where-Object { [uint32]$_.Properties[4].Value -eq $id -and $_.TimeCreated -le $at } | Select-Object -First 1
        if (-not $start) { break }
        $line += (Split-Path -Leaf $start.Properties[5].Value).ToLowerInvariant()
        $commands += $start.Properties[8].Value
        $id = [uint32]$start.Properties[7].Value; $at = $start.TimeCreated; $parent = $start.Properties[13].Value
    }
    $running = @([Terminals]::Line($id))
    if ($running) { $line += $running } elseif ($parent) { $line += (Split-Path -Leaf $parent).ToLowerInvariant() }
    @{ Line = $line; Commands = $commands }
}
# Windows Terminal says nothing of whose window it shows, and a line that breaks off could be anyone's: both count.
function Get-Terminals {
    foreach ($seen in [Terminals]::Take()) {
        $from = Get-Line $seen.Pid $seen.At
        $line = $from.Line
        $about = "$($seen.At.ToString('HH:mm:ss.fff')) '$($seen.Title)' of $($line -join ' < ') ($($from.Commands -join ' < '))"
        $computers = $line.Count -gt 1 -and $line[0] -notin $hosts -and -not ($line | Where-Object { $_ -in $ours }) -and
            ($line | Where-Object { $_ -in 'services.exe', 'explorer.exe', 'wininit.exe' })
        if ($computers) { $theirs.Add($about) } else { $about }
    }
}
function Get-OtherTerminals { $theirs.ToArray(); $theirs.Clear() }

function Open-Test($style, $arguments) {
    Start-Process cmd.exe $arguments -WindowStyle $style -Wait
    Start-Sleep -Milliseconds 500
    Get-Terminals
}
function Start-Watch {
    $script:began = Get-Date
    & auditpol.exe /set /subcategory:'{0CCE922B-69AE-11D9-BED3-505054503030}' /success:enable | Out-Null # starts of programs
    if ($LASTEXITCODE) { throw "Windows does not log what starts: $LASTEXITCODE" }
    $policy = 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System\Audit'
    New-Item $policy -Force | Out-Null
    Set-ItemProperty $policy ProcessCreationIncludeCmdLine_Enabled 1
    [Terminals]::Watch()
    foreach ($style in 'Normal', 'Minimized') {
        $seen = Open-Test $style '/c ping -n 2 127.0.0.1'
        if (-not $seen) { throw "the watch missed a terminal ($style) that was there" }
        $short = @(1..5 | Where-Object { Open-Test $style '/c exit' }).Count
        "The watch saw the $style terminal opened to test it, and $short of 5 that ended at once: $seen"
    }
    Start-Sleep 1
    Get-Terminals | Out-Null
}
