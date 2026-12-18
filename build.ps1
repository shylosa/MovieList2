param(
    [switch]$Dev,
    [Parameter(ValueFromRemainingArguments = $true)]
    [string[]]$WailsArguments
)

$ErrorActionPreference = 'Stop'

function Get-BuildLinkerFlags {
    param([switch]$Dev)

    $flags = [System.Collections.Generic.List[string]]::new()
    if (-not $Dev) {
        $flags.Add('-X movielist-app/internal/version.BuildMode=release')
    }

    # Windows PowerShell can turn stderr from git.exe into a terminating error.
    $ErrorActionPreference = 'SilentlyContinue'
    if ((Test-Path -LiteralPath .git) -and (Get-Command git -CommandType Application)) {
        $revision = & git --no-optional-locks rev-parse --verify HEAD 2>$null
        if ($LASTEXITCODE -eq 0 -and $revision -is [string] -and
            $revision -cmatch '\A(?:[a-f0-9]{40}|[a-f0-9]{64})\z') {
            $flags.Add("-X movielist-app/internal/version.GitCommit=$revision")
            $status = & git --no-optional-locks status --porcelain=v1 --untracked-files=all --ignore-submodules=none 2>$null
            if ($LASTEXITCODE -eq 0) {
                $dirty = if ($status) { 'true' } else { 'false' }
                $package = 'movielist-app/internal/utils'
                $flags.Add("-X $package.linkedRevision=$revision")
                $flags.Add("-X $package.linkedDirty=$dirty")
            }
        }
    }

    if ($flags.Count -eq 0) { return $null }
    return ($flags -join ' ')
}

function Assert-WailsToolchain {
    $goMod = Get-Content -LiteralPath 'go.mod' -Raw
    if ($goMod -notmatch '(?m)^\s*github\.com/wailsapp/wails/v2\s+(v[^\s]+)') {
        throw 'Unable to determine github.com/wailsapp/wails/v2 version from go.mod'
    }
    $expectedWailsVersion = $Matches[1]

    $activeGoVersion = (& go env GOVERSION 2>$null | Select-Object -First 1)
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($activeGoVersion)) {
        throw 'Unable to determine active Go version via go env GOVERSION'
    }
    $activeGoVersion = $activeGoVersion.Trim()

    $reinstallHint = "go install github.com/wailsapp/wails/v2/cmd/wails@$expectedWailsVersion"
    $wailsCmd = Get-Command wails -CommandType Application -ErrorAction SilentlyContinue
    if (-not $wailsCmd) {
        throw "Wails CLI was not found in PATH. Install the matching version with: $reinstallHint"
    }

    $metaLines = & go version -m $wailsCmd.Source 2>&1
    if ($LASTEXITCODE -ne 0 -or -not $metaLines) {
        throw "Unable to inspect Wails CLI build metadata ($($wailsCmd.Source)). Reinstall with: $reinstallHint"
    }

    $firstLine = [string]($metaLines | Select-Object -First 1)
    $wailsGoVersion = ''
    if ($firstLine -match ':\s+(go[^\s]+)\s*$') {
        $wailsGoVersion = $Matches[1]
    }
    $installedWailsVersion = ''
    foreach ($line in $metaLines) {
        if ([string]$line -match '^\s*mod\s+github\.com/wailsapp/wails/v2\s+(v[^\s]+)') {
            $installedWailsVersion = $Matches[1]
            break
        }
    }

    if ($installedWailsVersion -cne $expectedWailsVersion -or $wailsGoVersion -cne $activeGoVersion) {
        throw "Wails CLI mismatch: found $installedWailsVersion (built with $wailsGoVersion) at $($wailsCmd.Source), expected $expectedWailsVersion (built with $activeGoVersion). Run: $reinstallHint"
    }
}

Push-Location -LiteralPath $PSScriptRoot
try {
    & node scripts/sync-version.mjs
    if ($LASTEXITCODE -ne 0) { throw 'Version synchronization failed' }

    $metadata = Get-BuildLinkerFlags -Dev:$Dev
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
    Assert-WailsToolchain
    $taskWailsCommand = if ($Dev) { 'dev' } else { 'build' }
    & wails $taskWailsCommand @WailsArguments
    if ($LASTEXITCODE -ne 0) { throw 'Wails command failed' }
} finally {
    Pop-Location
}
