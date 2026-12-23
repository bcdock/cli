# The steps of an AL-Go for GitHub build that run on BCDock. Loaded by Start.ps1; the public guide is
# https://docs.bcdock.io/guides/al-go/. Everything runs in Run-AlPipeline's process, so the build's state is
# kept in $global:BcDock.
Set-StrictMode -Version 3.0
Add-Type -AssemblyName System.IO.Compression, System.IO.Compression.FileSystem

function Invoke-BcDock {
    $out = & bcdock @args
    if ($LASTEXITCODE -ne 0) { throw "BCDock: bcdock $($args[0..1] -join ' ') failed (exit $LASTEXITCODE). The lines above say why." }
    return $out
}

function Hide-BcDockSecret {
    param([string] $Value)
    if ($Value -and $env:GITHUB_ACTIONS) { Write-Host "::add-mask::$Value" }
}

# The API key: AL-Go hands the build job every secret its settings name, as JSON with base64 values.
# BCDOCK_TOKEN is one of them because the trustedNuGetFeeds entry names it as authTokenSecret.
function Set-BcDockToken {
    if ($env:BCDOCK_TOKEN) { return }
    $all = if ($env:Secrets) { $env:Secrets | ConvertFrom-Json } else { $null }
    $value = if ($all -and $all.PSObject.Properties['BCDOCK_TOKEN']) { $all.BCDOCK_TOKEN } else { '' }
    if (-not $value) {
        throw 'BCDock: BCDOCK_TOKEN did not reach the build. Add your BCDock API key as a repo secret named BCDOCK_TOKEN, and the BCDock entry under trustedNuGetFeeds in .github/AL-Go-Settings.json.'
    }
    $env:BCDOCK_TOKEN = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($value))
    Hide-BcDockSecret $env:BCDOCK_TOKEN
}

function Initialize-BcDockBuild {
    param([Parameter(Mandatory)] $EnvironmentVariable, [Parameter(Mandatory)][string] $BaseFolder, [string[]] $Folders = @(), $Feeds = @())
    Set-BcDockToken
    $global:BcDock = @{
        Pending     = 'https://pending.bcdock.invalid'
        Environment = $EnvironmentVariable   # the variable itself: setting its Value sets it in Run-AlPipeline
        AuthContext = @{ Username = 'admin'; Password = (ConvertTo-SecureString 'pending' -AsPlainText -Force) }
        BaseFolder  = $BaseFolder
        Folders     = $Folders
        Feeds       = @($Feeds)
        EnvId       = $null
        EnvName     = $null
        BcVersion   = $null
        Symbols     = $null
        Published   = @{}
        Warmup      = $null
    }
    $EnvironmentVariable.Value = $global:BcDock.Pending
}

# AL-Go's artifact URL (.../{sandbox|onprem}/{version}/{country}) as what env create needs. AL-Go has
# resolved "28.5/au/latest" to Microsoft's newest build, which BCDock may not have ready yet, so the env is
# asked for by major.minor and BCDock picks its own newest.
function ConvertFrom-ArtifactUrl {
    param([Parameter(Mandatory)][string] $ArtifactUrl)
    $path = ([Uri]($ArtifactUrl.Split('?')[0])).AbsolutePath.Trim('/').Split('/')
    if ($path.Count -lt 3) { throw "BCDock: unrecognised artifact URL: $ArtifactUrl" }
    $type, $version, $country = $path[-3..-1]
    $parts = $version.Split('.')
    if ([int]$parts[0] -lt 28) { throw "BCDock: BC $version is not supported. AL-Go builds on BCDock need Business Central 28 or later." }
    return [pscustomobject]@{ Type = $type.ToLowerInvariant(); MajorMinor = ($parts[0..1] -join '.'); Country = $country.ToLowerInvariant() }
}

# app.json of every app this AL-Go project builds. Folders may use wildcards and may point outside the project.
function Get-BcDockProjectApps {
    $files = @(foreach ($f in $global:BcDock.Folders) {
        $path = if ([IO.Path]::IsPathRooted($f)) { $f } else { Join-Path $global:BcDock.BaseFolder $f }
        Get-ChildItem (Join-Path $path 'app.json') -ErrorAction SilentlyContinue
    })
    if (-not $files) { $files = @(Get-ChildItem $global:BcDock.BaseFolder -Recurse -Filter app.json) }
    return @($files | ForEach-Object { Get-Content $_.FullName -Raw | ConvertFrom-Json })
}

# Microsoft's symbols for these apps (app.json objects or Get-AppManifest results), and everything those
# depend on, from the env into the compiler folder.
function Save-BcDockSymbols {
    param([Parameter(Mandatory)] $Apps)
    $selection = @{ dependencies = @($Apps | ForEach-Object { if ($_.PSObject.Properties['dependencies']) { $_.dependencies } } |
        Where-Object { $_ -and $_.publisher -eq 'Microsoft' } | Sort-Object { "$($_.name)" } -Unique) }
    foreach ($k in 'application', 'platform') {
        # The lowest one asked for: the env serves its own version for anything at or below it.
        $v = @($Apps | ForEach-Object { if ($_.PSObject.Properties[$k] -and $_.$k) { [Version]$_.$k } } | Sort-Object)
        if ($v) { $selection[$k] = "$($v[0])" }
    }
    $file = Join-Path ([IO.Path]::GetTempPath()) "bcdock-symbols-$([guid]::NewGuid().ToString('N')).json"
    ConvertTo-Json -InputObject $selection -Depth 5 | Set-Content $file
    try { Invoke-BcDock env download-symbols $global:BcDock.EnvId --app-json $file --out-dir $global:BcDock.Symbols | Out-Host }
    finally { Remove-Item $file -Force }
}

# AL-Go "create the compiler folder": create the build's env and lay the folder out from it.
function New-BcDockCompilerFolder {
    param([Parameter(Mandatory)][Hashtable] $Parameters)
    $artifact = ConvertFrom-ArtifactUrl $Parameters.artifactUrl
    $clock = [Diagnostics.Stopwatch]::StartNew()

    # The env goes to your company's default region, unless BCDOCK_REGION names another.
    $region = $env:BCDOCK_REGION
    if (-not $region) {
        $me = & bcdock me show --output json
        if ($LASTEXITCODE -ne 0) { throw "BCDock: could not read your account with BCDOCK_TOKEN (exit $LASTEXITCODE). Check the BCDOCK_TOKEN repo secret." }
        $region = ($me -join "`n" | ConvertFrom-Json).azureRegion
    }
    if (-not $region) { throw 'BCDock: no region for the build environment. Set your company default region (bcdock companies set-location <country> --region <azure-region>).' }

    # Every build job of a run creates its own env: one per AL-Go project and build mode.
    $run = if ($env:GITHUB_RUN_ID) { "$($env:GITHUB_RUN_ID)-$($env:GITHUB_RUN_ATTEMPT)" } else { 'local' }
    $name = "algo-$run-$([guid]::NewGuid().ToString('N').Substring(0, 6))"
    $typeArgs = @()
    if ($artifact.Type -eq 'onprem') { $typeArgs = @('--type', 'onprem') }
    Write-Host "BCDock: creating environment $name (BC $($artifact.MajorMinor) $($artifact.Country), $region)"
    if (-not ('BcDockCancel' -as [type])) { Add-Type -Path (Join-Path $PSScriptRoot 'Cancel.cs') }
    [BcDockCancel]::Watch((Get-Command bcdock -CommandType Application | Select-Object -First 1).Source, $name)
    $global:BcDock.EnvName = $name
    try {
        $created = Invoke-BcDock env create --name $name --version $artifact.MajorMinor --country $artifact.Country --region $region @typeArgs --output json | ConvertFrom-Json
        $global:BcDock.EnvId = $created.id
    }
    catch {
        Write-Host $_.Exception.Message
        Remove-BcDockUnconfirmedEnvironment
        throw
    }

    # AL-Go only removes a compiler folder it was given, so a failure in here deletes the env itself.
    try {
        Invoke-BcDock env wait $created.id --status running --timeout 45m | Out-Host
        $e = Invoke-BcDock env get $created.id --output json | ConvertFrom-Json
        $creds = Invoke-BcDock env credentials $created.id --output json | ConvertFrom-Json
        Hide-BcDockSecret $creds.password
        Write-Host "BCDock: environment running after $([int]$clock.Elapsed.TotalSeconds) s (BC $($e.bcVersion))"
        $global:BcDock.BcVersion = $e.bcVersion
        $global:BcDock.Environment.Value = [string]$e.webClientUrl
        if ($creds.username) { $global:BcDock.AuthContext.Username = $creds.username }
        $global:BcDock.AuthContext.Password = ConvertTo-SecureString $creds.password -AsPlainText -Force

        $folder = Join-Path ([IO.Path]::GetTempPath()) "bcdock-compiler-$($created.id)"
        $global:BcDock.Symbols = Join-Path $folder 'symbols'
        # The compile names the last three as assembly folders and fails when one is missing. They stay empty.
        foreach ($d in 'symbols', 'compiler', 'dlls/Test Assemblies', 'dlls/OpenXML', 'dlls/Service', 'dlls/Mock Assemblies') {
            New-Item -ItemType Directory -Force (Join-Path $folder $d) | Out-Null
        }
        Save-BcDockTestClient -PlatformUrl ($Parameters.artifactUrl.Split('?')[0] -replace '/[^/]+$', '/platform') -Folder (Join-Path $folder 'dlls/Test Assemblies')
        try { Start-BcDockWarmup -WebClientUrl $e.webClientUrl -TestClient (Join-Path $folder 'dlls/Test Assemblies') }
        catch { Write-Host "BCDock: warm-up session not started, the first test will be slower: $($_.Exception.Message)" }
        Save-BcDockCompiler -Url "$($e.downloadsUrl.TrimEnd('/'))/ALLanguage.vsix" -Folder (Join-Path $folder 'compiler')
        Save-BcDockSymbols -Apps (Get-BcDockProjectApps)
        Write-Host "BCDock: compiler folder ready after $([int]$clock.Elapsed.TotalSeconds) s"
    }
    catch {
        Write-Host $_.Exception.Message
        Remove-BcDockEnvironment
        throw
    }
    return $folder
}

# The AL compiler and the code cops the env's own Business Central version ships with.
function Save-BcDockCompiler {
    param([Parameter(Mandatory)][string] $Url, [Parameter(Mandatory)][string] $Folder)
    $vsix = "$Folder.zip"
    Invoke-WebRequest $Url -OutFile $vsix -UseBasicParsing
    [IO.Compression.ZipFile]::ExtractToDirectory($vsix, $Folder)
    Remove-Item $vsix
    # BC 28 ships a Linux alc and altool, which need exec bits (a vsix carries none). BC 29 ships only the
    # .NET dlls, which AL-Go runs with dotnet.
    $bin = Join-Path $Folder 'extension/bin'
    if (Test-Path "$bin/linux/alc") {
        & chmod +x "$bin/linux/alc" "$bin/linux/altool"
        if ($LASTEXITCODE -ne 0) { throw 'BCDock: could not make the AL compiler executable.' }
    }
    elseif (-not (Test-Path "$bin/alc.dll")) { throw 'BCDock: no AL compiler in the environment''s AL Language extension.' }
}

# The two files Microsoft's test client needs, read out of the public Business Central platform artifact
# with range requests: about 5 MB instead of the whole file, which is over 1 GB.
function Save-BcDockTestClient {
    param([Parameter(Mandatory)][string] $PlatformUrl, [Parameter(Mandatory)][string] $Folder)
    if (-not ('BcDockRangeStream' -as [type])) { Add-Type -Path (Join-Path $PSScriptRoot 'RangeStream.cs') }
    $zip = [IO.Compression.ZipArchive]::new([BcDockRangeStream]::new($PlatformUrl))
    try {
        foreach ($entry in $zip.Entries) {
            $path = $entry.FullName.Replace('\', '/')
            if ($path -in 'Test Assemblies/Newtonsoft.Json.dll', 'Test Assemblies/Microsoft.Dynamics.Framework.UI.Client.dll') {
                [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, (Join-Path $Folder $path.Split('/')[-1]), $true)
            }
        }
    }
    finally { $zip.Dispose() }
    if (@(Get-ChildItem $Folder).Count -ne 2) { throw "BCDock: Microsoft's test client is not in $PlatformUrl" }
}

# Business Central is slow to open the first web client session of a new env, and AL-Go's test runner needs
# one. Opening one here, beside the compile, makes the test step about 25 s shorter (98 to 72 s measured);
# publishing the apps undoes the rest. It runs in a process of its own, with the test client of the
# BcContainerHelper that AL-Go loaded. It only saves time: a failure is logged.
function Start-BcDockWarmup {
    param([Parameter(Mandatory)][string] $WebClientUrl, [Parameter(Mandatory)][string] $TestClient)
    $helper = Get-Module BcContainerHelper | Select-Object -First 1
    if (-not $helper) { throw 'BcContainerHelper is not loaded' }
    $url = [UriBuilder]$WebClientUrl
    $url.Path = $url.Path.TrimEnd('/') + '/cs'
    $auth = $global:BcDock.AuthContext
    # Job arguments travel over the job's input, not its command line.
    $global:BcDock.Warmup = Start-Job -ArgumentList "$($helper.ModuleBase)", $TestClient, $url.Uri.AbsoluteUri, $auth.Username, ([Net.NetworkCredential]::new('', $auth.Password).Password) -ScriptBlock {
        param($helper, $client, $url, $user, $password)
        $ErrorActionPreference = 'Stop'
        $clock = [Diagnostics.Stopwatch]::StartNew()
        . (Join-Path $helper 'AppHandling/PsTestFunctions.ps1') -clientDllPath (Join-Path $client 'Microsoft.Dynamics.Framework.UI.Client.dll') -newtonSoftDllPath (Join-Path $client 'Newtonsoft.Json.dll')
        $context = New-ClientContext -serviceUrl $url -credential ([pscredential]::new($user, (ConvertTo-SecureString $password -AsPlainText -Force)))
        try { if (-not $context.OpenForm(130455)) { throw 'the test page did not open' } } finally { $context.Dispose() }
        "opened the test page in $([int]$clock.Elapsed.TotalSeconds) s"
    }
}

function Stop-BcDockWarmup {
    $job = $global:BcDock.Warmup
    if (-not $job) { return }
    $global:BcDock.Warmup = $null
    $state = $job.State
    $said = @(Receive-Job $job -ErrorAction SilentlyContinue -ErrorVariable failed 6>$null) + @($failed | ForEach-Object { "$_" }) | Where-Object { $_ } | Select-Object -Last 1
    Write-Host "BCDock: warm-up session: $($state.ToString().ToLowerInvariant())$(if ($said) { ", $said" })"
    Remove-Job $job -Force
}

# AL-Go removes the compiler folder at the end of every build, failed ones included: delete the env here.
function Remove-BcDockCompilerFolder {
    param([Parameter(Mandatory)][Hashtable] $Parameters)
    try { Remove-BcDockEnvironment }
    finally { Remove-Item $Parameters.compilerFolder -Recurse -Force -ErrorAction SilentlyContinue }
}

function Remove-BcDockEnvironment {
    Stop-BcDockWarmup
    if (-not $global:BcDock.EnvId) { return }
    Write-Host "BCDock: deleting environment $($global:BcDock.EnvName)"
    & bcdock env delete $global:BcDock.EnvId --force --wait | Out-Host
    if ($LASTEXITCODE -ne 0) {
        throw "BCDock: could not delete environment $($global:BcDock.EnvName) (exit $LASTEXITCODE). It keeps billing until you delete it: bcdock env delete $($global:BcDock.EnvName)"
    }
    [BcDockCancel]::Stop()
    $global:BcDock.EnvId = $null
    $global:BcDock.Environment.Value = $global:BcDock.Pending
}

# "env create" failed, but BCDock may have accepted the request: a timeout or a dropped connection looks the
# same from here. The name belongs to this build alone, so delete whatever has it. "Not found" (exit 5) is asked
# three times, because the request can still be on its way.
function Remove-BcDockUnconfirmedEnvironment {
    $name = $global:BcDock.EnvName
    Write-Host "BCDock: making sure environment $name was not created after all"
    for ($try = 1; $try -le 3; $try++) {
        if ($try -gt 1) { Start-Sleep -Seconds 5 }
        & bcdock env delete $name --force --wait | Out-Host
        $exit = $LASTEXITCODE
        if ($exit -eq 0) { Write-Host "BCDock: environment $name had been created and is deleted"; break }
    }
    if ($exit -in 0, 5) { [BcDockCancel]::Stop(); return }
    Write-Host "BCDock: could not check environment $name (exit $exit). If 'bcdock env list' shows it, it keeps billing until you delete it: bcdock env delete $name"
}

# AL-Go "publish apps". Microsoft's apps are already in the env, which refuses them. An app installed as a
# dependency earlier in this build is not published twice.
function Publish-BcDockApps {
    param([Parameter(Mandatory)][Hashtable] $Parameters)
    foreach ($app in @($Parameters.appFile)) {
        if (-not $app) { continue }
        $m = Get-AppManifest -AppFile $app
        if ($m.publisher -eq 'Microsoft') { Write-Host "BCDock: $($m.name) is part of the environment; not published"; continue }
        if ($global:BcDock.Published["$($m.id)"] -eq $m.version) { Write-Host "BCDock: $($m.name) $($m.version) is already published"; continue }
        Write-Host "BCDock: publishing $($m.name) $($m.version)"
        Invoke-BcDock env publish $global:BcDock.EnvId $app --tenant default | Out-Host
        $global:BcDock.Published["$($m.id)"] = $m.version
    }
}

# AL-Go "install the dependencies that are missing", listed as "<appId>:<Publisher>_<Name>_<Version>.app".
# Microsoft's come with the env. Any other, and every non-Microsoft app it needs, comes from the repo's
# trustedNuGetFeeds. All are resolved before anything is published; each is then published in dependency
# order and put in the compiler folder with the Microsoft symbols it needs.
function Install-BcDockDependencies {
    param([Parameter(Mandatory)][Hashtable] $Parameters)
    $others = @()
    foreach ($dependency in @($Parameters['missingDependencies'])) {
        if (-not $dependency) { continue }
        $appId, $appFile = $dependency -split ':', 2
        if ($appFile -like 'Microsoft_*') { continue }
        $base = [IO.Path]::GetFileNameWithoutExtension($appFile)
        $others += [pscustomobject]@{ AppId = $appId; Name = $base; MinVersion = [Version]($base.Substring($base.LastIndexOf('_') + 1)) }
    }
    if (-not $others) { return }

    $feeds = @(foreach ($f in $global:BcDock.Feeds) {
        # The entry that carries the API key to the build is not a package feed.
        if ($f.PSObject.Properties['authTokenSecret'] -and $f.authTokenSecret -eq 'BCDOCK_TOKEN') { continue }
        if ($f.PSObject.Properties['Token'] -and $f.Token) { Write-Host "BCDock: skipping NuGet feed $($f.url): feeds that need a token are not supported yet"; continue }
        try { Get-BcDockNuGetFeed -Url $f.url }
        catch { Write-Host "BCDock: cannot read NuGet feed $($f.url): $($_.Exception.Message)" }
    })
    Write-Host "BCDock: looking for $(($others | ForEach-Object { $_.Name }) -join ', ') in $($feeds.Count) NuGet feed(s)"
    $plan = @(Resolve-BcDockNuGetApps -Feeds $feeds -Dependencies $others -EnvVersion ([Version]$global:BcDock.BcVersion))

    $work = Join-Path ([IO.Path]::GetTempPath()) "bcdock-deps-$([guid]::NewGuid().ToString('N'))"
    New-Item -ItemType Directory -Force $work | Out-Null
    try {
        $files = @(foreach ($package in $plan) { Save-BcDockNuGetApp -Package $package -Folder $work })
        Publish-BcDockApps @{ appFile = $files }
        Save-BcDockSymbols -Apps @($files | ForEach-Object { Get-AppManifest -AppFile $_ })
        Copy-Item $files $global:BcDock.Symbols -Force
        if ($Parameters['CopyInstalledAppsToFolder']) {
            New-Item -ItemType Directory -Force $Parameters['CopyInstalledAppsToFolder'] | Out-Null
            Copy-Item $files $Parameters['CopyInstalledAppsToFolder'] -Force
        }
    }
    finally { Remove-Item $work -Recurse -Force -ErrorAction SilentlyContinue }
}

# The text of one entry inside a .app, or $null if it has none. A .app is a NAVX header (its length at
# offset 4) followed by a zip.
function Read-AppEntryText {
    param([Parameter(Mandatory)][string] $AppFile, [Parameter(Mandatory)][string] $EntryName)
    $bytes = [System.IO.File]::ReadAllBytes($AppFile)
    if ([System.Text.Encoding]::ASCII.GetString($bytes, 0, 4) -ne 'NAVX') { throw "$AppFile is not a NAVX .app" }
    $headerLength = [BitConverter]::ToInt32($bytes, 4)
    $zipStream = [System.IO.MemoryStream]::new($bytes, $headerLength, $bytes.Length - $headerLength)
    $zip = [System.IO.Compression.ZipArchive]::new($zipStream, [System.IO.Compression.ZipArchiveMode]::Read)
    try {
        $entry = $zip.GetEntry($EntryName)
        if (-not $entry) { return $null }
        $reader = [System.IO.StreamReader]::new($entry.Open(), [System.Text.Encoding]::UTF8)
        try { return $reader.ReadToEnd().TrimStart([char]0xFEFF) } finally { $reader.Dispose() }
    }
    finally { $zip.Dispose() }
}

# Id, name, publisher, version and dependencies of a .app, with app.json's property names. Microsoft's own
# apps in a BC artifact are "ready to run" packages, which wrap the app and describe it in
# readytorunappmanifest.json instead.
function Get-AppManifest {
    param([Parameter(Mandatory)][string] $AppFile)
    $xml = Read-AppEntryText -AppFile $AppFile -EntryName 'NavxManifest.xml'
    if ($xml) {
        $doc = [xml]$xml
        $app = $doc.SelectSingleNode("/*[local-name()='Package']/*[local-name()='App']")
        $deps = @($doc.SelectNodes("/*[local-name()='Package']/*[local-name()='Dependencies']/*") | ForEach-Object {
            [pscustomobject]@{ id = $_.GetAttribute('Id'); name = $_.GetAttribute('Name'); publisher = $_.GetAttribute('Publisher'); version = $_.GetAttribute('MinVersion') } })
        return [pscustomobject]@{
            id = $app.GetAttribute('Id'); name = $app.GetAttribute('Name'); publisher = $app.GetAttribute('Publisher'); version = $app.GetAttribute('Version')
            application = $app.GetAttribute('Application'); platform = $app.GetAttribute('Platform'); dependencies = $deps
        }
    }
    $r2r = Read-AppEntryText -AppFile $AppFile -EntryName 'readytorunappmanifest.json'
    if ($r2r) {
        $m = $r2r | ConvertFrom-Json
        return [pscustomobject]@{ id = $m.EmbeddedAppId; name = $m.EmbeddedAppName; publisher = $m.EmbeddedAppPublisher; version = $m.EmbeddedAppVersion; dependencies = @() }
    }
    throw "$AppFile has neither NavxManifest.xml nor readytorunappmanifest.json"
}

# Non-Microsoft dependencies from NuGet, from the feeds the repo trusts in its AL-Go settings
# (trustedNuGetFeeds); there is no feed list here. A BC app's
# package id ends in ".<appId>"; symbols-only packages (".symbols.") cannot be installed and are ignored.
function ConvertFrom-NuGetVersionRange {
    param([Parameter(Mandatory)][string] $Range)
    # "28.7.0.0", "[28.7.0.0,)" or "[28.7.0.0,29.0.0.0)": the minimum is what an app dependency means.
    $min = ($Range.Trim() -replace '^[\[\(]', '' -split ',')[0].Trim()
    return [Version]$min
}

function Get-BcDockNuGetFeed {
    param([Parameter(Mandatory)][string] $Url)
    $index = Invoke-RestMethod -Uri $Url -UseBasicParsing
    $base = @($index.resources | Where-Object { "$($_.'@type')" -like 'PackageBaseAddress/3.0.0*' } | ForEach-Object { $_.'@id' })
    $search = @($index.resources | Where-Object { "$($_.'@type')" -like 'SearchQueryService*' } | ForEach-Object { $_.'@id' })
    if (-not $base) { throw "NuGet feed $Url has no PackageBaseAddress resource" }
    return [pscustomobject]@{ Url = $Url; Base = $base[0].TrimEnd('/') + '/'; Search = $(if ($search) { $search[0] } else { $null }) }
}

function Find-BcDockNuGetPackageId {
    param([Parameter(Mandatory)] $Feed, [Parameter(Mandatory)][string] $AppId)
    if (-not $Feed.Search) { return $null }
    $found = Invoke-RestMethod -Uri "$($Feed.Search)?q=$AppId&prerelease=false&take=100" -UseBasicParsing
    $ids = @($found.data | ForEach-Object { $_.id } | Where-Object { $_.ToLowerInvariant().EndsWith(".$($AppId.ToLowerInvariant())") -and $_ -notmatch '\.symbols\.' })
    if ($ids) { return $ids[0] }
    return $null
}

function Get-BcDockNuGetVersions {
    param([Parameter(Mandatory)] $Feed, [Parameter(Mandatory)][string] $PackageId)
    try { $r = Invoke-RestMethod -Uri "$($Feed.Base)$($PackageId.ToLowerInvariant())/index.json" -UseBasicParsing }
    catch { return @() }
    $out = @()
    foreach ($v in @($r.versions)) { $parsed = $null; if ($v -notlike '*-*' -and [Version]::TryParse($v, [ref]$parsed)) { $out += $parsed } }
    return $out
}

function Get-BcDockNuGetDependencies {
    param([Parameter(Mandatory)] $Feed, [Parameter(Mandatory)][string] $PackageId, [Parameter(Mandatory)][Version] $Version)
    $idl = $PackageId.ToLowerInvariant()
    $content = (Invoke-WebRequest -Uri "$($Feed.Base)$idl/$Version/$idl.nuspec" -UseBasicParsing).Content
    if ($content -is [byte[]]) { $content = [System.Text.Encoding]::UTF8.GetString($content) }
    $nuspec = [xml]($content.TrimStart([char]0xFEFF))  # feeds serve it with a byte-order mark
    return @($nuspec.SelectNodes("//*[local-name()='dependency']") | ForEach-Object {
        [pscustomobject]@{ Id = $_.GetAttribute('id'); MinVersion = (ConvertFrom-NuGetVersionRange $_.GetAttribute('version')) } })
}

# Resolve the given non-Microsoft dependencies, and theirs, to packages in the feeds, in publish order
# (each package after everything it depends on). Picks the highest version with the required major that
# is at least the required one and whose Microsoft.Application / Microsoft.Platform minimum the env meets.
# Throws, naming every app no feed has, BEFORE anything is downloaded or published.
function Resolve-BcDockNuGetApps {
    param([Parameter(Mandatory)] $Feeds,
          [Parameter(Mandatory)] $Dependencies,  # objects with AppId, Name, MinVersion
          [Parameter(Mandatory)][Version] $EnvVersion)
    $resolved = [ordered]@{}; $missing = @(); $order = New-Object System.Collections.ArrayList
    $queue = New-Object System.Collections.Queue
    foreach ($d in $Dependencies) { $queue.Enqueue([pscustomobject]@{ PackageId = $null; AppId = $d.AppId; Name = $d.Name; MinVersion = [Version]$d.MinVersion }) }
    while ($queue.Count) {
        $want = $queue.Dequeue()
        $key = if ($want.PackageId) { $want.PackageId.ToLowerInvariant() } else { "app:$($want.AppId.ToLowerInvariant())" }
        if ($resolved.Contains($key)) { continue }
        $hit = $null; $why = 'no configured feed has it'
        foreach ($feed in $Feeds) {
            $pkg = if ($want.PackageId) { $want.PackageId } else { Find-BcDockNuGetPackageId -Feed $feed -AppId $want.AppId }
            if (-not $pkg) { continue }
            $candidates = @(Get-BcDockNuGetVersions -Feed $feed -PackageId $pkg | Where-Object { $_.Major -eq $want.MinVersion.Major -and $_ -ge $want.MinVersion } | Sort-Object -Descending)
            if (-not $candidates) { if ($want.PackageId) { continue }; $why = "no version $($want.MinVersion.Major).x at or above $($want.MinVersion)"; continue }
            foreach ($v in $candidates) {
                $deps = Get-BcDockNuGetDependencies -Feed $feed -PackageId $pkg -Version $v
                $needs = @($deps | Where-Object { $_.Id -in 'Microsoft.Application', 'Microsoft.Platform' } | ForEach-Object { $_.MinVersion })
                if (@($needs | Where-Object { $_ -gt $EnvVersion }).Count -eq 0) { $hit = [pscustomobject]@{ PackageId = $pkg; Version = $v; Feed = $feed; Deps = $deps }; break }
                $why = "no version fits BC $EnvVersion"
            }
            if ($hit) { break }
        }
        if (-not $hit) { $missing += "$($want.Name) ($($want.MinVersion)): $why"; $resolved[$key] = $null; continue }
        $resolved[$key] = $hit
        $resolved[$hit.PackageId.ToLowerInvariant()] = $hit
        foreach ($dep in $hit.Deps) {
            if ($dep.Id -like 'Microsoft.*') { continue }  # the env has Microsoft's apps for its BC version
            $queue.Enqueue([pscustomobject]@{ PackageId = $dep.Id; AppId = $null; Name = $dep.Id; MinVersion = $dep.MinVersion })
        }
    }
    if ($missing) { throw "BCDock: these dependencies cannot be installed from the NuGet feeds in your AL-Go settings that need no sign-in (TrustedNuGetFeeds): $($missing -join '; '). Nothing was published." }
    $done = @{}
    $visit = $null
    $visit = {
        param($h)
        $k = $h.PackageId.ToLowerInvariant()
        if ($done.ContainsKey($k)) { return }
        $done[$k] = $true
        foreach ($dep in $h.Deps) { if ($dep.Id -notlike 'Microsoft.*') { & $visit $resolved[$dep.Id.ToLowerInvariant()] } }
        [void]$order.Add($h)
    }
    foreach ($k in @($resolved.Keys)) { if ($k -like 'app:*') { & $visit $resolved[$k] } }
    return @($order)
}

# Download one resolved package and return the path of the .app inside it.
function Save-BcDockNuGetApp {
    param([Parameter(Mandatory)] $Package, [Parameter(Mandatory)][string] $Folder)
    $idl = $Package.PackageId.ToLowerInvariant()
    $nupkg = Join-Path $Folder "$idl.$($Package.Version).nupkg"
    Invoke-WebRequest -Uri "$($Package.Feed.Base)$idl/$($Package.Version)/$idl.$($Package.Version).nupkg" -OutFile $nupkg -UseBasicParsing
    $zip = [System.IO.Compression.ZipFile]::OpenRead($nupkg)
    try {
        $entry = @($zip.Entries | Where-Object { $_.FullName -like '*.app' })
        if ($entry.Count -ne 1) { throw "$($Package.PackageId) $($Package.Version) holds $($entry.Count) .app files, expected 1" }
        $appFile = Join-Path $Folder ($entry[0].Name)
        [System.IO.Compression.ZipFileExtensions]::ExtractToFile($entry[0], $appFile, $true)
    }
    finally { $zip.Dispose() }
    Remove-Item $nupkg -Force
    return $appFile
}

Export-ModuleMember -Function Initialize-BcDockBuild, New-BcDockCompilerFolder, Remove-BcDockCompilerFolder, Publish-BcDockApps, Install-BcDockDependencies, ConvertFrom-ArtifactUrl, Get-AppManifest, Get-BcDockProjectApps, Resolve-BcDockNuGetApps
