# Generates a Markdown context snapshot from Git state and STATUS.md and copies it to the clipboard.
[CmdletBinding()]
param()

$ErrorActionPreference = 'Stop'

# Ensure git is available and the current directory is inside a Git repository.
$gitCmd = Get-Command git -ErrorAction SilentlyContinue
if (-not $gitCmd) {
    Write-Error 'Git is not installed or not available in PATH.'
    exit 1
}

$repoRoot = (& git rev-parse --show-toplevel 2>$null)
if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($repoRoot)) {
    Write-Error 'Not inside a Git repository. Run this script from within the MovieList repository.'
    exit 1
}
$repoRoot = $repoRoot.Trim()

# Locate STATUS.md in the repository root.
$statusFile = Join-Path $repoRoot 'STATUS.md'
if (-not (Test-Path -LiteralPath $statusFile -PathType Leaf)) {
    Write-Error "Missing STATUS.md at '$statusFile'."
    exit 1
}

# Collect Git branch, recent commits, and working tree status.
$branch = (& git -C $repoRoot branch --show-current 2>$null)
if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($branch)) {
    $branch = (& git -C $repoRoot rev-parse --short HEAD 2>$null)
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($branch)) {
        $branch = 'unknown'
    } else {
        $branch = "detached ($($branch.Trim()))"
    }
} else {
    $branch = $branch.Trim()
}

$recentCommits = (& git -C $repoRoot log -n 5 --oneline 2>$null) -join "`n"
if ([string]::IsNullOrWhiteSpace($recentCommits)) {
    $recentCommits = '(no commits)'
}

$gitStatus = (& git -C $repoRoot status -s 2>$null) -join "`n"
if ([string]::IsNullOrWhiteSpace($gitStatus)) {
    $gitStatus = '(clean)'
}

# Read STATUS.md as UTF-8 to preserve Ukrainian text in Windows PowerShell 5.1.
$statusContent = [System.IO.File]::ReadAllText($statusFile, [System.Text.UTF8Encoding]::new($false)).TrimEnd()

$snapshot = @"
# MovieList Context Snapshot

**Branch:** ``$branch``

## Recent Commits
``````text
$recentCommits
``````

## Working Tree (`git status -s`)
``````text
$gitStatus
``````

---

$statusContent
"@

Set-Clipboard -Value $snapshot
Write-Host "Context snapshot copied to clipboard (branch: $branch)."
