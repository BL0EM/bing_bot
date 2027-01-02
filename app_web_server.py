#!/usr/bin/env python3
"""
Giao diện web cục bộ phong cách Windows 11 Fluent / Apple macOS Dark Glass
cho "Công cụ kiếm tiền tiêu vặt" — đồng bộ thiết kế với rewards-tray.exe.
Chạy thuần Python stdlib + mở bằng Microsoft Edge --app= (không cần cài thêm thư viện).
"""

from __future__ import annotations

import datetime
import json
import os
import shutil
import socket
import sqlite3
import subprocess
import sys
import threading
import time
import urllib.parse
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any, Optional

ROOT_DIR = Path(__file__).resolve().parent
if str(ROOT_DIR) not in sys.path:
    sys.path.insert(0, str(ROOT_DIR))

from core.config import load_config, save_config

DATA_DIR = ROOT_DIR / "data"
STATUS_FILE = DATA_DIR / "daily_status.json"
DB_FILE = DATA_DIR / "rewards.db"
PROFILES_DEFAULT_DIR = ROOT_DIR / "profiles" / "default"
TASK_NAME = "CongCuKiemTienTieuVat"
RUN_UNTIL_MAX_PS1 = ROOT_DIR / "run_until_max.ps1"
SETUP_LOGIN_PY = ROOT_DIR / "setup_login.py"
TRAY_EXE = ROOT_DIR / "rewards-tray.exe"


def _no_window_flags() -> int:
    return subprocess.CREATE_NO_WINDOW if sys.platform == "win32" else 0


class AppState:
    def __init__(self) -> None:
        self.lock = threading.Lock()
        self.worker_proc: Optional[subprocess.Popen[str]] = None
        self.logs: list[str] = [
            f"[{datetime.datetime.now().strftime('%H:%M:%S')}] Sẵn sàng — giao diện đã đồng bộ với khay hệ thống."
        ]
        self.autostart: bool = False
        self.last_heartbeat: float = time.time()
        self.has_client: bool = False
        self.shutdown_event = threading.Event()
        self.cooldown_minutes: int = 3
        self.show_browser: bool = False
        threading.Thread(target=self.refresh_autostart, daemon=True).start()

    def add_log(self, msg: str) -> None:
        stamp = datetime.datetime.now().strftime("%H:%M:%S")
        line = f"[{stamp}] {msg}"
        with self.lock:
            self.logs.append(line)
            if len(self.logs) > 250:
                self.logs = self.logs[-250:]

    def refresh_autostart(self) -> None:
        try:
            cp = subprocess.run(
                [
                    "powershell.exe",
                    "-NoProfile",
                    "-Command",
                    f"(Get-ScheduledTask -TaskName '{TASK_NAME}' -ErrorAction SilentlyContinue) -ne $null",
                ],
                capture_output=True,
                text=True,
                timeout=8,
                creationflags=_no_window_flags(),
            )
            with self.lock:
                self.autostart = cp.stdout.strip().lower() == "true"
        except Exception:
            pass

    def is_running(self) -> bool:
        with self.lock:
            return self.worker_proc is not None and self.worker_proc.poll() is None

    def is_tray_running(self) -> bool:
        try:
            cp = subprocess.run(
                ["tasklist", "/FI", "IMAGENAME eq rewards-tray.exe", "/NH"],
                capture_output=True,
                text=True,
                timeout=5,
                creationflags=_no_window_flags(),
            )
            return "rewards-tray.exe" in (cp.stdout or "").lower()
        except Exception:
            return False

    def read_status(self) -> dict[str, Any]:
        default = {
            "date_key": datetime.date.today().isoformat(),
            "points": 0,
            "pc_cur": 0,
            "pc_max": 90,
            "mobile_cur": 0,
            "mobile_max": 60,
            "edge_browsing_minutes": 0,
            "visual_search_done": False,
            "rewards_app_done": False,
            "all_done": False,
            "updated_at": "",
        }
        if STATUS_FILE.exists():
            try:
                raw = json.loads(STATUS_FILE.read_text(encoding="utf-8"))
                if isinstance(raw, dict):
                    today = datetime.date.today().isoformat()
                    if raw.get("date_key") == today:
                        default.update(raw)
                    else:
                        default["points"] = int(raw.get("points") or 0)
            except Exception:
                pass
        return default

    def snapshot(self) -> dict[str, Any]:
        st = self.read_status()
        cfg = load_config(DATA_DIR)
        with self.lock:
            logs_copy = list(self.logs[-80:])
            autostart = self.autostart
            running = self.worker_proc is not None and self.worker_proc.poll() is None
            cooldown_min = self.cooldown_minutes
            show_browser = self.show_browser
        return {
            "status": st,
            "config": {
                "enable_pc_search": bool(cfg.get("enable_pc_search", True)),
                "enable_mobile_search": bool(cfg.get("enable_mobile_search", True)),
                "enable_rewards_app": bool(cfg.get("enable_rewards_app", True)),
                "enable_edge_browsing": bool(cfg.get("enable_edge_browsing", False)),
            },
            "cooldown_minutes": cooldown_min,
            "show_browser": show_browser,
            "running": running,
            "tray_running": self.is_tray_running(),
            "autostart": autostart,
            "has_profile": PROFILES_DEFAULT_DIR.exists(),
            "logs": logs_copy,
        }

    def start_worker(self, cooldown_min: int, show_browser: bool) -> tuple[bool, str]:
        with self.lock:
            if self.worker_proc is not None and self.worker_proc.poll() is None:
                return False, "Công cụ đang chạy rồi."
            self.cooldown_minutes = max(1, min(30, int(cooldown_min)))
            self.show_browser = bool(show_browser)
            cd_val = self.cooldown_minutes
            dbg = self.show_browser

        cmd = [
            "powershell.exe",
            "-NoProfile",
            "-ExecutionPolicy",
            "Bypass",
            "-File",
            str(RUN_UNTIL_MAX_PS1),
            "-CooldownMinutes",
            str(cd_val),
        ]
        if dbg:
            cmd.append("-DebugMode")

        self.add_log(f"Bắt đầu kiếm điểm (Cooldown {cd_val} phút, {'hiện trình duyệt' if dbg else 'chạy ngầm'})...")

        def _runner() -> None:
            try:
                proc = subprocess.Popen(
                    cmd,
                    cwd=str(ROOT_DIR),
                    stdout=subprocess.PIPE,
                    stderr=subprocess.STDOUT,
                    text=True,
                    encoding="utf-8",
                    errors="replace",
                    creationflags=_no_window_flags(),
                )
                with self.lock:
                    self.worker_proc = proc
                assert proc.stdout is not None
                for raw_line in proc.stdout:
                    clean = raw_line.strip()
                    if clean:
                        self.add_log(clean)
                rc = proc.wait()
                self.add_log(f"Hoàn tất phiên chạy (mã thoát {rc}).")
            except Exception as exc:
                self.add_log(f"Lỗi chạy công cụ: {exc}")
            finally:
                with self.lock:
                    self.worker_proc = None

        threading.Thread(target=_runner, daemon=True).start()
        return True, "Đã bắt đầu chạy."

    def stop_worker(self) -> tuple[bool, str]:
        with self.lock:
            proc = self.worker_proc
        if proc is None or proc.poll() is not None:
            return False, "Hiện không có lượt chạy nào."
        self.add_log("Đang dừng công cụ theo yêu cầu...")
        try:
            subprocess.run(
                ["taskkill", "/PID", str(proc.pid), "/T", "/F"],
                capture_output=True,
                creationflags=_no_window_flags(),
            )
        except Exception:
            proc.terminate()
        return True, "Đã gửi lệnh dừng."

    def toggle_autostart(self, enable: bool) -> tuple[bool, str]:
        if enable:
            ps_cmd = (
                f"$action = New-ScheduledTaskAction -Execute 'powershell.exe' "
                f"-Argument '-NoProfile -WindowStyle Hidden -ExecutionPolicy Bypass -File \"{RUN_UNTIL_MAX_PS1}\"' "
                f"-WorkingDirectory '{ROOT_DIR}'; "
                f"$trigger = New-ScheduledTaskTrigger -AtLogOn -User \"$env:USERDOMAIN\\$env:USERNAME\"; "
                f"$trigger.Delay = 'PT5M'; "
                f"$settings = New-ScheduledTaskSettingsSet -StartWhenAvailable -AllowStartIfOnBatteries "
                f"-DontStopIfGoingOnBatteries -RunOnlyIfNetworkAvailable; "
                f"Register-ScheduledTask -TaskName '{TASK_NAME}' -Action $action -Trigger $trigger "
                f"-Settings $settings -Description 'Cong cu kiem tien tieu vat - tu dong chay sau khi mo may 5 phut' -Force | Out-Null"
            )
        else:
            ps_cmd = f"Unregister-ScheduledTask -TaskName '{TASK_NAME}' -Confirm:$false -ErrorAction SilentlyContinue"

        try:
            cp = subprocess.run(
                ["powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", ps_cmd],
                capture_output=True,
                text=True,
                timeout=15,
                creationflags=_no_window_flags(),
            )
            if cp.returncode == 0:
                with self.lock:
                    self.autostart = enable
                msg = "Đã bật tự chạy sau khi mở máy 5 phút." if enable else "Đã tắt lịch tự chạy."
                self.add_log(msg)
                return True, msg
            err = (cp.stderr or cp.stdout or "Không thể cập nhật lịch tự chạy.").strip()
            self.add_log(f"Lỗi lịch tự chạy: {err}")
            return False, err
        except Exception as exc:
            self.add_log(f"Lỗi lịch tự chạy: {exc}")
            return False, str(exc)

    def cleanup(self) -> tuple[bool, str]:
        freed_bytes = 0
        cache_names = {
            "Cache",
            "Code Cache",
            "GPUCache",
            "DawnCache",
            "DawnGraphiteCache",
            "DawnWebGPUCache",
            "ShaderCache",
            "GrShaderCache",
            "Crashpad",
            "component_crx_cache",
        }
        if PROFILES_DEFAULT_DIR.exists():
            for root, dirs, _ in os.walk(PROFILES_DEFAULT_DIR):
                for d in list(dirs):
                    if d in cache_names:
                        target = Path(root) / d
                        try:
                            for f in target.rglob("*"):
                                if f.is_file():
                                    freed_bytes += f.stat().st_size
                            shutil.rmtree(target, ignore_errors=True)
                            dirs.remove(d)
                        except Exception:
                            pass
        deleted_rows = 0
        if DB_FILE.exists():
            try:
                cutoff = (datetime.date.today() - datetime.timedelta(days=60)).isoformat()
                conn = sqlite3.connect(str(DB_FILE))
                cur = conn.execute("DELETE FROM session_logs WHERE date_key < ?", (cutoff,))
                deleted_rows = cur.rowcount or 0
                conn.commit()
                conn.execute("VACUUM")
                conn.close()
            except Exception:
                pass
        mb = freed_bytes / (1024 * 1024)
        msg = f"Đã dọn {mb:.1f} MB cache & {deleted_rows} dòng log cũ (giữ nguyên đăng nhập)."
        self.add_log(msg)
        return True, msg

    def open_login(self) -> tuple[bool, str]:
        py_exe = ROOT_DIR / ".venv" / "Scripts" / "python.exe"
        if not py_exe.exists():
            py_exe = Path(sys.executable)
        subprocess.Popen(
            ["cmd.exe", "/c", "start", "Dang nhap Microsoft Rewards", str(py_exe), str(SETUP_LOGIN_PY), "--both"],
            cwd=str(ROOT_DIR),
        )
        msg = "Đã mở cửa sổ đăng nhập Microsoft Rewards (Desktop + Mobile)."
        self.add_log(msg)
        return True, msg

    def open_tray(self) -> tuple[bool, str]:
        if not TRAY_EXE.exists():
            return False, "Không tìm thấy rewards-tray.exe."
        if self.is_tray_running():
            return True, "Khay hệ thống đang bật sẵn ở góc phải Taskbar."
        subprocess.Popen([str(TRAY_EXE)], cwd=str(ROOT_DIR))
        msg = "Đã bật icon khay hệ thống (rewards-tray.exe)."
        self.add_log(msg)
        return True, msg


STATE = AppState()

HTML_PAGE = r"""<!DOCTYPE html>
<html lang="vi">
<head>
<meta charset="UTF-8" />
<meta name="viewport" content="width=device-width, initial-scale=1.0" />
<title>Công cụ kiếm tiền tiêu vặt</title>
<style>
  :root {
    --bg-base: #141517;
    --surface: rgba(34, 35, 38, 0.92);
    --surface-top: rgba(39, 40, 44, 0.94);
    --hairline: rgba(255, 255, 255, 0.085);
    --rim: rgba(255, 255, 255, 0.06);
    --pill-glass: rgba(255, 255, 255, 0.085);
    --pill-border: rgba(255, 255, 255, 0.11);
    --text: #f3f4f6;
    --muted: #9aa0a8;
    --dim: #6b7280;
    --emerald: #34d399;
    --emerald-soft: rgba(52, 211, 153, 0.15);
    --emerald-border: rgba(52, 211, 153, 0.34);
    --teal: #2dd4bf;
    --amber: #fbbf24;
    --red: #f87171;
    --radius-lg: 16px;
    --radius-md: 11px;
    --spring: cubic-bezier(0.34, 1.45, 0.64, 1);
    --ease: cubic-bezier(0.22, 1, 0.36, 1);
  }

  * {
    box-sizing: border-box;
    margin: 0;
    padding: 0;
    -webkit-font-smoothing: antialiased;
    user-select: none;
  }

  body {
    font-family: "Segoe UI Variable Text", "Segoe UI", -apple-system, BlinkMacSystemFont, sans-serif;
    background:
      radial-gradient(560px 340px at 50% -8%, rgba(45, 212, 191, 0.09), transparent 62%),
      var(--bg-base);
    color: var(--text);
    min-height: 100vh;
    padding: 14px 16px 20px;
    display: flex;
    justify-content: center;
    overflow-x: hidden;
  }

  .shell {
    width: 100%;
    max-width: 460px;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .card {
    background: var(--surface);
    backdrop-filter: blur(28px) saturate(140%);
    -webkit-backdrop-filter: blur(28px) saturate(140%);
    border: 1px solid var(--hairline);
    border-radius: var(--radius-lg);
    box-shadow:
      0 18px 42px rgba(0, 0, 0, 0.42),
      inset 0 1px 0 var(--rim);
    position: relative;
    overflow: hidden;
    opacity: 0;
    transform: translateY(14px) scale(0.975);
    animation: cardSpringIn 0.56s var(--spring) forwards;
  }
  .card:nth-child(2) { animation-delay: 0.05s; }
  .card:nth-child(3) { animation-delay: 0.10s; }
  .card:nth-child(4) { animation-delay: 0.15s; }

  @keyframes cardSpringIn {
    to { opacity: 1; transform: translateY(0) scale(1); }
  }

  /* Sliding liquid-glass capsule (exact feel of rewards-tray.exe) */
  .capsule-layer {
    position: relative;
    padding: 4px 0;
  }
  .liquid-pill {
    position: absolute;
    left: 6px;
    right: 6px;
    top: 0;
    height: 44px;
    border-radius: 10px;
    background: linear-gradient(180deg, rgba(255,255,255,0.10), rgba(255,255,255,0.055));
    border: 1px solid var(--pill-border);
    box-shadow: inset 0 1px 0 rgba(255,255,255,0.12), 0 4px 14px rgba(0,0,0,0.18);
    pointer-events: none;
    opacity: 0;
    will-change: transform, height, opacity;
    z-index: 0;
  }
  .liquid-pill.danger {
    background: linear-gradient(180deg, rgba(248,113,113,0.18), rgba(248,113,113,0.09));
    border-color: rgba(248,113,113,0.32);
  }

  /* Header card matching rewards-tray.exe */
  .hero {
    background: var(--surface-top);
    padding: 15px 16px 13px;
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .hero-top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
  }

  .brand {
    display: flex;
    align-items: center;
    gap: 10px;
    min-width: 0;
  }

  .logo {
    width: 30px;
    height: 30px;
    border-radius: 9px;
    background: linear-gradient(145deg, #38bdf8, #0ea5e9 55%, #0284c7);
    display: grid;
    place-items: center;
    box-shadow: 0 5px 14px rgba(14, 165, 233, 0.28), inset 0 1px 0 rgba(255,255,255,0.42);
    flex-shrink: 0;
    transition: transform 0.35s var(--spring);
  }
  .brand:hover .logo { transform: scale(1.08) rotate(-3deg); }
  .logo svg { width: 17px; height: 17px; fill: #fff; }

  .brand-text { display: flex; flex-direction: column; min-width: 0; }

  .title {
    font-size: 13.5px;
    font-weight: 600;
    letter-spacing: -0.012em;
    color: var(--text);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .subtitle {
    font-size: 11px;
    color: var(--muted);
    display: flex;
    align-items: center;
    gap: 5.5px;
    margin-top: 1px;
  }

  .dot {
    width: 6px;
    height: 6px;
    border-radius: 50%;
    background: var(--emerald);
    box-shadow: 0 0 8px rgba(52, 211, 153, 0.65);
    transition: all 0.3s var(--ease);
  }
  .dot.running {
    background: var(--amber);
    box-shadow: 0 0 10px rgba(251, 191, 36, 0.85);
    animation: pulse 1.25s ease-in-out infinite;
  }
  @keyframes pulse {
    0%, 100% { transform: scale(1); opacity: 1; }
    50% { transform: scale(1.38); opacity: 0.6; }
  }

  .pts-pill {
    padding: 4px 11px;
    border-radius: 999px;
    background: var(--emerald-soft);
    border: 1px solid var(--emerald-border);
    color: #6ee7b7;
    font-size: 12px;
    font-weight: 600;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
    transition: transform 0.32s var(--spring), background 0.25s var(--ease);
  }
  .pts-pill.pop {
    transform: scale(1.1);
  }

  /* Slim metrics strip matching tray */
  .metrics {
    display: grid;
    grid-template-columns: 1fr 1fr auto;
    align-items: end;
    gap: 10px;
  }

  .metric { display: flex; flex-direction: column; gap: 5px; }

  .metric-label {
    display: flex;
    justify-content: space-between;
    font-size: 10.5px;
    color: var(--muted);
    font-weight: 500;
  }
  .metric-label span:last-child {
    color: var(--text);
    font-variant-numeric: tabular-nums;
  }

  .bar {
    height: 3px;
    border-radius: 999px;
    background: rgba(255, 255, 255, 0.11);
    overflow: hidden;
    position: relative;
  }

  .bar-fill {
    height: 100%;
    border-radius: 999px;
    background: linear-gradient(90deg, var(--teal), var(--emerald));
    width: 0%;
    transition: width 0.72s var(--spring);
    position: relative;
    overflow: hidden;
  }
  .bar-fill.pc { background: linear-gradient(90deg, #38bdf8, #2dd4bf); }
  .bar-fill.shimmer::after {
    content: "";
    position: absolute;
    inset: 0;
    background: linear-gradient(90deg, transparent, rgba(255,255,255,0.45), transparent);
    animation: shimmer 1.6s linear infinite;
  }
  @keyframes shimmer {
    from { transform: translateX(-100%); }
    to   { transform: translateX(100%); }
  }

  .chip {
    padding: 2.5px 9px;
    border-radius: 999px;
    font-size: 10.5px;
    font-weight: 600;
    border: 1px solid var(--hairline);
    background: rgba(255, 255, 255, 0.05);
    color: var(--muted);
    white-space: nowrap;
    transition: all 0.3s var(--spring);
  }
  .chip.ok {
    background: var(--emerald-soft);
    border-color: var(--emerald-border);
    color: #6ee7b7;
  }

  .section-label {
    font-size: 10px;
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.065em;
    color: var(--dim);
    padding: 10px 16px 3px;
    position: relative;
    z-index: 1;
  }

  .row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 8.5px 16px;
    cursor: pointer;
    position: relative;
    z-index: 1;
    border: none;
    background: transparent;
    width: 100%;
    color: inherit;
    text-align: left;
    font-family: inherit;
    transition: transform 0.16s var(--spring), opacity 0.2s var(--ease);
  }
  button.row:active { transform: scale(0.982); }
  button.row:disabled { opacity: 0.38; cursor: default; transform: none; }

  .row-left {
    display: flex;
    align-items: center;
    gap: 10px;
    min-width: 0;
  }

  .sf-icon {
    width: 22px;
    height: 22px;
    display: grid;
    place-items: center;
    color: #c7ccd4;
    flex-shrink: 0;
    transition: transform 0.25s var(--spring), color 0.2s;
  }
  .sf-icon svg {
    width: 15px;
    height: 15px;
    stroke: currentColor;
    stroke-width: 1.85;
    fill: none;
    stroke-linecap: round;
    stroke-linejoin: round;
  }
  button.row:hover .sf-icon { transform: scale(1.1); color: #fff; }
  .sf-icon.accent { color: var(--emerald); }
  .sf-icon.danger { color: var(--red); }

  .row-title { font-size: 12.5px; font-weight: 500; color: var(--text); letter-spacing: -0.006em; }
  .row-desc { font-size: 10.5px; color: var(--muted); margin-top: 1px; }
  .row-meta { font-size: 11px; color: var(--muted); white-space: nowrap; flex-shrink: 0; }

  .divider {
    height: 1px;
    background: var(--hairline);
    margin: 4px 14px;
    position: relative;
    z-index: 1;
  }

  /* Springy iOS Toggle Switch with thumb stretch */
  .switch {
    position: relative;
    width: 36px;
    height: 21px;
    flex-shrink: 0;
  }
  .switch input { opacity: 0; width: 0; height: 0; }
  .slider {
    position: absolute;
    inset: 0;
    border-radius: 999px;
    background: rgba(255, 255, 255, 0.16);
    transition: background 0.28s var(--ease);
    cursor: pointer;
  }
  .slider::before {
    content: "";
    position: absolute;
    width: 15px;
    height: 15px;
    left: 3px;
    top: 3px;
    border-radius: 999px;
    background: #fff;
    box-shadow: 0 2px 6px rgba(0,0,0,0.35);
    transition: transform 0.34s var(--spring), width 0.18s var(--ease);
  }
  .switch:active .slider::before { width: 19px; }
  .switch input:checked + .slider { background: var(--emerald); }
  .switch input:checked + .slider::before { transform: translateX(15px); }
  .switch:active input:checked + .slider::before { transform: translateX(11px); }

  /* Compact spring stepper */
  .stepper {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    background: rgba(255, 255, 255, 0.06);
    border: 1px solid var(--hairline);
    border-radius: 999px;
    padding: 2px 3px;
  }
  .step-btn {
    width: 21px;
    height: 21px;
    border-radius: 50%;
    border: none;
    background: rgba(255,255,255,0.09);
    color: var(--text);
    font-size: 13px;
    cursor: pointer;
    transition: background 0.16s var(--ease), transform 0.22s var(--spring);
  }
  .step-btn:hover { background: rgba(255,255,255,0.18); transform: scale(1.06); }
  .step-btn:active { transform: scale(0.86); }
  .step-val { min-width: 24px; text-align: center; font-size: 12px; font-weight: 600; font-variant-numeric: tabular-nums; }

  /* Collapsible log drawer */
  .log-toggle {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 10px 16px;
    width: 100%;
    background: transparent;
    border: none;
    color: var(--muted);
    font-size: 11.5px;
    font-weight: 500;
    cursor: pointer;
    font-family: inherit;
    transition: color 0.18s var(--ease), background 0.18s var(--ease);
  }
  .log-toggle:hover { color: var(--text); background: rgba(255,255,255,0.04); }
  .chev { transition: transform 0.34s var(--spring); font-size: 11px; }
  .chev.open { transform: rotate(180deg); }

  .log-wrap {
    max-height: 0;
    overflow: hidden;
    transition: max-height 0.42s var(--ease);
  }
  .log-wrap.open { max-height: 195px; }

  .log-box {
    margin: 0 12px 12px;
    padding: 9px 11px;
    background: rgba(10, 11, 14, 0.72);
    border: 1px solid var(--hairline);
    border-radius: var(--radius-md);
    font-family: "Cascadia Code", "Consolas", monospace;
    font-size: 10px;
    line-height: 1.5;
    color: #c5ccd6;
    height: 170px;
    overflow-y: auto;
    user-select: text;
  }
  .log-box::-webkit-scrollbar { width: 5px; }
  .log-box::-webkit-scrollbar-thumb { background: rgba(255,255,255,0.16); border-radius: 99px; }

  .toast {
    position: fixed;
    bottom: 16px;
    left: 50%;
    transform: translateX(-50%) translateY(24px) scale(0.92);
    opacity: 0;
    pointer-events: none;
    background: rgba(34, 35, 39, 0.96);
    backdrop-filter: blur(22px);
    border: 1px solid rgba(255,255,255,0.12);
    color: var(--text);
    padding: 8px 16px;
    border-radius: 999px;
    font-size: 11.5px;
    font-weight: 500;
    box-shadow: 0 14px 36px rgba(0,0,0,0.48);
    transition: transform 0.36s var(--spring), opacity 0.24s var(--ease);
    white-space: nowrap;
  }
  .toast.show {
    opacity: 1;
    transform: translateX(-50%) translateY(0) scale(1);
  }
</style>
</head>
<body>
  <div class="shell">
    <!-- Hero Status Card (identical language to rewards-tray.exe) -->
    <div class="card hero">
      <div class="hero-top">
        <div class="brand">
          <div class="logo" aria-hidden="true">
            <svg viewBox="0 0 24 24"><path d="M5 3.5l4.2 1.5v10.2l6.1-3.4-2.8-1.3 1.7-3.6 5.3 2.6v4.3L9.4 20.5 5 18.2V3.5z"/></svg>
          </div>
          <div class="brand-text">
            <div class="title">Công cụ kiếm tiền tiêu vặt</div>
            <div class="subtitle">
              <span id="statusDot" class="dot"></span>
              <span id="statusText">Sẵn sàng</span>
            </div>
          </div>
        </div>
        <div id="pointsPill" class="pts-pill">0 pts</div>
      </div>

      <div class="metrics">
        <div class="metric">
          <div class="metric-label"><span>PC</span><span id="pcLabel">0/90</span></div>
          <div class="bar"><div id="pcBar" class="bar-fill pc"></div></div>
        </div>
        <div class="metric">
          <div class="metric-label"><span>Mobile</span><span id="mobLabel">0/60</span></div>
          <div class="bar"><div id="mobBar" class="bar-fill"></div></div>
        </div>
        <span id="appChip" class="chip">App …</span>
      </div>
    </div>

    <!-- Main Actions Card with sliding liquid-glass capsule -->
    <div class="card capsule-layer" data-capsule="actions">
      <div class="liquid-pill"></div>
      <div class="section-label">Điều khiển nhanh</div>

      <button id="btnStart" class="row" data-pill="1">
        <div class="row-left">
          <span class="sf-icon accent"><svg viewBox="0 0 24 24"><polygon points="6 4 20 12 6 20 6 4"/></svg></span>
          <div>
            <div class="row-title">Bắt đầu kiếm điểm ngay</div>
            <div class="row-desc">Tự chạy lặp tới khi đạt MAX PC & Mobile</div>
          </div>
        </div>
        <span class="row-meta">Tự động ›</span>
      </button>

      <button id="btnStop" class="row" data-pill="1" data-danger="1" disabled>
        <div class="row-left">
          <span class="sf-icon danger"><svg viewBox="0 0 24 24"><rect x="6" y="6" width="12" height="12" rx="2"/></svg></span>
          <div>
            <div class="row-title">Dừng lượt đang chạy</div>
            <div class="row-desc">Ngắt an toàn tiến trình hiện tại</div>
          </div>
        </div>
        <span class="row-meta" id="stopMeta">Đang nghỉ</span>
      </button>

      <div class="divider"></div>

      <button id="btnLogin" class="row" data-pill="1">
        <div class="row-left">
          <span class="sf-icon"><svg viewBox="0 0 24 24"><circle cx="8" cy="15" r="4"/><path d="M11 12l9-9m-3 3l3 3m-5-1l2 2"/></svg></span>
          <div>
            <div class="row-title">Đăng nhập tài khoản Microsoft</div>
            <div class="row-desc" id="loginDesc">Chỉ cần đăng nhập 1 lần đầu tiên</div>
          </div>
        </div>
        <span class="row-meta">Mở ›</span>
      </button>

      <button id="btnTray" class="row" data-pill="1">
        <div class="row-left">
          <span class="sf-icon"><svg viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="16" rx="3"/><path d="M14 4v16"/></svg></span>
          <div>
            <div class="row-title">Icon khay hệ thống</div>
            <div class="row-desc">Bảng nổi kính mờ ở góc phải Taskbar</div>
          </div>
        </div>
        <span class="row-meta" id="trayMeta">Bật ›</span>
      </button>
    </div>

    <!-- Settings Card with sliding liquid-glass capsule -->
    <div class="card capsule-layer" data-capsule="settings">
      <div class="liquid-pill"></div>
      <div class="section-label">Tùy chọn</div>

      <div class="row" data-pill="1">
        <div class="row-left"><div>
          <div class="row-title">Tìm kiếm PC</div>
          <div class="row-desc">Tối đa 90 điểm / ngày</div>
        </div></div>
        <label class="switch"><input id="swPc" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="row" data-pill="1">
        <div class="row-left"><div>
          <div class="row-title">Tìm kiếm Mobile</div>
          <div class="row-desc">Tối đa 60 điểm / ngày</div>
        </div></div>
        <label class="switch"><input id="swMob" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="row" data-pill="1">
        <div class="row-left"><div>
          <div class="row-title">App Microsoft Rewards Desktop</div>
          <div class="row-desc">Tự bỏ qua nếu máy chưa cài app</div>
        </div></div>
        <label class="switch"><input id="swApp" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="row" data-pill="1">
        <div class="row-left"><div>
          <div class="row-title">Duyệt Edge 30 phút</div>
          <div class="row-desc">Chỉ bật nếu tài khoản có mục này</div>
        </div></div>
        <label class="switch"><input id="swEdge" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="divider"></div>

      <div class="row" data-pill="1">
        <div class="row-left"><div>
          <div class="row-title">Tự chạy sau khi mở máy 5 phút</div>
          <div class="row-desc">Không cần thao tác hàng ngày</div>
        </div></div>
        <label class="switch"><input id="swAuto" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="row" data-pill="1">
        <div class="row-left"><div>
          <div class="row-title">Hiện trình duyệt khi chạy</div>
          <div class="row-desc">Dùng khi muốn xem bot thao tác</div>
        </div></div>
        <label class="switch"><input id="swShow" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="row" data-pill="1">
        <div class="row-left"><div>
          <div class="row-title">Thời gian nghỉ Cooldown</div>
          <div class="row-desc">Số phút chờ khi bị giới hạn</div>
        </div></div>
        <div class="stepper">
          <button class="step-btn" id="cdMinus">−</button>
          <span class="step-val" id="cdVal">3</span>
          <button class="step-btn" id="cdPlus">+</button>
        </div>
      </div>

      <div class="divider"></div>

      <button id="btnClean" class="row" data-pill="1">
        <div class="row-left">
          <span class="sf-icon"><svg viewBox="0 0 24 24"><path d="M3 6h18M8 6V4h8v2m-9 0l1 14h8l1-14"/></svg></span>
          <div>
            <div class="row-title">Dọn rác & nhẹ máy</div>
            <div class="row-desc">Xóa cache tạm & log cũ (&gt; 60 ngày)</div>
          </div>
        </div>
        <span class="row-meta">Dọn ›</span>
      </button>
    </div>

    <!-- Collapsible Activity Log -->
    <div class="card">
      <button id="logToggle" class="log-toggle">
        <span>Nhật ký hoạt động</span>
        <span id="logChev" class="chev">▾</span>
      </button>
      <div id="logWrap" class="log-wrap">
        <div id="logBox" class="log-box"></div>
      </div>
    </div>
  </div>

  <div id="toast" class="toast"></div>

<script>
  // Damped spring physics for sliding liquid-glass hover capsule
  function attachLiquidCapsule(container) {
    const pill = container.querySelector('.liquid-pill');
    const items = container.querySelectorAll('[data-pill="1"]');
    if (!pill || !items.length) return;

    const st = {
      y: 0, vy: 0, ty: 0,
      h: 40, vh: 0, th: 40,
      a: 0, va: 0, ta: 0,
      init: false, raf: 0, last: 0
    };

    const stiffness = 360;
    const damping = 28;

    function tick(now) {
      if (!st.last) st.last = now;
      const dt = Math.min(0.032, (now - st.last) / 1000);
      st.last = now;

      const ay = (st.ty - st.y) * stiffness - st.vy * damping;
      const ah = (st.th - st.h) * stiffness - st.vh * damping;
      const aa = (st.ta - st.a) * 260 - st.va * 26;

      st.vy += ay * dt; st.y += st.vy * dt;
      st.vh += ah * dt; st.h += st.vh * dt;
      st.va += aa * dt; st.a += st.va * dt;

      pill.style.transform = `translate3d(0, ${st.y.toFixed(2)}px, 0)`;
      pill.style.height = `${Math.max(0, st.h).toFixed(2)}px`;
      pill.style.opacity = `${Math.max(0, Math.min(1, st.a)).toFixed(3)}`;

      const moving =
        Math.abs(st.ty - st.y) > 0.2 || Math.abs(st.vy) > 0.2 ||
        Math.abs(st.th - st.h) > 0.2 || Math.abs(st.vh) > 0.2 ||
        Math.abs(st.ta - st.a) > 0.01 || Math.abs(st.va) > 0.01;

      if (moving) {
        st.raf = requestAnimationFrame(tick);
      } else {
        st.raf = 0;
        st.last = 0;
        if (st.ta === 0) st.init = false;
      }
    }

    function kick() {
      if (!st.raf) {
        st.last = 0;
        st.raf = requestAnimationFrame(tick);
      }
    }

    items.forEach((el) => {
      el.addEventListener('pointerenter', () => {
        if (el.disabled) return;
        const cRect = container.getBoundingClientRect();
        const r = el.getBoundingClientRect();
        st.ty = r.top - cRect.top;
        st.th = r.height;
        st.ta = 1;
        pill.classList.toggle('danger', el.dataset.danger === '1');
        if (!st.init) {
          st.y = st.ty; st.h = st.th; st.vy = 0; st.vh = 0; st.init = true;
        }
        kick();
      });
    });

    container.addEventListener('pointerleave', () => {
      st.ta = 0;
      kick();
    });
  }

  document.querySelectorAll('.capsule-layer').forEach(attachLiquidCapsule);

  let cooldown = 3;
  let lastPts = -1;
  let toastTimer = null;
  let lastLogCount = 0;
  const $ = (id) => document.getElementById(id);

  function showToast(msg) {
    const el = $('toast');
    el.textContent = msg;
    el.classList.add('show');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove('show'), 2500);
  }

  async function post(url, body = {}) {
    const r = await fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });
    return r.json();
  }

  function render(data) {
    const st = data.status || {};
    const pts = Number(st.points || 0);
    const pcCur = Number(st.pc_cur || 0);
    const pcMax = Math.max(1, Number(st.pc_max || 90));
    const mobCur = Number(st.mobile_cur || 0);
    const mobMax = Math.max(1, Number(st.mobile_max || 60));

    const pill = $('pointsPill');
    pill.textContent = pts.toLocaleString('en-US') + ' pts';
    if (lastPts !== -1 && pts !== lastPts) {
      pill.classList.remove('pop');
      void pill.offsetWidth;
      pill.classList.add('pop');
      setTimeout(() => pill.classList.remove('pop'), 320);
    }
    lastPts = pts;

    $('pcLabel').textContent = `${pcCur}/${pcMax}`;
    $('mobLabel').textContent = `${mobCur}/${mobMax}`;
    $('pcBar').style.width = `${Math.min(100, Math.round((pcCur / pcMax) * 100))}%`;
    $('mobBar').style.width = `${Math.min(100, Math.round((mobCur / mobMax) * 100))}%`;
    $('pcBar').classList.toggle('shimmer', !!data.running);
    $('mobBar').classList.toggle('shimmer', !!data.running);

    const appChip = $('appChip');
    if (st.rewards_app_done) {
      appChip.textContent = 'App ✓';
      appChip.classList.add('ok');
    } else {
      appChip.textContent = 'App chờ';
      appChip.classList.remove('ok');
    }

    const dot = $('statusDot');
    const statusText = $('statusText');
    if (data.running) {
      dot.classList.add('running');
      statusText.textContent = 'Đang chạy kiếm điểm…';
      $('btnStart').disabled = true;
      $('btnStop').disabled = false;
      $('stopMeta').textContent = 'Dừng ›';
    } else {
      dot.classList.remove('running');
      statusText.textContent = (pcCur >= pcMax && mobCur >= mobMax) ? 'Đã đạt MAX hôm nay ✓' : 'Sẵn sàng';
      $('btnStart').disabled = false;
      $('btnStop').disabled = true;
      $('stopMeta').textContent = 'Đang nghỉ';
    }

    $('trayMeta').textContent = data.tray_running ? 'Đang bật' : 'Bật ›';
    $('loginDesc').textContent = data.has_profile ? 'Đã có hồ sơ đăng nhập sẵn' : 'Chưa đăng nhập — hãy bấm để đăng nhập';

    const cfg = data.config || {};
    $('swPc').checked = !!cfg.enable_pc_search;
    $('swMob').checked = !!cfg.enable_mobile_search;
    $('swApp').checked = !!cfg.enable_rewards_app;
    $('swEdge').checked = !!cfg.enable_edge_browsing;
    $('swAuto').checked = !!data.autostart;
    $('swShow').checked = !!data.show_browser;

    cooldown = Number(data.cooldown_minutes || 3);
    $('cdVal').textContent = String(cooldown);

    const logs = data.logs || [];
    if (logs.length !== lastLogCount) {
      lastLogCount = logs.length;
      const box = $('logBox');
      box.textContent = logs.join('\n');
      box.scrollTop = box.scrollHeight;
    }
  }

  async function refresh() {
    try {
      const r = await fetch('/api/status', { cache: 'no-store' });
      render(await r.json());
    } catch {}
  }

  async function saveConfig() {
    await post('/api/config', {
      enable_pc_search: $('swPc').checked,
      enable_mobile_search: $('swMob').checked,
      enable_rewards_app: $('swApp').checked,
      enable_edge_browsing: $('swEdge').checked,
      show_browser: $('swShow').checked,
      cooldown_minutes: cooldown,
    });
    showToast('Đã lưu tùy chọn');
  }

  ['swPc', 'swMob', 'swApp', 'swEdge', 'swShow'].forEach((id) => {
    $(id).addEventListener('change', saveConfig);
  });

  $('swAuto').addEventListener('change', async (e) => {
    const res = await post('/api/autostart', { enable: e.target.checked });
    showToast(res.message || 'Đã cập nhật');
    refresh();
  });

  $('cdMinus').addEventListener('click', () => {
    cooldown = Math.max(1, cooldown - 1);
    $('cdVal').textContent = String(cooldown);
    saveConfig();
  });
  $('cdPlus').addEventListener('click', () => {
    cooldown = Math.min(30, cooldown + 1);
    $('cdVal').textContent = String(cooldown);
    saveConfig();
  });

  $('btnStart').addEventListener('click', async () => {
    const res = await post('/api/start', { cooldown_minutes: cooldown, show_browser: $('swShow').checked });
    showToast(res.message || 'Đã bắt đầu');
    refresh();
  });

  $('btnStop').addEventListener('click', async () => {
    const res = await post('/api/stop');
    showToast(res.message || 'Đã dừng');
    refresh();
  });

  $('btnLogin').addEventListener('click', async () => {
    const res = await post('/api/login');
    showToast(res.message || 'Đang mở đăng nhập');
  });

  $('btnTray').addEventListener('click', async () => {
    const res = await post('/api/tray');
    showToast(res.message || 'Đã bật khay hệ thống');
    refresh();
  });

  $('btnClean').addEventListener('click', async () => {
    showToast('Đang dọn rác…');
    const res = await post('/api/cleanup');
    showToast(res.message || 'Dọn dẹp xong');
    refresh();
  });

  $('logToggle').addEventListener('click', () => {
    $('logWrap').classList.toggle('open');
    $('logChev').classList.toggle('open');
  });

  refresh();
  setInterval(refresh, 2500);
  setInterval(() => fetch('/api/heartbeat', { method: 'POST' }).catch(() => {}), 5000);
</script>
</body>
</html>
"""


class Handler(BaseHTTPRequestHandler):
    def log_message(self, fmt: str, *args: Any) -> None:
        return

    def _send_json(self, obj: dict[str, Any], code: int = 200) -> None:
        payload = json.dumps(obj, ensure_ascii=False).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(payload)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(payload)

    def _read_json(self) -> dict[str, Any]:
        length = int(self.headers.get("Content-Length") or 0)
        if length <= 0:
            return {}
        try:
            raw = self.rfile.read(length).decode("utf-8")
            val = json.loads(raw)
            return val if isinstance(val, dict) else {}
        except Exception:
            return {}

    def do_GET(self) -> None:
        path = urllib.parse.urlparse(self.path).path
        if path in ("/", "/index.html"):
            body = HTML_PAGE.encode("utf-8")
            self.send_response(HTTPStatus.OK)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if path == "/api/status":
            STATE.last_heartbeat = time.time()
            STATE.has_client = True
            self._send_json(STATE.snapshot())
            return
        self.send_response(HTTPStatus.NOT_FOUND)
        self.end_headers()

    def do_POST(self) -> None:
        path = urllib.parse.urlparse(self.path).path
        STATE.last_heartbeat = time.time()
        STATE.has_client = True
        data = self._read_json()

        if path == "/api/heartbeat":
            self._send_json({"ok": True})
            return
        if path == "/api/config":
            cfg = load_config(DATA_DIR)
            for k in ("enable_pc_search", "enable_mobile_search", "enable_rewards_app", "enable_edge_browsing"):
                if k in data:
                    cfg[k] = bool(data[k])
            save_config(cfg, DATA_DIR)
            with STATE.lock:
                if "cooldown_minutes" in data:
                    STATE.cooldown_minutes = max(1, min(30, int(data["cooldown_minutes"])))
                if "show_browser" in data:
                    STATE.show_browser = bool(data["show_browser"])
            self._send_json({"ok": True, "message": "Đã lưu cài đặt."})
            return
        if path == "/api/autostart":
            ok, msg = STATE.toggle_autostart(bool(data.get("enable")))
            self._send_json({"ok": ok, "message": msg})
            return
        if path == "/api/start":
            ok, msg = STATE.start_worker(
                int(data.get("cooldown_minutes") or STATE.cooldown_minutes),
                bool(data.get("show_browser") if "show_browser" in data else STATE.show_browser),
            )
            self._send_json({"ok": ok, "message": msg})
            return
        if path == "/api/stop":
            ok, msg = STATE.stop_worker()
            self._send_json({"ok": ok, "message": msg})
            return
        if path == "/api/login":
            ok, msg = STATE.open_login()
            self._send_json({"ok": ok, "message": msg})
            return
        if path == "/api/tray":
            ok, msg = STATE.open_tray()
            self._send_json({"ok": ok, "message": msg})
            return
        if path == "/api/cleanup":
            ok, msg = STATE.cleanup()
            self._send_json({"ok": ok, "message": msg})
            return
        self.send_response(HTTPStatus.NOT_FOUND)
        self.end_headers()


def _find_edge_exe() -> Optional[str]:
    candidates = [
        r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe",
        r"C:\Program Files\Microsoft\Edge\Application\msedge.exe",
    ]
    for c in candidates:
        if Path(c).exists():
            return c
    return shutil.which("msedge")


def _find_free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


def _watchdog(server: ThreadingHTTPServer) -> None:
    while not STATE.shutdown_event.is_set():
        time.sleep(2.0)
        if STATE.has_client and not STATE.is_running() and (time.time() - STATE.last_heartbeat) > 18.0:
            server.shutdown()
            return


def main() -> None:
    port = _find_free_port()
    url = f"http://127.0.0.1:{port}/"
    server = ThreadingHTTPServer(("127.0.0.1", port), Handler)

    if "--no-browser" in sys.argv:
        print(f"UI_READY {url}", flush=True)
        try:
            server.serve_forever()
        except KeyboardInterrupt:
            pass
        return

    edge = _find_edge_exe()
    if edge:
        subprocess.Popen(
            [
                edge,
                f"--app={url}",
                "--window-size=530,780",
                "--disable-features=msEdgeSidebarV2",
            ],
            cwd=str(ROOT_DIR),
        )
    else:
        import webbrowser
        webbrowser.open(url)

    threading.Thread(target=_watchdog, args=(server,), daemon=True).start()
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        STATE.shutdown_event.set()


if __name__ == "__main__":
    main()
