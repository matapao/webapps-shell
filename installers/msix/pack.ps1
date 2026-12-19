# Packs webapps-shell.exe as an MSIX with the Windows SDK. With -Sign, it signs with a certificate made for
# this run and trusted on this computer alone: for tests. The Store signs what it distributes.
param(
    [Parameter(Mandatory)][string]$Program,
    [Parameter(Mandatory)][string]$Output,
    [Parameter(Mandatory)][ValidateSet('x64', 'arm64')][string]$Arch,
    [string]$Version = '0.0.1.0',
    [string]$Name = 'WebAppsTest',
    [string]$Publisher = 'CN=WebApps MSIX test',
    [string]$PublisherName = 'WebApps MSIX test',
    [string]$Arguments = '',
    [switch]$Sign
)
$ErrorActionPreference = 'Stop'

function Tool($name) {
    $bin = "${env:ProgramFiles(x86)}\Windows Kits\10\bin"
    $native = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'x64' }
    foreach ($a in @($native, 'x64')) {
        $found = Get-ChildItem "$bin\10.*\$a\$name" -ErrorAction SilentlyContinue | Sort-Object FullName | Select-Object -Last 1
        if ($found) { return $found.FullName }
    }
    throw "no $name in the Windows SDK"
}

$stage = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid())
New-Item -ItemType Directory -Path "$stage\Assets" | Out-Null
try {
    Copy-Item $Program "$stage\webapps-shell.exe"
    # The same program marked as a windowed one, for the Start menu, links and files: Windows opens a console
    # window for a command-line one. The mark is the Subsystem of the PE header: 3 is a console, 2 a window.
    $bytes = [IO.File]::ReadAllBytes("$stage\webapps-shell.exe")
    $subsystem = [BitConverter]::ToInt32($bytes, 0x3C) + 0x5C
    if ([BitConverter]::ToUInt16($bytes, $subsystem) -ne 3) { throw "$Program is not a command-line program" }
    $bytes[$subsystem] = 2
    [IO.File]::WriteAllBytes("$stage\WebApps.exe", $bytes)
    Add-Type -AssemblyName System.Drawing
    $icon = [Drawing.Image]::FromFile((Resolve-Path "$PSScriptRoot\..\icon\icon-256.png"))
    foreach ($logo in @{ StoreLogo = 50; Square150x150Logo = 150; Square44x44Logo = 44 }.GetEnumerator()) {
        $image = New-Object Drawing.Bitmap $logo.Value, $logo.Value
        $canvas = [Drawing.Graphics]::FromImage($image)
        $canvas.InterpolationMode = 'HighQualityBicubic'
        $canvas.DrawImage($icon, 0, 0, $logo.Value, $logo.Value)
        $image.Save("$stage\Assets\$($logo.Key).png", [Drawing.Imaging.ImageFormat]::Png)
        $canvas.Dispose(); $image.Dispose()
    }
    $icon.Dispose()
    if ($Arguments) { $Arguments = " $Arguments" }
    $manifest = [IO.File]::ReadAllText("$PSScriptRoot\AppxManifest.xml")
    $values = @{ NAME = $Name; PUBLISHER = $Publisher; PUBLISHER_NAME = $PublisherName; VERSION = $Version; ARCH = $Arch; ARGS = $Arguments }
    foreach ($v in $values.GetEnumerator()) {
        $manifest = $manifest.Replace("@$($v.Key)@", [Security.SecurityElement]::Escape($v.Value))
    }
    [IO.File]::WriteAllText("$stage\AppxManifest.xml", $manifest)
    & (Tool 'makeappx.exe') pack /o /d $stage /p $Output
    if ($LASTEXITCODE) { throw "makeappx: $LASTEXITCODE" }
    if ($Sign) {
        $cert = Get-ChildItem Cert:\CurrentUser\My | Where-Object Subject -EQ $Publisher | Select-Object -First 1
        if (-not $cert) {
            $cert = New-SelfSignedCertificate -Type Custom -Subject $Publisher -KeyUsage DigitalSignature `
                -CertStoreLocation Cert:\CurrentUser\My -NotAfter (Get-Date).AddDays(2) `
                -TextExtension @('2.5.29.37={text}1.3.6.1.5.5.7.3.3', '2.5.29.19={text}')
            $store = New-Object Security.Cryptography.X509Certificates.X509Store 'TrustedPeople', 'LocalMachine'
            $store.Open('ReadWrite')
            $public = New-Object Security.Cryptography.X509Certificates.X509Certificate2 (, $cert.Export('Cert'))
            $store.Add($public)
            $store.Close()
        }
        & (Tool 'signtool.exe') sign /fd SHA256 /sha1 $cert.Thumbprint $Output
        if ($LASTEXITCODE) { throw "signtool: $LASTEXITCODE" }
    }
} finally {
    Remove-Item -Recurse -Force $stage
}
