#requires -Version 5.1
[CmdletBinding()]
param(
    [string]$GoReleaserDist,
    [string]$InstalledBinaryOutput,
    # Run the portable verifier units under pwsh without a native install.
    [switch]$BootstrapOnly
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'

function New-LocalRelease {
    param(
        [string]$Root,
        [string]$Version,
        [string]$Binary
    )
    $plainVersion = $Version.TrimStart('v')
    $tag = "v$plainVersion"
    $asset = "witself_${plainVersion}_windows_amd64.zip"
    $releaseDir = Join-Path $Root $tag
    $packageDir = Join-Path $releaseDir 'package'
    New-Item -ItemType Directory -Path $packageDir -Force | Out-Null
    Copy-Item -LiteralPath $Binary -Destination (Join-Path $packageDir 'witself.exe') -Force
    $archive = Join-Path $releaseDir $asset
    Compress-Archive -LiteralPath (Join-Path $packageDir 'witself.exe') -DestinationPath $archive -Force
    $hash = (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash.ToLowerInvariant()
    Set-Content -LiteralPath (Join-Path $releaseDir 'checksums.txt') -Value "$hash  $asset" -Encoding Ascii
}

function New-LocalReleaseWithExtraArchiveEntry {
    param(
        [string]$Root,
        [string]$Version,
        [string]$Binary
    )
    $plainVersion = $Version.TrimStart('v')
    $tag = "v$plainVersion"
    $asset = "witself_${plainVersion}_windows_amd64.zip"
    $releaseDir = Join-Path $Root $tag
    $packageDir = Join-Path $releaseDir 'package'
    New-Item -ItemType Directory -Path $packageDir -Force | Out-Null
    Copy-Item -LiteralPath $Binary -Destination (Join-Path $packageDir 'witself.exe') -Force
    Set-Content `
        -LiteralPath (Join-Path $packageDir 'unexpected.txt') `
        -Value 'unexpected archive member' `
        -Encoding Ascii
    $archive = Join-Path $releaseDir $asset
    Compress-Archive -Path (Join-Path $packageDir '*') -DestinationPath $archive -Force
    $hash = (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash.ToLowerInvariant()
    Set-Content -LiteralPath (Join-Path $releaseDir 'checksums.txt') -Value "$hash  $asset" -Encoding Ascii
}

function New-LocalReleaseWithNonRegularArchiveEntry {
    param(
        [string]$Root,
        [string]$Version
    )
    $plainVersion = $Version.TrimStart('v')
    $tag = "v$plainVersion"
    $asset = "witself_${plainVersion}_windows_amd64.zip"
    $releaseDir = Join-Path $Root $tag
    New-Item -ItemType Directory -Path $releaseDir -Force | Out-Null
    $archivePath = Join-Path $releaseDir $asset
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $archive = [IO.Compression.ZipFile]::Open(
        $archivePath,
        [IO.Compression.ZipArchiveMode]::Create
    )
    try {
        $entry = $archive.CreateEntry('witself.exe')
        # A Unix FIFO entry has the requested root name but is not a regular
        # executable. Expand-Archive may materialize it as an ordinary file,
        # so the installer must reject the signed archive metadata first.
        $entry.ExternalAttributes = 0x10000000
        $stream = $entry.Open()
        try {
            $raw = [Text.Encoding]::ASCII.GetBytes('not a regular executable')
            $stream.Write($raw, 0, $raw.Length)
        } finally {
            $stream.Dispose()
        }
    } finally {
        $archive.Dispose()
    }
    $hash = (Get-FileHash -LiteralPath $archivePath -Algorithm SHA256).Hash.ToLowerInvariant()
    Set-Content -LiteralPath (Join-Path $releaseDir 'checksums.txt') -Value "$hash  $asset" -Encoding Ascii
}

function New-StampedWitselfBinary {
    param(
        [string]$RepositoryRoot,
        [string]$Destination,
        [string]$Version
    )
    $previousGoProxy = $env:GOPROXY
    $previousGoSumDB = $env:GOSUMDB
    $previousGoToolchain = $env:GOTOOLCHAIN
    Push-Location $RepositoryRoot
    try {
        $env:GOPROXY = 'off'
        $env:GOSUMDB = 'off'
        $env:GOTOOLCHAIN = 'local'
        $ldflags = @(
            "-X github.com/witwave-ai/witself/internal/version.Version=$Version",
            '-X github.com/witwave-ai/witself/internal/version.Commit=installer-smoke',
            '-X github.com/witwave-ai/witself/internal/version.Date=synthetic'
        ) -join ' '
        & go build -trimpath -ldflags $ldflags -o $Destination ./cmd/witself
        if ($LASTEXITCODE -ne 0) {
            throw "offline go build for stamped installer fixture exited $LASTEXITCODE"
        }
    } finally {
        Pop-Location
        $env:GOPROXY = $previousGoProxy
        $env:GOSUMDB = $previousGoSumDB
        $env:GOTOOLCHAIN = $previousGoToolchain
    }
}

function Invoke-Installer {
    param(
        [string]$Installer,
        [string]$ReleaseRoot,
        [string]$InstallDir,
        [string]$Version,
        [bool]$NoPathUpdate = $true,
        [ref]$CapturedOutput
    )
    $arguments = @(
        '-NoLogo', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
        '-File', $script:remoteOnlyWrapper,
        '-InstallerPath', $Installer,
        '-BoundaryMarker', $script:remoteBoundaryMarker,
        '-ReleaseRoot', $ReleaseRoot,
        '-InstallDir', $InstallDir
    )
    if ($NoPathUpdate) {
        $arguments += '-NoPathUpdate'
    }
    if (-not [string]::IsNullOrWhiteSpace($Version)) {
        $arguments += @('-Version', $Version)
    }
    # Keep child-process output out of this function's success pipeline so the
    # caller always receives exactly one integer exit code. Windows PowerShell
    # can also promote native stderr to an ErrorRecord when ErrorActionPreference
    # is Stop, so collect it under Continue for the expected failure cases.
    $previousErrorActionPreference = $ErrorActionPreference
    try {
        $ErrorActionPreference = 'Continue'
        $windowsPowerShell = Join-Path $PSHOME 'powershell.exe'
        if (-not (Test-Path -LiteralPath $windowsPowerShell)) { $windowsPowerShell = (Get-Command pwsh -ErrorAction Stop).Source }
        $output = @(& $windowsPowerShell @arguments 2>&1)
        $exitCode = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $previousErrorActionPreference
    }
    if (Test-Path -LiteralPath $script:remoteBoundaryMarker) {
        throw 'TestRemoteOnlyBoundary touched a service manager or component URL'
    }
    if ($null -ne $CapturedOutput) { $CapturedOutput.Value = [string[]]@($output | ForEach-Object { [string]$_ }) }
    foreach ($line in $output) {
        Write-Host ([regex]::Replace([string]$line, '(?i)[0-9a-f]{64}', '[digest]'))
    }
    return [int]$exitCode
}

function Get-InstallerFunctionBody {
    param(
        [string]$Installer,
        [string]$Name,
        [switch]$AsSource
    )
    $tokens = $null
    $parseErrors = $null
    $ast = [System.Management.Automation.Language.Parser]::ParseFile(
        $Installer,
        [ref]$tokens,
        [ref]$parseErrors
    )
    if ($parseErrors.Count -ne 0) {
        throw "installer has PowerShell parse errors: $($parseErrors[0].Message)"
    }
    $definitions = @($ast.FindAll({
        param($node)
        $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and
            $node.Name -eq $Name
    }, $true))
    if ($definitions.Count -ne 1) {
        throw "installer function $Name resolved to $($definitions.Count) definitions"
    }
    $body = $definitions[0].Body.Extent.Text
    if ($AsSource) { return $body }
    return [scriptblock]::Create($body.Substring(1, $body.Length - 2))
}

function Normalize-TestPathEntry {
    param([string]$Value)
    try {
        return ([IO.Path]::GetFullPath($Value)).TrimEnd([char[]]@('\', '/'))
    } catch {
        return $Value.Trim().TrimEnd([char[]]@('\', '/'))
    }
}

function Open-TestUserPathLock {
    $localAppData = [Environment]::GetFolderPath([Environment+SpecialFolder]::LocalApplicationData)
    $lockDirectory = Join-Path $localAppData 'Witself\locks'
    New-Item -ItemType Directory -Path $lockDirectory -Force | Out-Null
    $lockPath = Join-Path $lockDirectory 'user-path.lock'
    $deadline = [DateTime]::UtcNow.AddSeconds(30)
    while ($true) {
        try {
            return [IO.File]::Open(
                $lockPath,
                [IO.FileMode]::OpenOrCreate,
                [IO.FileAccess]::ReadWrite,
                [IO.FileShare]::None
            )
        } catch [IO.IOException] {
            if ([DateTime]::UtcNow -ge $deadline) {
                throw "timed out waiting for the installer smoke user PATH lock ($lockPath)"
            }
            Start-Sleep -Milliseconds 100
        }
    }
}

function Get-TestRawUserPathStateFromKey {
    param([Microsoft.Win32.RegistryKey]$Key)
    $exists = @($Key.GetValueNames()) -contains 'Path'
    if (-not $exists) {
        return @{ Exists = $false; Value = ''; Kind = [Microsoft.Win32.RegistryValueKind]::ExpandString }
    }
    $kind = $Key.GetValueKind('Path')
    if ($kind -ne [Microsoft.Win32.RegistryValueKind]::String -and
        $kind -ne [Microsoft.Win32.RegistryValueKind]::ExpandString) {
        throw "installer smoke refuses the non-string user Path registry type $kind"
    }
    $value = $Key.GetValue(
        'Path',
        '',
        [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames
    )
    return @{ Exists = $true; Value = [string]$value; Kind = $kind }
}

function Get-TestRawUserPathState {
    $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
    try {
        return Get-TestRawUserPathStateFromKey $key
    } finally {
        $key.Dispose()
    }
}

function Initialize-TestUserPathFixture {
    $pathLock = Open-TestUserPathLock
    try {
        $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
        try {
            $original = Get-TestRawUserPathStateFromKey $key
            $sentinel = '%WITSELF_INSTALLER_PATH_SENTINEL%\bin'
            $fixtureRaw = if ([string]::IsNullOrWhiteSpace($original.Value)) {
                $sentinel
            } else {
                "$($original.Value);$sentinel"
            }
            $key.SetValue('Path', $fixtureRaw, [Microsoft.Win32.RegistryValueKind]::ExpandString)
            return @{
                Original = $original
                Sentinel = $sentinel
                FixtureRaw = $fixtureRaw
                ExpectedRaw = $null
            }
        } finally {
            $key.Dispose()
        }
    } finally {
        $pathLock.Dispose()
    }
}

function Get-UserPathEntryCount {
    param([string]$Directory)
    $normalized = Normalize-TestPathEntry $Directory
    $state = Get-TestRawUserPathState
    return @(
        $state.Value.Split(';') |
            Where-Object { -not [string]::IsNullOrWhiteSpace($_) } |
            Where-Object {
                [string]::Equals(
                    (Normalize-TestPathEntry $_),
                    $normalized,
                    [StringComparison]::OrdinalIgnoreCase
                )
            }
    ).Count
}

function Restore-TestUserPathFixture {
    param(
        [string]$Directory,
        [hashtable]$Fixture
    )
    if ($null -eq $Fixture) {
        return
    }
    $normalized = if ([string]::IsNullOrWhiteSpace($Directory)) { '' } else { Normalize-TestPathEntry $Directory }
    $pathLock = Open-TestUserPathLock
    try {
        $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
        try {
            $current = Get-TestRawUserPathStateFromKey $key
            $knownExpected = $current.Kind -eq [Microsoft.Win32.RegistryValueKind]::ExpandString -and
                ($current.Value -eq $Fixture.FixtureRaw -or
                    (-not [string]::IsNullOrWhiteSpace([string]$Fixture.ExpectedRaw) -and
                        $current.Value -eq $Fixture.ExpectedRaw))
            if ($knownExpected) {
                if ($Fixture.Original.Exists) {
                    $key.SetValue('Path', $Fixture.Original.Value, $Fixture.Original.Kind)
                } else {
                    $key.DeleteValue('Path', $false)
                }
                return
            }

            # An unrelated writer changed Path after the fixture was installed.
            # Remove only the two exact test-owned entries and retain its raw
            # spelling, empty components, and registry kind.
            if (-not $current.Exists) {
                return
            }
            $kept = New-Object System.Collections.Generic.List[string]
            foreach ($entry in $current.Value.Split(';')) {
                $isInstallDirectory = -not [string]::IsNullOrWhiteSpace($entry) -and
                    [string]::Equals(
                        (Normalize-TestPathEntry $entry),
                        $normalized,
                        [StringComparison]::OrdinalIgnoreCase
                    )
                if ($entry -ne $Fixture.Sentinel -and -not $isInstallDirectory) {
                    $kept.Add($entry)
                }
            }
            $key.SetValue('Path', [string]::Join(';', $kept), $current.Kind)
        } finally {
            $key.Dispose()
        }
    } finally {
        $pathLock.Dispose()
    }
}

function Test-GoReleaserWindowsArchive {
    param(
        [string]$Installer,
        [string]$Dist,
        [string]$TemporaryRoot,
        [string]$InstalledOutput
    )
    if ([string]::IsNullOrWhiteSpace($Dist)) {
        if (-not [string]::IsNullOrWhiteSpace($InstalledOutput)) {
            throw 'InstalledBinaryOutput requires GoReleaserDist so the output is proven to come from the release archive'
        }
        return
    }
    $distRoot = [IO.Path]::GetFullPath($Dist)
    $metadataPath = Join-Path $distRoot 'metadata.json'
    $checksumsPath = Join-Path $distRoot 'checksums.txt'
    if (-not (Test-Path -LiteralPath $metadataPath -PathType Leaf) -or
        -not (Test-Path -LiteralPath $checksumsPath -PathType Leaf)) {
        throw "GoReleaser metadata or checksums are missing from $distRoot"
    }
    $metadata = Get-Content -LiteralPath $metadataPath -Raw | ConvertFrom-Json
    $version = [string]$metadata.version
    if ([string]::IsNullOrWhiteSpace($version)) {
        throw 'GoReleaser metadata does not contain a version'
    }
    $asset = "witself_${version}_windows_amd64.zip"
    $archivePath = Join-Path $distRoot $asset
    if (-not (Test-Path -LiteralPath $archivePath -PathType Leaf)) {
        throw "GoReleaser did not produce the expected Windows archive: $archivePath"
    }
    $archiveContents = Join-Path $TemporaryRoot 'goreleaser-archive-contents'
    Expand-Archive -LiteralPath $archivePath -DestinationPath $archiveContents -Force
    $archiveBinary = Join-Path $archiveContents 'witself.exe'
    if (-not (Test-Path -LiteralPath $archiveBinary -PathType Leaf)) {
        throw 'GoReleaser Windows archive does not contain witself.exe at its documented root'
    }
    $archiveBinaryHash = (Get-FileHash -LiteralPath $archiveBinary -Algorithm SHA256).Hash

    $fixtureRoot = Join-Path $TemporaryRoot 'goreleaser-release'
    $releaseDirectory = Join-Path $fixtureRoot "v$version"
    New-Item -ItemType Directory -Path $releaseDirectory -Force | Out-Null
    Copy-Item -LiteralPath $archivePath -Destination (Join-Path $releaseDirectory $asset)
    Copy-Item -LiteralPath $checksumsPath -Destination (Join-Path $releaseDirectory 'checksums.txt')
    $installDirectory = Join-Path $TemporaryRoot 'goreleaser-installed'
    if ((Invoke-Installer $Installer $fixtureRoot $installDirectory $version $true) -ne 0) {
        throw 'installer rejected the exact GoReleaser-produced Windows archive'
    }
    $primary = Join-Path $installDirectory 'witself.exe'
    $alias = Join-Path $installDirectory 'ws.exe'
    if (-not (Test-Path -LiteralPath $primary -PathType Leaf) -or
        -not (Test-Path -LiteralPath $alias -PathType Leaf)) {
        throw 'GoReleaser archive smoke did not install both executable names'
    }
    $primaryHash = (Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash
    $aliasHash = (Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash
    if ($primaryHash -ne $archiveBinaryHash -or $aliasHash -ne $archiveBinaryHash) {
        throw 'GoReleaser archive smoke did not preserve the exact archived executable bytes'
    }
    if (-not [string]::IsNullOrWhiteSpace($InstalledOutput)) {
        $outputPath = [IO.Path]::GetFullPath($InstalledOutput)
        $outputDirectory = Split-Path -Parent $outputPath
        if (-not [string]::IsNullOrWhiteSpace($outputDirectory)) {
            New-Item -ItemType Directory -Path $outputDirectory -Force | Out-Null
        }
        Copy-Item -LiteralPath $primary -Destination $outputPath -Force
        $outputHash = (Get-FileHash -LiteralPath $outputPath -Algorithm SHA256).Hash
        if ($outputHash -ne $primaryHash) {
            throw 'copied Windows installer smoke output differs from the verified installed binary'
        }
    }
}

function Assert-WSBootstrapRefusal {
    param([string]$Name, [string]$Expected, [scriptblock]$Action)
    $reason = 'accepted'
    try { $null = & $Action } catch { $reason = Get-WSComponentRefusal $_ }
    if ($reason -cne $Expected) { throw "$Name expected $Expected got $reason" }
}

function Test-WSBootstrapVerifier {
    param([string]$Installer, [string]$RepositoryRoot, [string]$TemporaryRoot)
    . $Installer -VerifierOnly
    Assert-WSBootstrapRefusal 'TestComponentSetClosedRefusal' 'invalid_document' { throw 'synthetic_unlisted_refusal' }
    # Simulate an unsuitable trusted runtime before Add-Type has loaded the type.
    $unavailableVerifierCases = 0
    if (-not ('WSB2Verifier' -as [type])) {
        & {
            function Deny-WSTypeLoad { throw 'synthetic_dependency_unavailable' }
            Set-Alias -Name Add-Type -Value Deny-WSTypeLoad
            $refused = $false
            try { Initialize-WSComponentVerifier } catch {
                $refused = $_.Exception.Message -ceq 'invalid_key: trusted PowerShell 7 with .NET RSA SubjectPublicKeyInfo support is required'
            }
            if (-not $refused) { throw 'TestComponentSetUnavailableVerifier did not fail closed' }
        }
        $unavailableVerifierCases = 1
    }
    Initialize-WSComponentVerifier
    $vectors = Join-Path $RepositoryRoot 'internal/localcell/trust/testdata/vectors'
    $root = Join-Path $RepositoryRoot 'internal/localcell/trust/testdata/keys/TEST-ONLY-root-a.public.pem'
    $wrongRoot = Join-Path $RepositoryRoot 'internal/localcell/trust/testdata/keys/TEST-ONLY-root-b.public.pem'
    $now = [DateTime]::Parse('2026-10-27T12:00:00Z').ToUniversalTime()
    $bundle = Join-Path $TemporaryRoot 'component-bundle'
    New-Item -ItemType Directory -Path $bundle | Out-Null
    Copy-Item (Join-Path $vectors 'setup-delegation.json') (Join-Path $bundle 'delegation.json')
    Copy-Item (Join-Path $vectors 'setup-delegation.json.sig.json') (Join-Path $bundle 'delegation.json.sig.json')
    Copy-Item (Join-Path $vectors 'positive-windows.json') (Join-Path $bundle 'component-set.json')
    Copy-Item (Join-Path $vectors 'positive-windows.json.sig.json') (Join-Path $bundle 'component-set.json.sig.json')
    $rootResult = {
        param([string]$RootPath)
        try {
            $null = Get-WSVerifiedComponentSet $bundle $RootPath ''
            return 'accepted'
        } catch { return (Get-WSComponentRefusal $_) }
    }
    if ((& $rootResult '') -cne 'wrong_signer') { throw 'TestComponentSetProductionRoot gave the wrong refusal' }
    if ((& $rootResult ' ') -cne 'no_trust_root') { throw 'TestComponentSetWhitespaceRoot gave the wrong refusal' }

    $productionPem = [IO.File]::ReadAllText((Join-Path $RepositoryRoot 'internal/localcell/trust/production_root.txt'))
    $productionSpki = $productionPem -replace '(?m)^-----[^\r\n]*', '' -replace '\s', ''
    $sha = [Security.Cryptography.SHA256]::Create()
    try {
        $expectedHash = [BitConverter]::ToString($sha.ComputeHash([Convert]::FromBase64String($productionSpki)))
        $actualHash = [BitConverter]::ToString($sha.ComputeHash([Convert]::FromBase64String((Get-WSProductionRootSpki))))
    } catch { throw 'TestComponentSetProductionRootDigest could not hash the root' }
    finally { $sha.Dispose() }
    if ($actualHash -cne $expectedHash) { throw 'TestComponentSetProductionRootDigest differs from the production root' }

    $source = [IO.File]::ReadAllText($Installer)
    $rootLines = [regex]::Matches($source, '[A-Za-z0-9+/]{60,}={0,2}')
    if ($rootLines.Count -ne 1) { throw 'TestComponentSetSubstitutedRoot expected one installer root line' }
    $fixtureSpki = [IO.File]::ReadAllText($root) -replace '(?m)^-----[^\r\n]*', '' -replace '\s', ''
    if ($fixtureSpki -ceq $rootLines[0].Value) { throw 'TestComponentSetSubstitutedRoot expected a different fixture key' }
    $substituted = Join-Path $TemporaryRoot 'substituted-root-install.ps1'
    [IO.File]::WriteAllText($substituted, $source.Replace($rootLines[0].Value, $fixtureSpki))
    & {
        . $substituted -VerifierOnly
        $priorClock = $env:WS_UNTRUSTED_CLOCK
        try {
            $env:WS_UNTRUSTED_CLOCK = '1'
            if ((& $rootResult '') -cne 'unknown_clock') { throw 'TestComponentSetSubstitutedRoot gave the wrong refusal' }
        } finally { $env:WS_UNTRUSTED_CLOCK = $priorClock }
        if ((& $rootResult $wrongRoot) -cne 'wrong_signer') { throw 'TestComponentSetOverrideReplacesBuiltin gave the wrong refusal' }
        if ((& $rootResult (Join-Path $TemporaryRoot 'nonexistent-root.pem')) -cne 'state_io') {
            throw 'TestComponentSetMissingOverrideDoesNotFallBack gave the wrong refusal'
        }
        # The other rows stop at a refusal. This one takes a whole valid set through the built-in root.
        try {
            $builtin = [WSB2Verifier]::FromSpki((Get-WSProductionRootSpki))
            $null = $builtin.Verify((Join-Path $bundle 'delegation.json'), (Join-Path $bundle 'delegation.json.sig.json'), 'delegation', $now, $true, '', '', '', $false)
            $null = $builtin.Verify((Join-Path $bundle 'component-set.json'), (Join-Path $bundle 'component-set.json.sig.json'), 'component_set', $now, $true, '', 'windows', 'amd64', $false)
            $builtinApp = $builtin.App('windows', 'amd64')
        } catch { throw "TestComponentSetBuiltinRootAccepts was refused: $(Get-WSComponentRefusal $_)" }
        if ([uint64]$builtinApp['size'] -lt 1) { throw 'TestComponentSetBuiltinRootAccepts selected no app archive' }
    }
    $priorClock = $env:WS_UNTRUSTED_CLOCK
    try {
        $env:WS_UNTRUSTED_CLOCK = '1'
        Assert-WSBootstrapRefusal 'TestComponentSetUntrustedClockInput' 'unknown_clock' { Get-WSVerifiedComponentSet $bundle $root '' }
    } finally { $env:WS_UNTRUSTED_CLOCK = $priorClock }
    Assert-WSBootstrapRefusal 'TestComponentSetWrongRoot' 'wrong_signer' {
        $v = New-Object WSB2Verifier -ArgumentList (,[string[]]@($wrongRoot))
        $v.Verify((Join-Path $bundle 'delegation.json'), (Join-Path $bundle 'delegation.json.sig.json'), 'delegation', $now, $true, '', '', '', $false)
    }
    foreach ($rootOrder in @(@($root,$wrongRoot), @($wrongRoot,$root))) {
        foreach ($rotation in @('positive-rotation','positive-rotation-reversed')) {
            $rotationVerifier = New-Object WSB2Verifier -ArgumentList (,[string[]]$rootOrder)
            try {
                $null = $rotationVerifier.Verify((Join-Path $vectors "$rotation.json"), (Join-Path $vectors "$rotation.json.sig.json"), 'root_rotation', $now, $true, '', '', '', $false)
            } catch { throw "TestComponentSetRootAndSignatureOrder failed: $(Get-WSComponentRefusal $_)" }
        }
    }
    $v = New-Object WSB2Verifier -ArgumentList (,[string[]]@($root))
    $null = $v.Verify((Join-Path $bundle 'delegation.json'), (Join-Path $bundle 'delegation.json.sig.json'), 'delegation', $now, $true, '', '', '', $false)
    foreach ($test in @(
        @('TestComponentSetExpired', 'expired', 'expired'),
        @('TestComponentSetTamperedDocument', 'tampered-document', 'signature_invalid'),
        @('TestComponentSetTamperedEnvelope', 'tampered-envelope', 'invalid_json'),
        @('TestComponentSetEnvelopeCap', 'oversized-envelope', 'envelope_too_large'),
        @('TestComponentSetDocumentCap', 'oversized-document', 'document_too_large')
    )) {
        Assert-WSBootstrapRefusal $test[0] $test[2] {
            $v.Verify((Join-Path $vectors "$($test[1]).json"), (Join-Path $vectors "$($test[1]).json.sig.json"), 'component_set', $now, $true, '', '', '', $false)
        }
    }
    $largeAuthority = Join-Path $TemporaryRoot 'large-authority.json'
    [IO.File]::WriteAllBytes($largeAuthority, (New-Object byte[] 16385))
    Assert-WSBootstrapRefusal 'TestComponentSetAuthorityCap' 'document_too_large' {
        $v.Verify($largeAuthority, (Join-Path $bundle 'delegation.json.sig.json'), 'delegation', $now, $true, '', '', '', $false)
    }
    Assert-WSBootstrapRefusal 'TestComponentSetUntrustedClock' 'unknown_clock' {
        $v.Verify((Join-Path $bundle 'component-set.json'), (Join-Path $bundle 'component-set.json.sig.json'), 'component_set', $now, $false, '', '', '', $false)
    }
    $null = $v.Verify((Join-Path $bundle 'component-set.json'), (Join-Path $bundle 'component-set.json.sig.json'), 'component_set', $now, $true, '', 'windows', 'amd64', $false)
    $archive = $v.App('windows','amd64')
    $payload = Join-Path $TemporaryRoot 'archive-fixture'
    [IO.File]::WriteAllBytes($payload, (New-Object byte[] 1))
    Assert-WSBootstrapRefusal 'TestComponentSetArchiveSize' 'archive_size_mismatch' { $v.CheckArchive($payload, $archive) }
    [IO.File]::WriteAllBytes($payload, (New-Object byte[] ([int]$archive['size'])))
    Assert-WSBootstrapRefusal 'TestComponentSetArchiveDigest' 'archive_digest_mismatch' { $v.CheckArchive($payload, $archive) }
    $other = New-Object WSB2Verifier -ArgumentList (,[string[]]@($root))
    $null = $other.Verify((Join-Path $bundle 'delegation.json'), (Join-Path $bundle 'delegation.json.sig.json'), 'delegation', $now, $true, '', '', '', $false)
    $null = $other.Verify((Join-Path $bundle 'component-set.json'), (Join-Path $bundle 'component-set.json.sig.json'), 'component_set', $now, $true, '', '', '', $false)
    $otherArchive = $other.App('windows','amd64')
    Assert-WSBootstrapRefusal 'TestComponentSetMixedManifest' 'mixed_set' { $v.CheckArchive($payload, $otherArchive) }
    $archive['size'] = [uint64]1
    Assert-WSBootstrapRefusal 'TestComponentSetMutatedReceipt' 'mixed_set' { $v.CheckArchive($payload, $archive) }
    Write-Host "PowerShell bootstrap units: $(25 + $unavailableVerifierCases) cases passed."
}


function Test-WSDefaultByteIdentity {
    param([string]$RepositoryRoot, [string]$Installer, [string]$FixtureRoot, [string]$TemporaryRoot)
    $baseline = Join-Path $TemporaryRoot 'baseline-install.ps1'
    # Pin the pre-B2 ancestor so this remains a regression check after merge.
    # Provider CI uses fetch-depth: 0 and preserves this ancestor.
    $baselineSource = @(& git -C $RepositoryRoot show 86c80419597c5d03815cee4aa3782606fbbc7b48:install.ps1 2>$null)
    if ($LASTEXITCODE -ne 0) { throw 'TestDefaultByteIdentity cannot read committed installer' }
    [IO.File]::WriteAllText($baseline, ([string]::Join("`n", $baselineSource) + "`n"), (New-Object Text.UTF8Encoding $false))
    $identityDir = Join-Path $TemporaryRoot 'byte-identity-install'
    # The comparison is made as someone who already has an account; the
    # newcomer's lines are checked at the end.
    $accountFile = Join-Path $env:WITSELF_HOME 'config.json'
    if (Test-Path -LiteralPath $accountFile) { throw 'the smoke home already has an account' }
    New-Item -ItemType Directory -Path $env:WITSELF_HOME -Force | Out-Null
    Set-Content -LiteralPath $accountFile -Value '{}' -Encoding Ascii
    $baselineOutput = $null
    if ((Invoke-Installer $baseline $FixtureRoot $identityDir '9.9.9' $true ([ref]$baselineOutput)) -ne 0) {
        throw 'TestDefaultByteIdentity committed installer failed'
    }
    $baselineFiles = @{}
    foreach ($file in Get-ChildItem -LiteralPath $identityDir -File -Recurse) {
        $baselineFiles[$file.FullName.Substring($identityDir.Length)] = (Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash
    }
    Remove-Item -LiteralPath $identityDir -Recurse -Force
    $candidateOutput = $null
    if ((Invoke-Installer $Installer $FixtureRoot $identityDir '9.9.9' $true ([ref]$candidateOutput)) -ne 0) {
        throw 'TestDefaultByteIdentity candidate installer failed'
    }
    if ([string]::Join("`n", $baselineOutput) -cne [string]::Join("`n", $candidateOutput)) {
        throw 'TestDefaultByteIdentity changed default installer output'
    }
    $candidateFiles = @(Get-ChildItem -LiteralPath $identityDir -File -Recurse)
    if ($candidateFiles.Count -ne $baselineFiles.Count) { throw 'TestDefaultByteIdentity changed installed inventory' }
    foreach ($file in $candidateFiles) {
        $relative = $file.FullName.Substring($identityDir.Length)
        if (-not $baselineFiles.ContainsKey($relative) -or $baselineFiles[$relative] -cne (Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash) {
            throw 'TestDefaultByteIdentity changed installed bytes'
        }
    }
    Write-Host 'PowerShell default byte identity: committed installer output and installed bytes match.'

    # TestNewcomerHint: without a local account the same install says how to
    # sign up, and that is the only difference.
    Remove-Item -LiteralPath $accountFile
    $newcomerOutput = $null
    if ((Invoke-Installer $Installer $FixtureRoot $identityDir '9.9.9' $true ([ref]$newcomerOutput)) -ne 0) {
        throw 'TestNewcomerHint installer failed'
    }
    $signUp = 'account create --email YOU@EXAMPLE.COM --accept-terms'
    $expected = @($baselineOutput | ForEach-Object {
        if ($_ -ceq 'Next: witself integrations') {
            "Next: create your account with  witself $signUp"
            '      (the terms: https://self.witwave.ai/legal)'
        } elseif ($_ -clike "Direct path: & '*' integrations") {
            $_.Substring(0, $_.Length - 'integrations'.Length) + $signUp
        } else { $_ }
    })
    if ($expected.Count -ne $baselineOutput.Count + 1 -or
        [string]::Join("`n", $expected) -cne [string]::Join("`n", $newcomerOutput)) {
        throw 'TestNewcomerHint is not exactly the sign-up lines'
    }
    Write-Host 'PowerShell newcomer hint: only the sign-up lines differ.'
}

function New-RemoteOnlyInstallerWrapper {
    param([string]$TemporaryRoot)
    $wrapper = Join-Path $TemporaryRoot 'remote-only-installer.ps1'
    $script:remoteBoundaryMarker = Join-Path $TemporaryRoot 'remote-only-boundary-violation'
    @'
param(
    [string]$InstallerPath, [string]$BoundaryMarker, [string]$Version, [string]$InstallDir,
    [string]$ReleaseRoot, [switch]$NoPathUpdate, [switch]$BoundaryControlsOnly, [string]$BoundaryFixture,
    [string]$ReleaseFixtureRoot, [string]$RequestLog, [string]$VerifierMarker
)
$ErrorActionPreference = 'Stop'
$global:WSB2BoundaryMarker = $BoundaryMarker
$global:WSB2BoundaryFixture = ''
if ($BoundaryControlsOnly) { $global:WSB2BoundaryFixture = $BoundaryFixture }
$global:WSReleaseFixtureRoot = $ReleaseFixtureRoot
$global:WSReleaseRequestLog = $RequestLog
$global:WSReleaseVerifierMarker = $VerifierMarker
if ($ReleaseFixtureRoot -and $ReleaseRoot) {
    $global:WSReleaseFixtureTagDir = Join-Path ([IO.Path]::GetFullPath($ReleaseFixtureRoot)) "v$Version"
    function global:Copy-Item {
        param([string]$LiteralPath, [string]$Destination, [switch]$Force)
        if ([IO.Path]::GetDirectoryName($LiteralPath) -ieq $global:WSReleaseFixtureTagDir) {
            [IO.File]::AppendAllText($global:WSReleaseRequestLog, [IO.Path]::GetFileName($LiteralPath) + "`n")
        }
        Microsoft.PowerShell.Management\Copy-Item -LiteralPath $LiteralPath -Destination $Destination -Force:$Force
    }
}
function global:Set-RemoteBoundaryFailure {
    [IO.File]::WriteAllText($global:WSB2BoundaryMarker, 'refused')
    throw 'remote_only_boundary'
}
function global:systemctl { Set-RemoteBoundaryFailure }
function global:launchctl { Set-RemoteBoundaryFailure }
function global:schtasks { Set-RemoteBoundaryFailure }
function global:schtasks.exe { Set-RemoteBoundaryFailure }
function global:sc.exe { Set-RemoteBoundaryFailure }
function global:Invoke-WebRequest {
    param([string]$Uri, [string]$OutFile, $Headers, [switch]$UseBasicParsing)
    if ($global:WSReleaseFixtureRoot) {
        $item = [regex]::Match($Uri, '^https://github\.com/witwave-ai/witself/releases/download/(v[0-9.]+)/([A-Za-z0-9._-]+)$')
        if (-not $item.Success) {
            [IO.File]::AppendAllText($global:WSReleaseRequestLog, "unexpected download URL`n")
            throw 'release_fixture_unexpected_url'
        }
        $name = $item.Groups[2].Value
        [IO.File]::AppendAllText($global:WSReleaseRequestLog, "$name`n")
        $source = Join-Path (Join-Path $global:WSReleaseFixtureRoot $item.Groups[1].Value) $name
        Microsoft.PowerShell.Management\Copy-Item -LiteralPath $source -Destination $OutFile
        return
    }
    if ($Uri -match '(?i)cell|server|worker|postgres') { Set-RemoteBoundaryFailure }
    if (-not [string]::IsNullOrEmpty($global:WSB2BoundaryFixture)) {
        Copy-Item -LiteralPath $global:WSB2BoundaryFixture -Destination $OutFile
        return
    }
    throw 'remote_only_unexpected_network'
}
function global:Invoke-RestMethod {
    param([string]$Uri, $Headers, [switch]$UseBasicParsing)
    if ($global:WSReleaseFixtureRoot) {
        [IO.File]::AppendAllText($global:WSReleaseRequestLog, "unexpected metadata request`n")
        throw 'release_fixture_unexpected_metadata'
    }
    if ($Uri -match '(?i)cell|server|worker|postgres') { Set-RemoteBoundaryFailure }
    if (-not [string]::IsNullOrEmpty($global:WSB2BoundaryFixture)) {
        return [IO.File]::ReadAllText($global:WSB2BoundaryFixture)
    }
    throw 'remote_only_unexpected_network'
}
if ($BoundaryControlsOnly) {
    # These functions are portable under pwsh; the real installer still needs
    # native Windows. Exercise the exact mocks the child installer will use.
    $outputPath = "$BoundaryFixture.output"
    $fixtureContent = [IO.File]::ReadAllText($BoundaryFixture)
    foreach ($fetcher in @('Invoke-WebRequest', 'Invoke-RestMethod')) {
        if ($fetcher -eq 'Invoke-WebRequest') {
            & $fetcher -Uri 'https://example.invalid/client/checksums.txt' -OutFile $outputPath
            if ([IO.File]::ReadAllText($outputPath) -cne $fixtureContent) {
                throw "TestRemoteOnlyFetcherControls/$fetcher positive fixture was not copied"
            }
            Remove-Item -LiteralPath $outputPath -Force
        } else {
            if ((& $fetcher -Uri 'https://example.invalid/client/checksums.txt') -cne $fixtureContent) {
                throw "TestRemoteOnlyFetcherControls/$fetcher positive fixture was not returned"
            }
        }
        foreach ($category in @('cell', 'server', 'worker', 'postgres')) {
            $refused = $false
            $result = $null
            try {
                if ($fetcher -eq 'Invoke-WebRequest') {
                    $result = & $fetcher -Uri "https://example.invalid/$category/checksums.txt" -OutFile $outputPath
                } else {
                    $result = & $fetcher -Uri "https://example.invalid/$category/checksums.txt"
                }
            } catch { $refused = $_.Exception.Message -ceq 'remote_only_boundary' }
            if (-not $refused) { throw "TestRemoteOnlyFetcherControls/$fetcher/$category did not refuse" }
            if (-not (Test-Path -LiteralPath $BoundaryMarker) -or [IO.File]::ReadAllText($BoundaryMarker) -cne 'refused') {
                throw "TestRemoteOnlyFetcherControls/$fetcher/$category missing boundary marker"
            }
            if ((Test-Path -LiteralPath $outputPath) -or $null -ne $result) {
                throw "TestRemoteOnlyFetcherControls/$fetcher/$category copied forbidden output"
            }
            Remove-Item -LiteralPath $BoundaryMarker -Force
        }
    }
    foreach ($manager in @('systemctl', 'launchctl', 'schtasks', 'schtasks.exe', 'sc.exe')) {
        $refused = $false
        try { & $manager status synthetic-service } catch { $refused = $_.Exception.Message -ceq 'remote_only_boundary' }
        if (-not $refused) { throw "TestRemoteOnlyServiceControls/$manager did not refuse" }
        if (-not (Test-Path -LiteralPath $BoundaryMarker) -or [IO.File]::ReadAllText($BoundaryMarker) -cne 'refused') {
            throw "TestRemoteOnlyServiceControls/$manager missing boundary marker"
        }
        Remove-Item -LiteralPath $BoundaryMarker -Force
    }
    Write-Host 'PowerShell remote-only boundary controls: 8 URL refusals, 5 service refusals, 2 copy controls passed.'
    exit 0
}
$installerParams = @{ Version = $Version; InstallDir = $InstallDir; NoPathUpdate = $NoPathUpdate }
if ($PSBoundParameters.ContainsKey('ReleaseRoot')) { $installerParams['ReleaseRoot'] = $ReleaseRoot }
& $InstallerPath @installerParams
'@ | Set-Content -LiteralPath $wrapper -Encoding UTF8
    return $wrapper
}

function Test-WSRemoteBoundaryControl {
    param([string]$Wrapper, [string]$TemporaryRoot)
    $fixture = Join-Path $TemporaryRoot 'boundary-control-fixture'
    [IO.File]::WriteAllText($fixture, 'synthetic local downloader fixture')
    $powerShell = Join-Path $PSHOME 'pwsh'
    if ($env:OS -eq 'Windows_NT') { $powerShell = Join-Path $PSHOME 'pwsh.exe' }
    & $powerShell -NoLogo -NoProfile -NonInteractive -File $Wrapper `
        -BoundaryMarker $script:remoteBoundaryMarker -BoundaryControlsOnly -BoundaryFixture $fixture
    if ($LASTEXITCODE -ne 0) { throw 'TestRemoteOnlyBoundaryControls child failed' }
    if (Test-Path -LiteralPath $script:remoteBoundaryMarker) {
        throw 'TestRemoteOnlyBoundaryControls left a boundary marker before installer tests'
    }
}

function New-WSSetBearingRelease {
    param([string]$RepositoryRoot, [string]$PlainRoot, [string]$SetRoot, [string]$Version)
    $folder = Join-Path $SetRoot "v$Version"
    New-Item -ItemType Directory -Path $folder -Force | Out-Null
    foreach ($name in @("witself_${Version}_windows_amd64.zip", 'checksums.txt')) {
        Copy-Item -LiteralPath (Join-Path (Join-Path $PlainRoot "v$Version") $name) -Destination $folder
    }

    # scripts/component-set-release.sh set_names, payload_names, sign and publish.
    $archives = @(
        "witself-set-app_${Version}_linux_amd64.tar.gz"
        "witself-set-service-host_${Version}_linux_amd64.zip"
        "witself-set-server_${Version}_linux_amd64.zip"
        "witself-set-worker_${Version}_linux_amd64.zip"
        'postgresql-16.9-linux-amd64.zip'
    )
    $payload = @('component-set-licenses.txt', 'component-set.sbom.json') + $archives +
        @($archives | ForEach-Object { "$_.sbom.json" })
    $componentChecks = foreach ($name in $payload) {
        $path = Join-Path $folder $name
        [IO.File]::WriteAllText($path, "Component payload fixture for $name")
        $digest = (Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash.ToLowerInvariant()
        "$digest  $name"
    }
    $componentChecks | Set-Content -LiteralPath (Join-Path $folder 'component-set-checksums.txt') -Encoding Ascii
    [IO.File]::WriteAllText((Join-Path $folder 'component-set-checksums.txt.sigstore.json'), '{}')

    # The workflow publishes Linux assets. Add the separately issued authority
    # names and the test-only Windows app selected by the verifier stand-in.
    $vectors = Join-Path $RepositoryRoot 'internal/localcell/trust/testdata/vectors'
    Copy-Item -LiteralPath (Join-Path $vectors 'setup-delegation.json') -Destination (Join-Path $folder 'delegation.json')
    Copy-Item -LiteralPath (Join-Path $vectors 'setup-delegation.json.sig.json') -Destination (Join-Path $folder 'delegation.json.sig.json')
    Copy-Item -LiteralPath (Join-Path $vectors 'positive-windows.json') -Destination (Join-Path $folder 'component-set.json')
    Copy-Item -LiteralPath (Join-Path $vectors 'positive-windows.json.sig.json') -Destination (Join-Path $folder 'component-set.json.sig.json')
    Copy-Item -LiteralPath (Join-Path $folder "witself_${Version}_windows_amd64.zip") `
        -Destination (Join-Path $folder "witself-set-app_${Version}_windows_amd64.zip")
}

function New-WSVerifierStandInInstaller {
    param([string]$Installer, [string]$TemporaryRoot)
    # Keep the production selector and install flow. The native smoke also
    # runs under Windows PowerShell 5.1, which cannot load the real verifier.
    $source = [IO.File]::ReadAllText($Installer)
    $verifierBody = Get-InstallerFunctionBody $Installer 'Get-WSVerifiedComponentSet' -AsSource
    $standIn = @'
    param([string]$Directory, [string]$RootPEM, [string]$ExpectedTag)
    [IO.File]::WriteAllText($global:WSReleaseVerifierMarker, 'called')
    if ($RootPEM -and -not (Test-Path -LiteralPath $RootPEM -PathType Leaf)) { throw 'state_io' }
    foreach ($name in @('component-set.json', 'component-set.json.sig.json', 'delegation.json', 'delegation.json.sig.json')) {
        if (-not (Test-Path -LiteralPath (Join-Path $Directory $name) -PathType Leaf)) { throw 'state_io' }
    }
    $name = "witself-set-app_$($ExpectedTag.TrimStart('v'))_windows_amd64.zip"
    $digest = (Get-FileHash -LiteralPath (Join-Path $Directory $name) -Algorithm SHA256).Hash
    $receipt = [pscustomobject]@{
        Accepted = @{ release_tag = $ExpectedTag }
        Archive = @{ format = 'zip'; name = $name; sha256 = $digest }
    }
    $receipt | Add-Member -MemberType ScriptMethod -Name App -Value {
        param([string]$OS, [string]$Architecture)
        if ($OS -cne 'windows' -or $Architecture -cne 'amd64') { throw 'wrong_platform' }
        return $this.Archive
    }
    $receipt | Add-Member -MemberType ScriptMethod -Name CheckArchive -Value {
        param([string]$Path, [hashtable]$Archive)
        if ((Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash -cne $Archive['sha256']) {
            throw 'archive_digest_mismatch'
        }
    }
    return $receipt
'@
    $copy = Join-Path $TemporaryRoot 'set-bearing-install.ps1'
    $instrumented = $source.Replace($verifierBody, "{`n$standIn`n}")
    if ($instrumented -ceq $source) { throw 'could not instrument the installer verifier' }
    [IO.File]::WriteAllText($copy, $instrumented)
    return $copy
}

function Invoke-WSSetBearingInstall {
    param([string]$Installer, [string]$FixtureRoot, [string]$InstallDir, [string]$Version, [string]$Branch)
    if (Test-Path -LiteralPath $InstallDir) { Remove-Item -LiteralPath $InstallDir -Recurse -Force }
    $stdout = "$InstallDir.stdout"
    $stderr = "$InstallDir.stderr"
    $requests = "$InstallDir.requests"
    $verifier = "$InstallDir.verifier"
    foreach ($log in @($stdout, $stderr, $requests)) { [IO.File]::WriteAllText($log, '') }
    if (Test-Path -LiteralPath $verifier) { Remove-Item -LiteralPath $verifier }
    $arguments = @(
        '-NoLogo', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
        '-File', $script:remoteOnlyWrapper, '-InstallerPath', $Installer,
        '-BoundaryMarker', $script:remoteBoundaryMarker, '-Version', $Version,
        '-InstallDir', $InstallDir, '-NoPathUpdate', '-ReleaseFixtureRoot', $FixtureRoot,
        '-RequestLog', $requests, '-VerifierMarker', $verifier
    )
    if ($Branch -ceq 'Folder') { $arguments += @('-ReleaseRoot', $FixtureRoot) }
    $previousErrorActionPreference = $ErrorActionPreference
    try {
        $ErrorActionPreference = 'Continue'
        $windowsPowerShell = Join-Path $PSHOME 'powershell.exe'
        if (-not (Test-Path -LiteralPath $windowsPowerShell)) { $windowsPowerShell = (Get-Command pwsh -ErrorAction Stop).Source }
        & $windowsPowerShell @arguments 1> $stdout 2> $stderr
        $exitCode = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $previousErrorActionPreference
    }
    if (Test-Path -LiteralPath $script:remoteBoundaryMarker) {
        throw "TestWSSetBearingRelease${Branch} touched a service manager"
    }
    return @{
        ExitCode = $exitCode
        Requests = [IO.File]::ReadAllText($requests)
        VerifierCalled = Test-Path -LiteralPath $verifier
        Stdout = [IO.File]::ReadAllText($stdout)
        Stderr = [IO.File]::ReadAllText($stderr)
    }
}

function Test-WSSetBearingRelease {
    param([string]$RepositoryRoot, [string]$Installer, [string]$FixtureRoot, [string]$TemporaryRoot, [string]$Version)
    $setRoot = Join-Path $TemporaryRoot 'set-bearing-releases'
    New-WSSetBearingRelease $RepositoryRoot $FixtureRoot $setRoot $Version
    $instrumented = New-WSVerifierStandInInstaller $Installer $TemporaryRoot
    $installDir = Join-Path $TemporaryRoot 'set-bearing-install'
    $trustRoot = Join-Path $RepositoryRoot 'internal/localcell/trust/testdata/keys/TEST-ONLY-root-a.public.pem'
    $ordinaryRequests = "witself_${Version}_windows_amd64.zip`nchecksums.txt`n"
    $setRequests = "witself-set-app_${Version}_windows_amd64.zip`n"
    $previousReleaseRoot = $env:WS_RELEASE_ROOT
    $previousComponentSet = $env:WS_COMPONENT_SET_DIR
    $previousRootPEM = $env:WS_TRUST_ROOT_PEM_FILE
    $previousClock = $env:WS_UNTRUSTED_CLOCK
    try {
        $env:WS_RELEASE_ROOT = $null
        $env:WS_UNTRUSTED_CLOCK = $null
        foreach ($branch in @('Network', 'Folder')) {
            $row = "TestWSSetBearingRelease$branch"
            $env:WS_COMPONENT_SET_DIR = $null
            $env:WS_TRUST_ROOT_PEM_FILE = $null
            $baseline = Invoke-WSSetBearingInstall $instrumented $FixtureRoot $installDir $Version $branch
            if ($baseline.ExitCode -ne 0 -or $baseline.Requests -cne $ordinaryRequests -or $baseline.VerifierCalled) {
                throw "$row/plain did not use the ordinary archives and checksums"
            }
            $primary = Join-Path $installDir 'witself.exe'
            $alias = Join-Path $installDir 'ws.exe'
            $baselinePrimary = (Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash
            $baselineAlias = (Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash
            if ($baselinePrimary -cne $baselineAlias) { throw "$row/plain installed an unequal alias" }

            foreach ($mode in @('Default', 'RootOnly')) {
                if ($mode -ceq 'RootOnly') { $env:WS_TRUST_ROOT_PEM_FILE = $trustRoot }
                $actual = Invoke-WSSetBearingInstall $instrumented $setRoot $installDir $Version $branch
                if ($actual.VerifierCalled) { throw "$row/$mode called the component verifier" }
                if ($actual.Requests -cne $ordinaryRequests) { throw "$row/$mode changed the release item requests" }
                if ($actual.ExitCode -ne 0) { throw "$row/$mode did not install" }
                if ($actual.Stdout -cne $baseline.Stdout) { throw "$row/$mode changed stdout" }
                if ($actual.Stderr -cne $baseline.Stderr) { throw "$row/$mode changed stderr" }
                if ((Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash -cne $baselinePrimary) {
                    throw "$row/$mode changed witself.exe bytes"
                }
                if ((Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash -cne $baselineAlias) {
                    throw "$row/$mode changed ws.exe bytes"
                }
            }

            $env:WS_COMPONENT_SET_DIR = Join-Path $setRoot "v$Version"
            $positive = Invoke-WSSetBearingInstall $instrumented $setRoot $installDir $Version $branch
            if (-not $positive.VerifierCalled) { throw "$row/ExplicitSet did not call the component verifier" }
            if ($positive.Requests -cne $setRequests) { throw "$row/ExplicitSet did not request only the Windows set app" }
            if ($positive.ExitCode -ne 0 -or $positive.Stdout.Trim() -cne 'accepted' -or $positive.Stderr) {
                throw "$row/ExplicitSet did not accept the component archive"
            }
            if ((Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash -cne $baselinePrimary -or
                (Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash -cne $baselineAlias) {
                throw "$row/ExplicitSet did not install the fixture app and alias"
            }
            Write-Host "$row passed for default, root-only, and explicit installs."
        }
    } finally {
        $env:WS_RELEASE_ROOT = $previousReleaseRoot
        $env:WS_COMPONENT_SET_DIR = $previousComponentSet
        $env:WS_TRUST_ROOT_PEM_FILE = $previousRootPEM
        $env:WS_UNTRUSTED_CLOCK = $previousClock
    }
}

$repositoryRoot = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$installer = Join-Path $repositoryRoot 'install.ps1'
$temporaryRoot = Join-Path ([IO.Path]::GetTempPath()) ("witself-install-smoke-" + [Guid]::NewGuid().ToString('N'))
$installDir = $null
$pathFixture = $null
New-Item -ItemType Directory -Path $temporaryRoot | Out-Null
$previousWitselfHome = $env:WITSELF_HOME
$previousDshHome = $env:DSH_HOME
$previousComponentSet = $env:WS_COMPONENT_SET_DIR
$previousRootPEM = $env:WS_TRUST_ROOT_PEM_FILE
$previousClock = $env:WS_UNTRUSTED_CLOCK
$env:WITSELF_HOME = Join-Path $temporaryRoot 'witself-home'
$env:DSH_HOME = Join-Path $temporaryRoot 'dsh-home'
$env:WS_COMPONENT_SET_DIR = ''
$env:WS_TRUST_ROOT_PEM_FILE = ''
$env:WS_UNTRUSTED_CLOCK = ''
try {
    $script:remoteOnlyWrapper = New-RemoteOnlyInstallerWrapper $temporaryRoot
    if ($PSVersionTable.PSVersion.Major -ge 7) {
        Test-WSRemoteBoundaryControl $script:remoteOnlyWrapper $temporaryRoot
        Test-WSBootstrapVerifier $installer $repositoryRoot $temporaryRoot
    } else {
        if ($BootstrapOnly) { throw 'bootstrap_units_require_pwsh7' }
        Write-Host 'NOT_RUN bootstrap_units_require_pwsh7'
    }
    if ($BootstrapOnly) { return }
    if ($env:OS -ne 'Windows_NT') {
        Write-Host 'NOT_RUN native_windows_installer_requires_windows'
        return
    }
    $fixtureRoot = Join-Path $temporaryRoot 'releases'
    $installDir = Join-Path $temporaryRoot 'installed'
    $goodBinary = Join-Path $temporaryRoot 'witself-good.exe'
    New-StampedWitselfBinary $repositoryRoot $goodBinary '9.9.9'

    $pathFixture = Initialize-TestUserPathFixture
    $rawPathBeforeGoReleaserSmoke = Get-TestRawUserPathState
    Test-GoReleaserWindowsArchive `
        $installer `
        $GoReleaserDist `
        $temporaryRoot `
        $InstalledBinaryOutput
    $rawPathAfterGoReleaserSmoke = Get-TestRawUserPathState
    if ($rawPathAfterGoReleaserSmoke.Value -ne $rawPathBeforeGoReleaserSmoke.Value -or
        $rawPathAfterGoReleaserSmoke.Kind -ne $rawPathBeforeGoReleaserSmoke.Kind) {
        throw 'exact GoReleaser archive smoke changed user PATH despite -NoPathUpdate'
    }

    # The installer also replaces a program that is running. "witself update"
    # always does, because it starts the installer itself; its tests cover both.
    Push-Location $repositoryRoot
    try {
        & go test ./cmd/witself -run '^TestUpdate(Command|RunsTheInstaller|OriginNeedsTheInstallersPair|InstallerEnvironment)$' -count=1 -timeout=10m
        if ($LASTEXITCODE -ne 0) {
            throw "the update command's tests exited $LASTEXITCODE"
        }
    } finally {
        Pop-Location
    }

    $alternateBinary = Join-Path $temporaryRoot 'witself-alternate.exe'
    New-StampedWitselfBinary $repositoryRoot $alternateBinary '9.9.13'

    New-LocalRelease $fixtureRoot 'v9.9.9' $goodBinary
    New-LocalRelease $fixtureRoot 'v9.9.13' $alternateBinary
    Test-WSDefaultByteIdentity $repositoryRoot $installer $fixtureRoot $temporaryRoot
    Test-WSSetBearingRelease $repositoryRoot $installer $fixtureRoot $temporaryRoot '9.9.9'
    Set-Content `
        -LiteralPath (Join-Path $fixtureRoot 'latest.json') `
        -Value '{"tag_name":"v9.9.9"}' `
        -Encoding Ascii

    if ((Invoke-Installer $installer $fixtureRoot $installDir '' $false) -ne 0) {
        throw 'latest-version local installer smoke failed'
    }
    if ((Get-UserPathEntryCount $installDir) -ne 1) {
        throw 'default installer did not add the install directory to the user PATH exactly once'
    }
    $rawPathAfterInstall = Get-TestRawUserPathState
    if ($rawPathAfterInstall.Kind -ne [Microsoft.Win32.RegistryValueKind]::ExpandString -or
        -not $rawPathAfterInstall.Value.Contains($pathFixture.Sentinel)) {
        throw 'installer expanded or changed the kind of an unrelated REG_EXPAND_SZ user PATH entry'
    }
    $pathFixture.ExpectedRaw = $rawPathAfterInstall.Value
    $primary = Join-Path $installDir 'witself.exe'
    $alias = Join-Path $installDir 'ws.exe'
    foreach ($path in @($primary, $alias)) {
        if (-not (Test-Path -LiteralPath $path -PathType Leaf)) {
            throw "installer did not create $path"
        }
        & $path version | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "$path failed to run"
        }
    }

    if ((Invoke-Installer $installer $fixtureRoot $installDir 'v9.9.9' $false) -ne 0) {
        throw 'idempotent explicit-version installer smoke failed'
    }
    if ((Get-UserPathEntryCount $installDir) -ne 1) {
        throw 'idempotent installer duplicated the install directory in the user PATH'
    }
    $primaryBefore = (Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash
    $aliasBefore = (Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash

    # Checksum success does not authorize arbitrary ZIP contents. The release
    # archive contract is one regular root witself.exe and nothing else.
    New-LocalReleaseWithExtraArchiveEntry $fixtureRoot 'v9.9.15' $goodBinary
    if ((Invoke-Installer $installer $fixtureRoot $installDir 'v9.9.15' $true) -eq 0) {
        throw 'installer accepted a release archive with an unexpected extra entry'
    }
    if ((Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash -ne $primaryBefore -or
        (Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash -ne $aliasBefore) {
        throw 'archive-shape rejection changed the installed witself.exe or ws.exe bytes'
    }

    New-LocalReleaseWithNonRegularArchiveEntry $fixtureRoot 'v9.9.16'
    if ((Invoke-Installer $installer $fixtureRoot $installDir 'v9.9.16' $true) -eq 0) {
        throw 'installer accepted a non-regular release archive entry'
    }
    if ((Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash -ne $primaryBefore -or
        (Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash -ne $aliasBefore) {
        throw 'non-regular archive rejection changed the installed witself.exe or ws.exe bytes'
    }

    # Exercise the documented File.Replace 1177 namespace layout directly:
    # replacement remains staged, the old target is at backup, and the canonical
    # target is absent. Parse the production function body so this cannot drift
    # into a separate test-only implementation.
    $restoreInstalledFile = Get-InstallerFunctionBody $installer 'Restore-InstalledFile'
    $partialRoot = Join-Path $temporaryRoot 'replace-1177'
    New-Item -ItemType Directory -Path $partialRoot | Out-Null
    $partialTarget = Join-Path $partialRoot 'witself.exe'
    $partialBackup = Join-Path $partialRoot '.witself.exe.backup'
    $partialReplacement = Join-Path $partialRoot '.witself.exe.stage'
    $partialTargetQuarantine = Join-Path $partialRoot '.witself.exe.rollback-target'
    $partialBackupQuarantine = Join-Path $partialRoot '.witself.exe.rollback-backup'
    [IO.File]::WriteAllText($partialBackup, 'original partial target', [Text.Encoding]::ASCII)
    [IO.File]::WriteAllText($partialReplacement, 'staged replacement', [Text.Encoding]::ASCII)
    $partialOriginalHash = (Get-FileHash -LiteralPath $partialBackup -Algorithm SHA256).Hash.ToLowerInvariant()
    $partialReplacementHash = (Get-FileHash -LiteralPath $partialReplacement -Algorithm SHA256).Hash.ToLowerInvariant()
    & $restoreInstalledFile `
        $partialTarget `
        $partialBackup `
        $true `
        $true `
        $partialReplacementHash `
        $partialOriginalHash `
        $partialOriginalHash `
        $partialTargetQuarantine `
        $partialBackupQuarantine
    if ((Get-Content -LiteralPath $partialTarget -Raw) -ne 'original partial target' -or
        -not (Test-Path -LiteralPath $partialReplacement -PathType Leaf) -or
        (Test-Path -LiteralPath $partialBackup) -or
        (Test-Path -LiteralPath $partialTargetQuarantine) -or
        (Test-Path -LiteralPath $partialBackupQuarantine)) {
        throw '1177 partial File.Replace layout did not restore the old target conservatively'
    }

    # Defender-style on-access scans hold freshly written executables open
    # without delete sharing just long enough for File.Replace to fail with a
    # transient sharing violation. Drive the production Install-StagedFile path
    # from parsed installer bodies against a held target, stubbing Start-Sleep
    # so the bounded backoff schedule is observable and release timing is
    # deterministic: the hold clears only during the second backoff, so success
    # proves the third attempt performed the replacement.
    $mutationFunctionNames = @(
        'Assert-ReplaceableTarget',
        'Invoke-StagedFileMutation',
        'Install-StagedFile'
    )
    foreach ($name in $mutationFunctionNames) {
        Set-Item -LiteralPath "Function:$name" -Value (Get-InstallerFunctionBody $installer $name)
    }
    $script:retryObservedDelays = @()
    $script:retryHold = $null
    # Functions shadow cmdlets during command resolution, so the parsed
    # production bodies observe this stub instead of the real Start-Sleep.
    Set-Item -LiteralPath 'Function:Start-Sleep' -Value {
        param([int]$Milliseconds)
        $script:retryObservedDelays += $Milliseconds
        if ($script:retryObservedDelays.Count -eq 2 -and $null -ne $script:retryHold) {
            $script:retryHold.Dispose()
            $script:retryHold = $null
        }
    }
    try {
        $retryRoot = Join-Path $temporaryRoot 'replace-retry'
        New-Item -ItemType Directory -Path $retryRoot | Out-Null
        $retryTarget = Join-Path $retryRoot 'witself.exe'
        $retryBackup = Join-Path $retryRoot '.witself.exe.backup'
        $retryStage = Join-Path $retryRoot '.witself.exe.stage'
        [IO.File]::WriteAllText($retryTarget, 'installed original', [Text.Encoding]::ASCII)
        [IO.File]::WriteAllText($retryStage, 'staged replacement', [Text.Encoding]::ASCII)
        $retryExpectedOriginalHash = (Get-FileHash -LiteralPath $retryTarget -Algorithm SHA256).Hash.ToLowerInvariant()
        $script:retryHold = [IO.File]::Open(
            $retryTarget,
            [IO.FileMode]::Open,
            [IO.FileAccess]::Read,
            [IO.FileShare]::Read
        )
        $retryHadOriginal = $false
        $retryChanged = $false
        $retryOriginalHash = $null
        Install-StagedFile `
            $retryStage `
            $retryTarget `
            $retryBackup `
            ([ref]$retryHadOriginal) `
            ([ref]$retryChanged) `
            ([ref]$retryOriginalHash)
        if (@($script:retryObservedDelays).Count -ne 2 -or
            $script:retryObservedDelays[0] -ne 250 -or
            $script:retryObservedDelays[1] -ne 500) {
            throw 'transient-hold replacement did not follow the bounded 250ms/500ms backoff schedule'
        }
        if ((Get-Content -LiteralPath $retryTarget -Raw) -ne 'staged replacement' -or
            (Get-Content -LiteralPath $retryBackup -Raw) -ne 'installed original' -or
            (Test-Path -LiteralPath $retryStage) -or
            -not $retryHadOriginal -or
            -not $retryChanged -or
            $retryOriginalHash -ne $retryExpectedOriginalHash) {
            throw 'transient-hold replacement did not complete after the hold cleared'
        }

        # A hold that never clears must exhaust the bounded schedule and
        # surface the in-use failure with the untouched layout preserved.
        $exhaustRoot = Join-Path $temporaryRoot 'replace-retry-exhausted'
        New-Item -ItemType Directory -Path $exhaustRoot | Out-Null
        $exhaustTarget = Join-Path $exhaustRoot 'witself.exe'
        $exhaustBackup = Join-Path $exhaustRoot '.witself.exe.backup'
        $exhaustStage = Join-Path $exhaustRoot '.witself.exe.stage'
        [IO.File]::WriteAllText($exhaustTarget, 'installed original', [Text.Encoding]::ASCII)
        [IO.File]::WriteAllText($exhaustStage, 'staged replacement', [Text.Encoding]::ASCII)
        $script:retryObservedDelays = @()
        $exhaustHold = [IO.File]::Open(
            $exhaustTarget,
            [IO.FileMode]::Open,
            [IO.FileAccess]::Read,
            [IO.FileShare]::Read
        )
        $exhaustFailure = $null
        try {
            Invoke-StagedFileMutation $exhaustStage $exhaustTarget $exhaustBackup
        } catch {
            $exhaustFailure = $_.Exception.Message
        } finally {
            $exhaustHold.Dispose()
        }
        if ($null -eq $exhaustFailure) {
            throw 'a persistent hold did not fail the staged replacement'
        }
        if (@($script:retryObservedDelays).Count -ne 3 -or
            $script:retryObservedDelays[0] -ne 250 -or
            $script:retryObservedDelays[1] -ne 500 -or
            $script:retryObservedDelays[2] -ne 1000) {
            throw 'persistent-hold replacement did not exhaust the bounded 250ms/500ms/1s schedule'
        }
        if ((Get-Content -LiteralPath $exhaustTarget -Raw) -ne 'installed original' -or
            (Get-Content -LiteralPath $exhaustStage -Raw) -ne 'staged replacement' -or
            (Test-Path -LiteralPath $exhaustBackup)) {
            throw 'exhausted replacement retries did not leave the untouched pre-mutation layout'
        }
    } finally {
        if ($null -ne $script:retryHold) {
            $script:retryHold.Dispose()
            $script:retryHold = $null
        }
        Remove-Item -LiteralPath 'Function:Start-Sleep'
        foreach ($name in $mutationFunctionNames) {
            Remove-Item -LiteralPath "Function:$name"
        }
    }

    # A second installer must not enter the mutation transaction while the
    # install-directory lock is held, and a timeout must leave the pair intact.
    $installLockPath = Join-Path $installDir '.witself-install.lock'
    $heldInstallLock = [IO.File]::Open(
        $installLockPath,
        [IO.FileMode]::OpenOrCreate,
        [IO.FileAccess]::ReadWrite,
        [IO.FileShare]::None
    )
    $previousLockTimeout = $env:WS_INSTALL_LOCK_TIMEOUT_MS
    try {
        $env:WS_INSTALL_LOCK_TIMEOUT_MS = '200'
        if ((Invoke-Installer $installer $fixtureRoot $installDir 'v9.9.9' $true) -eq 0) {
            throw 'installer ignored the held install-directory transaction lock'
        }
    } finally {
        $env:WS_INSTALL_LOCK_TIMEOUT_MS = $previousLockTimeout
        $heldInstallLock.Dispose()
    }
    if ((Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash -ne $primaryBefore -or
        (Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash -ne $aliasBefore) {
        throw 'install-lock timeout changed the installed witself.exe or ws.exe bytes'
    }

    # File.Replace may fail before changing either input (for example, when a
    # process has the destination open without delete sharing). The installer
    # must recognize that unchanged/no-backup state and restore the other alias.
    $heldAlias = [IO.File]::Open(
        $alias,
        [IO.FileMode]::Open,
        [IO.FileAccess]::Read,
        [IO.FileShare]::Read
    )
    try {
        if ((Invoke-Installer $installer $fixtureRoot $installDir 'v9.9.13' $true) -eq 0) {
            throw 'installer unexpectedly replaced an alias held without delete sharing'
        }
    } finally {
        $heldAlias.Dispose()
    }
    if ((Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash -ne $primaryBefore -or
        (Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash -ne $aliasBefore) {
        throw 'benign File.Replace failure did not leave the prior executable pair intact'
    }

    New-LocalRelease $fixtureRoot 'v9.9.10' $goodBinary
    $mismatchChecksums = Join-Path (Join-Path $fixtureRoot 'v9.9.10') 'checksums.txt'
    $mismatchAsset = 'witself_9.9.10_windows_amd64.zip'
    Set-Content -LiteralPath $mismatchChecksums -Value "$('0' * 64)  $mismatchAsset" -Encoding Ascii
    if ((Invoke-Installer $installer $fixtureRoot $installDir 'v9.9.10' $true) -eq 0) {
        throw 'installer accepted an archive whose checksum did not match'
    }
    if ((Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash -ne $primaryBefore -or
        (Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash -ne $aliasBefore) {
        throw 'checksum rejection changed the installed witself.exe or ws.exe bytes'
    }

    # A runnable, correctly checksummed binary is still rejected when its
    # embedded version does not match the requested release tag.
    New-LocalRelease $fixtureRoot 'v9.9.14' $goodBinary
    if ((Invoke-Installer $installer $fixtureRoot $installDir 'v9.9.14' $true) -eq 0) {
        throw 'installer accepted a checksummed runnable binary with the wrong version'
    }
    if ((Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash -ne $primaryBefore -or
        (Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash -ne $aliasBefore) {
        throw 'version mismatch changed the installed witself.exe or ws.exe bytes'
    }

    $badSource = Join-Path $temporaryRoot 'bad-main.go'
    $badBinary = Join-Path $temporaryRoot 'witself-bad.exe'
    Set-Content -LiteralPath $badSource -Encoding Ascii -Value @'
package main

import (
    "fmt"
    "os"
)

func main() {
    if marker := os.Getenv("WITSELF_TEST_POSTCOMMIT_COUNTER"); marker != "" {
        if _, err := os.Stat(marker); err == nil {
            os.Exit(23)
        }
        _ = os.WriteFile(marker, []byte("staged\n"), 0o600)
    }
    fmt.Println("witself 9.9.11 (commit installer-smoke, built synthetic)")
}
'@
    $previousGoProxy = $env:GOPROXY
    $previousGoSumDB = $env:GOSUMDB
    $previousGoToolchain = $env:GOTOOLCHAIN
    try {
        $env:GOPROXY = 'off'
        $env:GOSUMDB = 'off'
        $env:GOTOOLCHAIN = 'local'
        & go build -o $badBinary $badSource
        if ($LASTEXITCODE -ne 0) {
            throw "offline go build for failing installer fixture exited $LASTEXITCODE"
        }
    } finally {
        $env:GOPROXY = $previousGoProxy
        $env:GOSUMDB = $previousGoSumDB
        $env:GOTOOLCHAIN = $previousGoToolchain
    }
    New-LocalRelease $fixtureRoot 'v9.9.11' $badBinary
    $postcommitCounter = Join-Path $temporaryRoot 'postcommit-counter'
    $previousPostcommitCounter = $env:WITSELF_TEST_POSTCOMMIT_COUNTER
    try {
        $env:WITSELF_TEST_POSTCOMMIT_COUNTER = $postcommitCounter
        if ((Invoke-Installer $installer $fixtureRoot $installDir 'v9.9.11' $true) -eq 0) {
            throw 'installer accepted a binary that failed its post-commit self-test'
        }
    } finally {
        $env:WITSELF_TEST_POSTCOMMIT_COUNTER = $previousPostcommitCounter
    }
    if (-not (Test-Path -LiteralPath $postcommitCounter -PathType Leaf)) {
        throw 'post-commit rollback fixture did not pass its staged version check'
    }
    if ((Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash -ne $primaryBefore -or
        (Get-FileHash -LiteralPath $alias -Algorithm SHA256).Hash -ne $aliasBefore) {
        throw 'failed upgrade did not restore the prior witself.exe and ws.exe bytes'
    }
    & $primary version | Out-Null
    if ($LASTEXITCODE -ne 0) {
        throw 'restored Witself binary does not run'
    }

    # A failed self-test must not let rollback overwrite a file another process
    # changed after installation. This fixture changes ws.exe from the primary
    # binary's version command immediately before returning failure.
    $concurrentSource = Join-Path $temporaryRoot 'concurrent-main.go'
    $concurrentBinary = Join-Path $temporaryRoot 'witself-concurrent.exe'
    Set-Content -LiteralPath $concurrentSource -Encoding Ascii -Value @'
package main

import (
    "fmt"
    "os"
)

func main() {
    counter := os.Getenv("WITSELF_TEST_CONCURRENT_COUNTER")
    if counter != "" {
        if _, err := os.Stat(counter); err == nil {
            if path := os.Getenv("WITSELF_TEST_CONCURRENT_ALIAS"); path != "" {
                _ = os.WriteFile(path, []byte("concurrent user file\n"), 0o600)
            }
            os.Exit(24)
        }
        _ = os.WriteFile(counter, []byte("staged\n"), 0o600)
    }
    fmt.Println("witself 9.9.12 (commit installer-smoke, built synthetic)")
}
'@
    $previousGoProxy = $env:GOPROXY
    $previousGoSumDB = $env:GOSUMDB
    $previousGoToolchain = $env:GOTOOLCHAIN
    try {
        $env:GOPROXY = 'off'
        $env:GOSUMDB = 'off'
        $env:GOTOOLCHAIN = 'local'
        & go build -o $concurrentBinary $concurrentSource
        if ($LASTEXITCODE -ne 0) {
            throw "offline go build for concurrent installer fixture exited $LASTEXITCODE"
        }
    } finally {
        $env:GOPROXY = $previousGoProxy
        $env:GOSUMDB = $previousGoSumDB
        $env:GOTOOLCHAIN = $previousGoToolchain
    }
    New-LocalRelease $fixtureRoot 'v9.9.12' $concurrentBinary
    $previousConcurrentAlias = $env:WITSELF_TEST_CONCURRENT_ALIAS
    $previousConcurrentCounter = $env:WITSELF_TEST_CONCURRENT_COUNTER
    $concurrentCounter = Join-Path $temporaryRoot 'concurrent-counter'
    try {
        $env:WITSELF_TEST_CONCURRENT_ALIAS = $alias
        $env:WITSELF_TEST_CONCURRENT_COUNTER = $concurrentCounter
        if ((Invoke-Installer $installer $fixtureRoot $installDir 'v9.9.12' $true) -eq 0) {
            throw 'installer accepted a self-test that failed after a concurrent target edit'
        }
    } finally {
        $env:WITSELF_TEST_CONCURRENT_ALIAS = $previousConcurrentAlias
        $env:WITSELF_TEST_CONCURRENT_COUNTER = $previousConcurrentCounter
    }
    if ((Get-Content -LiteralPath $alias -Raw) -ne "concurrent user file`n") {
        throw 'rollback overwrote the concurrently changed ws.exe target'
    }
    if ((Get-FileHash -LiteralPath $primary -Algorithm SHA256).Hash -ne $primaryBefore) {
        throw 'concurrent-edit refusal did not restore the unchanged primary target'
    }
    $retainedAliasBackups = @(
        Get-ChildItem -LiteralPath $installDir -File |
            Where-Object { $_.Name -like '.ws.exe.backup.*' }
    )
    if ($retainedAliasBackups.Count -ne 1 -or
        (Get-FileHash -LiteralPath $retainedAliasBackups[0].FullName -Algorithm SHA256).Hash -ne $aliasBefore) {
        throw 'concurrent-edit refusal did not retain the prior ws.exe recovery backup'
    }

    if ((Get-UserPathEntryCount $installDir) -ne 1) {
        throw 'installer failure smokes changed the guarded user PATH entry despite -NoPathUpdate'
    }
    $rawPathAfterFailures = Get-TestRawUserPathState
    if ($rawPathAfterFailures.Kind -ne [Microsoft.Win32.RegistryValueKind]::ExpandString -or
        $rawPathAfterFailures.Value -ne $pathFixture.ExpectedRaw) {
        throw 'installer failure smokes changed the raw user PATH or registry value kind'
    }

    Restore-TestUserPathFixture $installDir $pathFixture
    $restoredPath = Get-TestRawUserPathState
    if ($restoredPath.Exists -ne $pathFixture.Original.Exists -or
        ($restoredPath.Exists -and
            ($restoredPath.Value -ne $pathFixture.Original.Value -or
                $restoredPath.Kind -ne $pathFixture.Original.Kind))) {
        throw 'selective installer smoke cleanup did not restore the original raw user PATH and kind'
    }
    $pathFixture = $null
    Write-Host 'Windows installer smoke passed.'
} finally {
    $env:WITSELF_HOME = $previousWitselfHome
    $env:DSH_HOME = $previousDshHome
    $env:WS_COMPONENT_SET_DIR = $previousComponentSet
    $env:WS_TRUST_ROOT_PEM_FILE = $previousRootPEM
    $env:WS_UNTRUSTED_CLOCK = $previousClock
    try {
        Restore-TestUserPathFixture $installDir $pathFixture
    } finally {
        if (Test-Path -LiteralPath $temporaryRoot) {
            Remove-Item -LiteralPath $temporaryRoot -Recurse -Force
        }
    }
}

# Expected negative installer cases leave LASTEXITCODE nonzero even after every
# assertion and cleanup succeeds. Set the script process result explicitly.
exit 0
