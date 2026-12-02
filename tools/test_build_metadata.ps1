$ErrorActionPreference = 'Stop'
$wrapper = Join-Path (Split-Path -Parent $PSScriptRoot) 'build.ps1'
$revision = 'd0ee4c734d46aff07769a7a23ff9557e9dc592b6'
$prefix = 'movielist-app/internal/utils'
$probe = @{ gitAvailable = $true; statusExit = 0; gitStatus = $null; forwarded = @() }

# Substitute only the wrapper's process boundary.
function node { $global:LASTEXITCODE = 0 }
function git {
    $global:LASTEXITCODE = 0
    if ($args[1] -eq 'rev-parse') { return $revision }
    if ($args[1] -ne 'status' -or '--untracked-files=all' -notin $args) {
        throw "Unexpected git invocation: $args"
    }
    $global:LASTEXITCODE = $probe.statusExit
    if ($probe.statusExit -ne 0) { Write-Error 'Git status diagnostic' }
    $probe.gitStatus
}
function wails {
    $probe.forwarded = @($args | Where-Object { $null -ne $_ })
    $global:LASTEXITCODE = 0
}
function Get-Command {
    param($Name, $CommandType)
    if ($Name -ne 'git' -or $CommandType -ne 'Application') { throw 'Unexpected command lookup' }
    if ($probe.gitAvailable) { 'git' }
}
function Assert-Arguments([string[]]$expected) {
    if ((ConvertTo-Json -Compress -InputObject $expected) -cne (ConvertTo-Json -Compress -InputObject $probe.forwarded)) {
        throw "Expected [$($expected -join ' | ')], got [$($probe.forwarded -join ' | ')]"
    }
}

$stamp = "-X $prefix.linkedRevision=$revision -X $prefix.linkedDirty="
& $wrapper -WailsArguments @('-o', 'example.exe')
Assert-Arguments @('build', "-ldflags=${stamp}false", '-o', 'example.exe')

$probe.gitStatus = '?? untracked.txt'
& $wrapper -Dev -WailsArguments @('-m', '-ldflags', '-buildid=stage11 -s', '-nogorebuild')
Assert-Arguments @('dev', '-m', '-ldflags', "-buildid=stage11 -s ${stamp}true", '-nogorebuild')

& $wrapper -WailsArguments @('-ldflags=-s', '--ldflags=-w', '--', '-ldflags=-unused')
Assert-Arguments @('build', '-ldflags=-s', "-ldflags=-w ${stamp}true", '--', '-ldflags=-unused')

$probe.statusExit = 1
& $wrapper -WailsArguments @('-ldflags=-s', '-dryrun')
Assert-Arguments @('build', '-ldflags=-s', '-dryrun')

$probe.gitAvailable = $false
& $wrapper -Dev
Assert-Arguments @('dev')
Write-Output 'Build wrapper metadata checks passed.'
