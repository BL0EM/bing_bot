param(
    [string]$Account = "default",
    [switch]$DebugMode,
    [switch]$Once,
    [int]$CooldownMinutes = 16,
    [int]$MaxRounds = 25
)

$ErrorActionPreference = "Continue"
Set-Location $PSScriptRoot
$env:PYTHONUTF8 = "1"

$py = Join-Path $PSScriptRoot ".venv\Scripts\python.exe"
$worker = Join-Path $PSScriptRoot "browser-worker\dist\index.js"
$planFile = Join-Path $PSScriptRoot "data\batch_plan.json"
$resultFile = Join-Path $PSScriptRoot "data\worker_result.json"
$statusFile = Join-Path $PSScriptRoot "data\daily_status.json"

function Get-SearchProgress {
    if (Test-Path $statusFile) {
        try {
            return (Get-Content $statusFile -Raw -Encoding UTF8 | ConvertFrom-Json)
        } catch {}
    }
    return $null
}

$pyExtra = @("--account", $Account)
if ($DebugMode) { $pyExtra += "--headed" }

Write-Host "==========================================================" -ForegroundColor Cyan
Write-Host "  Cong cu kiem tien tieu vat (Run Until Search Max: PC + Mobile)" -ForegroundColor Cyan
Write-Host "  Account: $Account | Mode: $(if ($DebugMode) { 'Headed/Debug' } else { 'Headless' }) | Cooldown: ${CooldownMinutes}m" -ForegroundColor Cyan
Write-Host "==========================================================" -ForegroundColor Cyan

for ($round = 1; $round -le $MaxRounds; $round++) {
    Write-Host "`n--- Round $round/$MaxRounds ($(Get-Date -Format 'HH:mm:ss')) ---" -ForegroundColor Yellow

    # 1. Tier-2 Python Brain: API & Plan
    Write-Host "[1/3] Python Brain (api-and-plan)..."
    & $py "core\main.py" --phase api-and-plan @pyExtra
    if ($LASTEXITCODE -ne 0) {
        Write-Host "[ERROR] api-and-plan failed (exit $LASTEXITCODE)." -ForegroundColor Red
        exit $LASTEXITCODE
    }

    # Check if PC + Mobile search already maxed before launching browser
    $stBefore = Get-SearchProgress
    $plan = $null
    if (Test-Path $planFile) {
        $plan = Get-Content $planFile -Raw -Encoding UTF8 | ConvertFrom-Json
    }

    $pcMaxed = ($stBefore -and ($stBefore.pc_cur -ge $stBefore.pc_max))
    $mobMaxed = ($stBefore -and ($stBefore.mobile_cur -ge $stBefore.mobile_max))
    $noBrowserTasks = ($plan -and (-not $plan.has_browser_tasks))

    if ($pcMaxed -and $mobMaxed -and $noBrowserTasks) {
        Write-Host "[DONE] Da dat MAX diem search hom nay: PC $($stBefore.pc_cur)/$($stBefore.pc_max) | Mobile $($stBefore.mobile_cur)/$($stBefore.mobile_max) | Total: $($stBefore.points)" -ForegroundColor Green
        exit 0
    }

    # 2. Tier-3 TypeScript Browser Worker
    if ($plan -and $plan.has_browser_tasks) {
        Write-Host "[2/3] Browser Worker (PC=$($plan.pc_queries.Count), Mobile=$($plan.mobile_queries.Count), RewardsApp=$($plan.run_rewards_app))..."
        & node $worker --plan $planFile --out $resultFile
        Write-Host "[INFO] Worker exited with code $LASTEXITCODE."
    } else {
        Write-Host "[2/3] No browser tasks planned."
    }

    # 3. Tier-2 Python Brain: Ingest Result
    Write-Host "[3/3] Python Brain (ingest-result)..."
    & $py "core\main.py" --phase ingest-result --account $Account
    $ingestExit = $LASTEXITCODE

    $stAfter = Get-SearchProgress
    if ($stAfter) {
        Write-Host ("[STATUS] PC: {0}/{1} | Mobile: {2}/{3} | Points: {4} | RewardsAppDone: {5}" -f `
            $stAfter.pc_cur, $stAfter.pc_max, $stAfter.mobile_cur, $stAfter.mobile_max, $stAfter.points, $stAfter.rewards_app_done) -ForegroundColor Cyan

        if (($stAfter.pc_cur -ge $stAfter.pc_max) -and ($stAfter.mobile_cur -ge $stAfter.mobile_max)) {
            Write-Host "`n[SUCCESS] DA MAX DIEM SEARCH PC ($($stAfter.pc_cur)/$($stAfter.pc_max)) & MOBILE ($($stAfter.mobile_cur)/$($stAfter.mobile_max))! Dung bot." -ForegroundColor Green
            exit 0
        }
    }

    if ($Once) {
        Write-Host "[INFO] --Once mode enabled, stopping after 1 round."
        exit $ingestExit
    }

    if ($round -ge $MaxRounds) {
        Write-Host "[WARN] Reached max rounds ($MaxRounds). Stopping." -ForegroundColor Yellow
        exit 0
    }

    if ($ingestExit -eq 20) {
        $waitSec = $CooldownMinutes * 60
        $resumeAt = (Get-Date).AddSeconds($waitSec).ToString("HH:mm:ss")
        Write-Host "[COOLDOWN] Phat hien Microsoft Cooldown (exit 20). Nghi $CooldownMinutes phut, chay lai luc $resumeAt..." -ForegroundColor Magenta
        Start-Sleep -Seconds $waitSec
    } else {
        $shortWait = Get-Random -Minimum 15 -Maximum 26
        Write-Host "[NEXT] Chua max diem search. Nghi ${shortWait}s roi chay dot tiep theo..." -ForegroundColor Gray
        Start-Sleep -Seconds $shortWait
    }
}
