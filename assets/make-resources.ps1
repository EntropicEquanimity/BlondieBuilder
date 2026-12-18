# Rebuilds cmd/blondiebuilder/rsrc_windows_amd64.syso (the exe's icon and version details) from
# blondiebuilder.rc and blondiebuilder.ico, with the Windows SDK's rc.exe and the repo's tools/res2syso.
# Only needed after changing the icon or version; the .syso is committed, so normal builds don't need the SDK.
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot
$kits = Join-Path ${env:ProgramFiles(x86)} 'Windows Kits\10\bin'
$rc = Get-ChildItem $kits -Recurse -Filter rc.exe | Where-Object { $_.Directory.Name -eq 'x64' } | Sort-Object FullName -Descending | Select-Object -First 1
if (-not $rc) { throw "Needs the Windows SDK (rc.exe), for example from the Visual Studio installer." }
& $rc.FullName /nologo /fo blondiebuilder.res blondiebuilder.rc
Push-Location ..
try { go run ./tools/res2syso assets\blondiebuilder.res cmd\blondiebuilder\rsrc_windows_amd64.syso } finally { Pop-Location }
Remove-Item blondiebuilder.res
