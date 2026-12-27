# Runs an AL-Go for GitHub build on a BCDock environment. Dot-sourced by the one file in your repo,
# .AL-Go/PipelineInitialize.ps1, which AL-Go calls at the start of its pipeline (Run-AlPipeline).
#
# With bcAuthContext and environment set and a compiler folder in use, Run-AlPipeline creates no container
# and runs tests with its own test runner against the URL in $environment. This script sets those two and
# points the steps that would need a container or a full Business Central artifact at BCDock.
$ErrorActionPreference = 'Stop'
Import-Module (Join-Path $PSScriptRoot 'BCDock.AlGo.psm1') -Force -Global -DisableNameChecking

# Run-AlPipeline's own scope: the nearest one that has all of these.
$bcdockNames = 'environment', 'bcAuthContext', 'useCompilerFolder', 'baseFolder', 'additionalCountries',
    'NewBcCompilerFolder', 'RemoveBcCompilerFolder', 'PublishBcContainerApp', 'ImportTestToolkitToBcContainer', 'InstallMissingDependencies'
$bcdockScope = 0
for ($i = 1; $i -lt 20 -and -not $bcdockScope; $i++) {
    try { $null = Get-Variable -Name $bcdockNames -Scope $i -ErrorAction Stop; $bcdockScope = $i } catch { }
}
if (-not $bcdockScope) { throw 'BCDock: this AL-Go version changed how its pipeline works. See https://docs.bcdock.io/guides/al-go/' }
if (-not (Get-Variable useCompilerFolder -Scope $bcdockScope -ValueOnly)) { throw 'BCDock: set "useCompilerFolder": true in .AL-Go/settings.json.' }
# For each additional country AL-Go drops the compiler folder, and with it the environment, and makes no new one.
if (@(Get-Variable additionalCountries -Scope $bcdockScope -ValueOnly | Where-Object { $_ })) {
    throw 'BCDock: the additionalCountries setting is not supported. Remove it, or build each country as its own AL-Go project.'
}

$bcdockFolders = foreach ($n in 'appFolders', 'testFolders', 'bcptTestFolders') { Get-Variable $n -Scope $bcdockScope -ValueOnly -ErrorAction SilentlyContinue }
Initialize-BcDockBuild `
    -EnvironmentVariable (Get-Variable environment -Scope $bcdockScope) `
    -BaseFolder (Get-Variable baseFolder -Scope $bcdockScope -ValueOnly) `
    -Folders @($bcdockFolders | ForEach-Object { "$_".Split(',') } | ForEach-Object { $_.Trim() } | Where-Object { $_ }) `
    -Feeds @($bcContainerHelperConfig.TrustedNuGetFeeds | Where-Object { $_ })

Set-Variable bcAuthContext -Scope $bcdockScope -Value $global:BcDock.AuthContext
Set-Variable NewBcCompilerFolder -Scope $bcdockScope -Value { Param([Hashtable] $parameters) New-BcDockCompilerFolder $parameters }
Set-Variable RemoveBcCompilerFolder -Scope $bcdockScope -Value { Param([Hashtable] $parameters) Remove-BcDockCompilerFolder $parameters }
Set-Variable PublishBcContainerApp -Scope $bcdockScope -Value { Param([Hashtable] $parameters) Publish-BcDockApps $parameters }
Set-Variable InstallMissingDependencies -Scope $bcdockScope -Value { Param([Hashtable] $parameters) Install-BcDockDependencies $parameters }
Set-Variable ImportTestToolkitToBcContainer -Scope $bcdockScope -Value { Param([Hashtable] $parameters) Write-Host 'BCDock: the test framework is part of the environment; nothing to import.' }
