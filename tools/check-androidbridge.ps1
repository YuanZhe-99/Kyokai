# Offline equivalent of androidbridge.KotlinSources for this host.
param(
    [Parameter(Mandatory)][string]$NetworkRoot,
    [switch]$Write
)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$namespace = 'com.yuanzhe.kyokai'
$destination = Join-Path $root 'internal/androidhost/kotlin/src/main/kotlin/com/yuanzhe/kyokai'
$names = 'MyGoBridgeClient.kt', 'MyGoCertAllowlist.kt', 'MyGoIdentityProvider.kt', 'MyGoNetworkSnapshot.kt'
$NetworkRoot = (Resolve-Path -LiteralPath $NetworkRoot).Path
$source = Join-Path $NetworkRoot 'androidbridge/android'
# Reject a mismatched SDK checkout even if its package header is valid.
$go = Get-Content (Join-Path $NetworkRoot 'androidbridge/androidbridge.go') -Raw
$certs = Get-Content (Join-Path $source 'MyGoCertAllowlist.kt') -Raw
$pattern = '"[a-f0-9]{64}"'
$pins = @([regex]::Matches($go, $pattern).Value | Sort-Object -Unique)
$androidPins = @([regex]::Matches($certs, $pattern).Value | Sort-Object)
if ($pins.Count -ne 4 -or ($pins -join '') -cne ($androidPins -join '')) { throw 'Signing fingerprint mismatch' }
$utf8 = [Text.UTF8Encoding]::new($false, $true)
$drift = $false
foreach ($name in $names) {
    $raw = $utf8.GetString([IO.File]::ReadAllBytes((Join-Path $source $name))).Replace("`r`n", "`n")
    $prefix = "package dev.mygo`n"
    if (!$raw.StartsWith($prefix, [StringComparison]::Ordinal)) { throw "Unexpected template header in $name" }
    $expected = $utf8.GetBytes("package $namespace`n" + $raw.Substring($prefix.Length))
    $path = Join-Path $destination $name
    if ($Write) { [IO.File]::WriteAllBytes($path, $expected) }
    if (![IO.File]::Exists($path) -or ![Linq.Enumerable]::SequenceEqual([IO.File]::ReadAllBytes($path), $expected)) {
        Write-Warning "Template mismatch in $name"
        $drift = $true
    }
}
if ($drift) { throw 'Android bridge sources differ from the supplied SDK' }
Write-Output "Checked $($names.Count) Android bridge sources"
