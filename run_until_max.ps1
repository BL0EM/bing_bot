param(
    [string]$Account = "default",
    [switch]$DebugMode,
    [switch]$Once,
    [int]$CooldownMinutes = 3,
    [int]$MaxRounds = 25
)

$ErrorActionPreference = "Continue"
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Set-Location $PSScriptRoot
$env:PYTHONUTF8 = "1"

$py = Join-Path $PSScriptRoot ".venv\Scripts\python.exe"
$worker = Join-Path $PSScriptRoot "browser-worker\dist\index.js"
$planFile = Join-Path $PSScriptRoot "data\batch_plan.json"
$resultFile = Join-Path $PSScriptRoot "data\worker_result.json"
$statusFile = Join-Path $PSScriptRoot "data\daily_status.json"
$summaryFile = Join-Path $PSScriptRoot "data\daily_summary.txt"

function Get-SearchProgress {
    if (Test-Path $statusFile) {
        try {
            return (Get-Content $statusFile -Raw -Encoding UTF8 | ConvertFrom-Json)
        } catch {}
    }
    return $null
}

function Show-DesktopNotice {
    param([string]$Title, [string]$Body)
    try {
        Add-Type -AssemblyName System.Windows.Forms -ErrorAction Stop
        Add-Type -AssemblyName System.Drawing -ErrorAction Stop
        $ni = New-Object System.Windows.Forms.NotifyIcon
        $ni.Icon = [System.Drawing.SystemIcons]::Information
        $ni.BalloonTipTitle = $Title
        $ni.BalloonTipText = $Body
        $ni.Visible = $true
        $ni.ShowBalloonTip(6000)
        Start-Sleep -Seconds 2
        $ni.Dispose()
    } catch {}
}

function Write-DailySummary {
    param($StatusObj, [int]$RoundsUsed)
    try {
        $ts = Get-Date -Format "yyyy-MM-dd HH:mm:ss"
        $line = "[$ts] PC=$($StatusObj.pc_cur)/$($StatusObj.pc_max) | Mobile=$($StatusObj.mobile_cur)/$($StatusObj.mobile_max) | App=$($StatusObj.rewards_app_done) | Points=$($StatusObj.points) | Rounds=$RoundsUsed"
        Add-Content -Path $summaryFile -Value $line -Encoding UTF8
    } catch {}
}

$pyExtra = @("--account", $Account)
if ($DebugMode) { $pyExtra += "--headed" }

Write-Host "==========================================================" -ForegroundColor Cyan
Write-Host "  Cong cu kiem tien tieu vat (Run Until Search Max: PC + Mobile)" -ForegroundColor Cyan
Write-Host "  Account: $Account | Mode: $(if ($DebugMode) { 'Headed/Debug' } else { 'Headless' }) | Cooldown: ${CooldownMinutes}m" -ForegroundColor Cyan
Write-Host "==========================================================" -ForegroundColor Cyan

$zeroPointStreak = 0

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

        if (($stAfter.points -le 0) -and ($stAfter.pc_cur -le 0) -and ($stAfter.mobile_cur -le 0)) {
            $zeroPointStreak++
            if ($zeroPointStreak -ge 2) {
                Write-Host "[WARN] Khong doc duoc diem sau 2 dot lien tiep! Co the phien dang nhap Microsoft da het han. Hay bam 'Dang nhap tai khoan' trong Mo_Cong_Cu.bat." -ForegroundColor Red
                Show-DesktopNotice -Title "Cong cu kiem tien tieu vat" -Body "Phien dang nhap Microsoft co the da het han. Hay mo Mo_Cong_Cu.bat va dang nhap lai!"
                exit 2
            }
        } else {
            $zeroPointStreak = 0
        }

        if (($stAfter.pc_cur -ge $stAfter.pc_max) -and ($stAfter.mobile_cur -ge $stAfter.mobile_max)) {
            Write-Host "`n[SUCCESS] DA MAX DIEM SEARCH PC ($($stAfter.pc_cur)/$($stAfter.pc_max)) & MOBILE ($($stAfter.mobile_cur)/$($stAfter.mobile_max))! Dung cong cu." -ForegroundColor Green
            Write-DailySummary -StatusObj $stAfter -RoundsUsed $round
            Show-DesktopNotice -Title "Cong cu kiem tien tieu vat" -Body "Da MAX diem hom nay! PC $($stAfter.pc_cur)/$($stAfter.pc_max), Mobile $($stAfter.mobile_cur)/$($stAfter.mobile_max) | Tong: $($stAfter.points) diem"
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
        $shortWait = Get-Random -Minimum 8 -Maximum 16
        Write-Host "[NEXT] Chua max diem search. Nghi ${shortWait}s roi chay dot tiep theo..." -ForegroundColor Gray
        Start-Sleep -Seconds $shortWait
    }
}
