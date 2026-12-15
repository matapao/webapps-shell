# Installer checks run without a desktop. Always check Inno's exit status,
# including on upgrades where the previous files can still be present.
param(
    [Parameter(Mandatory)][string]$Program,
    [switch]$ExpectFailure
)

$process = Start-Process -Wait -PassThru -FilePath $Program -ArgumentList '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART'
if (($process.ExitCode -ne 0) -ne $ExpectFailure.IsPresent) {
    throw "$Program exited with $($process.ExitCode)"
}
