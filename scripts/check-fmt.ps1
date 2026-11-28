# CI-parity gofmt gate that is immune to working-tree line endings.
#
# Why not plain `gofmt -l cmd internal`? The repo pins `* text=auto eol=lf`
# in .gitattributes, so CI (a fresh checkout) sees LF and passes files that
# a stale working-tree copy still carrying CRLF would fail locally - the
# local gate silently disagreed with CI for 26 files (E4, R4-1). This script
# formats the file content with CRLF normalized away, so it reports exactly
# what CI will report.
#
# Usage:  powershell -File scripts\check-fmt.ps1            # gate (exit 1 on drift)
#         powershell -File scripts\check-fmt.ps1 -Fix       # gofmt -w the real drift
#
# -Fix rewrites files whose normalized content is misformatted (true drift);
# it never touches CRLF-only false positives. To fix a stale CRLF checkout
# itself, re-checkout from the index:  git checkout-index -f -a

param([switch]$Fix)

$ErrorActionPreference = 'Stop'
$goFiles = & git ls-files -- '*.go'
if ($LASTEXITCODE -ne 0) { throw 'git ls-files failed' }

$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
$tempDir = Join-Path ([System.IO.Path]::GetTempPath()) ('freev6-fmt-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tempDir | Out-Null
try {
    $drifted = @()
    foreach ($rel in $goFiles) {
        # Normalize CRLF -> LF in memory: same bytes CI formats, independent of
        # the checkout's line endings. Chinese comments survive the UTF-8 round-trip.
        $bytes = [IO.File]::ReadAllBytes($rel)
        $text = [Text.Encoding]::UTF8.GetString($bytes).Replace("`r`n", "`n")
        $temp = Join-Path $tempDir (([IO.Path]::GetFileName($rel)) + '-' + [guid]::NewGuid().ToString('N').Substring(0, 8) + '.go')
        [IO.File]::WriteAllText($temp, $text, $utf8NoBom)
        $diff = & gofmt -d $temp
        if ($diff) { $drifted += $rel }
    }

    if ($drifted.Count -eq 0) {
        Write-Host "fmt OK: $($goFiles.Count) files match gofmt (normalized content)"
        exit 0
    }

    Write-Host 'gofmt drift in (normalized content):'
    $drifted | ForEach-Object { Write-Host "  $_" }

    if ($Fix) {
        foreach ($rel in $drifted) {
            gofmt -w $rel
        }
        Write-Host "formatted $($drifted.Count) file(s) in the working tree"
    }
    exit 1
} finally {
    Remove-Item $tempDir -Recurse -Force -ErrorAction SilentlyContinue
}
