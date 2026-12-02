param(
    [switch]$Dev,
    [Parameter(ValueFromRemainingArguments = $true)]
    [string[]]$WailsArguments
)

$ErrorActionPreference = 'Stop'

function Get-GitLinkerFlags {
    # Windows PowerShell can turn stderr from git.exe into a terminating error.
    $ErrorActionPreference = 'SilentlyContinue'
    if (-not (Test-Path -LiteralPath .git) -or -not (Get-Command git -CommandType Application)) { return }

    $revision = & git --no-optional-locks rev-parse --verify HEAD 2>$null
    if ($LASTEXITCODE -ne 0 -or $revision -isnot [string] -or
        $revision -cnotmatch '\A(?:[a-f0-9]{40}|[a-f0-9]{64})\z') { return }
    $status = & git --no-optional-locks status --porcelain=v1 --untracked-files=all --ignore-submodules=none 2>$null
    if ($LASTEXITCODE -ne 0) { return }

    $dirty = if ($status) { 'true' } else { 'false' }
    $package = 'movielist-app/internal/utils'
    "-X $package.linkedRevision=$revision -X $package.linkedDirty=$dirty"
}

Push-Location -LiteralPath $PSScriptRoot
try {
    & node scripts/sync-version.mjs
    if ($LASTEXITCODE -ne 0) { throw 'Version synchronization failed' }

    $metadata = Get-GitLinkerFlags
    if ($metadata) {
        # Wails uses Go's flag parser. The last -ldflags before -- is effective.
        $forward = @($WailsArguments | Where-Object { $null -ne $_ })
        $flagIndex = -1
        for ($i = 0; $i -lt $forward.Count; $i++) {
            if ($forward[$i] -ceq '--') { break }
            if ($forward[$i] -cmatch '^--?ldflags(?:=|$)') {
                $flagIndex = $i
                if ($forward[$i] -cnotmatch '=') { $i++ }
            }
        }
        if ($flagIndex -ge 0) {
            if ($forward[$flagIndex] -cmatch '^--?ldflags=(.*)$') {
                $forward[$flagIndex] = "-ldflags=$($Matches[1]) $metadata"
            } elseif ($flagIndex + 1 -lt $forward.Count) {
                $forward[$flagIndex + 1] += " $metadata"
            }
        } else {
            $forward = @("-ldflags=$metadata") + $forward
        }
        $WailsArguments = $forward
    }
    $taskWailsCommand = if ($Dev) { 'dev' } else { 'build' }
    & wails $taskWailsCommand @WailsArguments
    if ($LASTEXITCODE -ne 0) { throw 'Wails command failed' }
} finally {
    Pop-Location
}
