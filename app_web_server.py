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
    --bg-base: #111215;
    --glass: rgba(30, 32, 37, 0.88);
    --glass-card: rgba(255, 255, 255, 0.045);
    --glass-hover: rgba(255, 255, 255, 0.085);
    --glass-active: rgba(255, 255, 255, 0.12);
    --hairline: rgba(255, 255, 255, 0.085);
    --text: #f5f7fa;
    --muted: #98a0ad;
    --dim: #6e7684;
    --emerald: #34d399;
    --emerald-soft: rgba(52, 211, 153, 0.15);
    --emerald-border: rgba(52, 211, 153, 0.34);
    --teal: #2dd4bf;
    --blue: #60a5fa;
    --amber: #fbbf24;
    --red: #f87171;
    --radius-lg: 18px;
    --radius-md: 12px;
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
      radial-gradient(640px 400px at 18% -10%, rgba(45, 212, 191, 0.12), transparent 60%),
      radial-gradient(560px 380px at 90% 10%, rgba(96, 165, 250, 0.10), transparent 60%),
      radial-gradient(520px 340px at 50% 110%, rgba(52, 211, 153, 0.08), transparent 65%),
      var(--bg-base);
    color: var(--text);
    min-height: 100vh;
    padding: 18px;
    display: flex;
    justify-content: center;
  }

  .shell {
    width: 100%;
    max-width: 490px;
    display: flex;
    flex-direction: column;
    gap: 12px;
    animation: fadeUp 0.45s var(--ease) both;
  }

  @keyframes fadeUp {
    from { opacity: 0; transform: translateY(10px) scale(0.985); }
    to   { opacity: 1; transform: translateY(0) scale(1); }
  }

  .card {
    background: var(--glass);
    backdrop-filter: blur(28px) saturate(140%);
    -webkit-backdrop-filter: blur(28px) saturate(140%);
    border: 1px solid var(--hairline);
    border-radius: var(--radius-lg);
    box-shadow:
      0 20px 48px rgba(0, 0, 0, 0.45),
      inset 0 1px 0 rgba(255, 255, 255, 0.07);
    overflow: hidden;
  }

  /* Header card matching rewards-tray.exe */
  .hero {
    padding: 16px 18px 15px;
    display: flex;
    flex-direction: column;
    gap: 14px;
  }

  .hero-top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }

  .brand {
    display: flex;
    align-items: center;
    gap: 11px;
    min-width: 0;
  }

  .logo {
    width: 34px;
    height: 34px;
    border-radius: 10px;
    background: linear-gradient(145deg, #38bdf8, #0ea5e9 55%, #0284c7);
    display: grid;
    place-items: center;
    box-shadow: 0 6px 18px rgba(14, 165, 233, 0.32), inset 0 1px 0 rgba(255,255,255,0.45);
    flex-shrink: 0;
  }

  .logo svg { width: 19px; height: 19px; fill: #fff; }

  .brand-text {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }

  .title {
    font-size: 14.5px;
    font-weight: 600;
    letter-spacing: -0.01em;
    color: var(--text);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .subtitle {
    font-size: 11.5px;
    color: var(--muted);
    display: flex;
    align-items: center;
    gap: 6px;
    margin-top: 1px;
  }

  .dot {
    width: 6.5px;
    height: 6.5px;
    border-radius: 50%;
    background: var(--emerald);
    box-shadow: 0 0 8px rgba(52, 211, 153, 0.65);
    transition: all 0.3s var(--ease);
  }
  .dot.running {
    background: var(--amber);
    box-shadow: 0 0 10px rgba(251, 191, 36, 0.8);
    animation: pulse 1.3s ease-in-out infinite;
  }
  @keyframes pulse {
    0%, 100% { transform: scale(1); opacity: 1; }
    50% { transform: scale(1.3); opacity: 0.65; }
  }

  .pts-pill {
    padding: 5px 12px;
    border-radius: 999px;
    background: var(--emerald-soft);
    border: 1px solid var(--emerald-border);
    color: #6ee7b7;
    font-size: 12.5px;
    font-weight: 600;
    letter-spacing: -0.01em;
    white-space: nowrap;
    box-shadow: inset 0 1px 0 rgba(255,255,255,0.08);
    transition: transform 0.25s var(--ease);
  }

  /* Slim metrics strip matching tray */
  .metrics {
    display: grid;
    grid-template-columns: 1fr 1fr auto;
    align-items: end;
    gap: 12px;
  }

  .metric {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .metric-label {
    display: flex;
    justify-content: space-between;
    font-size: 11px;
    color: var(--muted);
    font-weight: 500;
  }
  .metric-label span:last-child {
    color: var(--text);
    font-variant-numeric: tabular-nums;
  }

  .bar {
    height: 3.5px;
    border-radius: 999px;
    background: rgba(255, 255, 255, 0.11);
    overflow: hidden;
  }

  .bar-fill {
    height: 100%;
    border-radius: 999px;
    background: linear-gradient(90deg, var(--teal), var(--emerald));
    width: 0%;
    transition: width 0.65s var(--ease);
    box-shadow: 0 0 10px rgba(45, 212, 191, 0.4);
  }
  .bar-fill.pc {
    background: linear-gradient(90deg, #38bdf8, #2dd4bf);
  }

  .chip-row {
    display: flex;
    align-items: center;
    gap: 6px;
  }

  .chip {
    padding: 3px 9px;
    border-radius: 999px;
    font-size: 10.5px;
    font-weight: 600;
    border: 1px solid var(--hairline);
    background: rgba(255, 255, 255, 0.05);
    color: var(--muted);
    white-space: nowrap;
  }
  .chip.ok {
    background: var(--emerald-soft);
    border-color: var(--emerald-border);
    color: #6ee7b7;
  }

  /* Menu list styling like native Apple / Fluent popup */
  .section-label {
    font-size: 10.5px;
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    color: var(--dim);
    padding: 12px 18px 4px;
  }

  .row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 11px 18px;
    cursor: pointer;
    transition: background 0.18s var(--ease), transform 0.12s var(--ease);
    border: none;
    background: transparent;
    width: 100%;
    color: inherit;
    text-align: left;
    font-family: inherit;
  }

  button.row:hover { background: var(--glass-hover); }
  button.row:active { background: var(--glass-active); transform: scale(0.992); }
  button.row:disabled { opacity: 0.42; cursor: default; transform: none; }
  button.row:disabled:hover { background: transparent; }

  .row-left {
    display: flex;
    align-items: center;
    gap: 11px;
    min-width: 0;
  }

  .row-icon {
    width: 26px;
    height: 26px;
    border-radius: 8px;
    background: var(--glass-card);
    border: 1px solid var(--hairline);
    display: grid;
    place-items: center;
    flex-shrink: 0;
    font-size: 13px;
  }
  .row-icon.green { background: var(--emerald-soft); border-color: var(--emerald-border); color: var(--emerald); }
  .row-icon.red { background: rgba(248, 113, 113, 0.14); border-color: rgba(248, 113, 113, 0.3); color: var(--red); }
  .row-icon.blue { background: rgba(96, 165, 250, 0.14); border-color: rgba(96, 165, 250, 0.3); color: var(--blue); }

  .row-title {
    font-size: 13px;
    font-weight: 500;
    color: var(--text);
  }
  .row-desc {
    font-size: 11px;
    color: var(--muted);
    margin-top: 1px;
  }

  .row-meta {
    font-size: 11.5px;
    color: var(--muted);
    white-space: nowrap;
    flex-shrink: 0;
  }

  .divider {
    height: 1px;
    background: var(--hairline);
    margin: 4px 16px;
  }

  /* Apple iOS-style switch */
  .switch {
    position: relative;
    width: 38px;
    height: 22px;
    flex-shrink: 0;
  }
  .switch input { opacity: 0; width: 0; height: 0; }
  .slider {
    position: absolute;
    inset: 0;
    border-radius: 999px;
    background: rgba(255, 255, 255, 0.16);
    transition: background 0.25s var(--ease);
    cursor: pointer;
  }
  .slider::before {
    content: "";
    position: absolute;
    width: 16px;
    height: 16px;
    left: 3px;
    top: 3px;
    border-radius: 50%;
    background: #fff;
    box-shadow: 0 2px 5px rgba(0,0,0,0.35);
    transition: transform 0.28s cubic-bezier(0.34, 1.4, 0.64, 1);
  }
  .switch input:checked + .slider {
    background: var(--emerald);
  }
  .switch input:checked + .slider::before {
    transform: translateX(16px);
  }

  /* Compact stepper */
  .stepper {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    background: rgba(255, 255, 255, 0.06);
    border: 1px solid var(--hairline);
    border-radius: 999px;
    padding: 2px 4px;
  }
  .step-btn {
    width: 22px;
    height: 22px;
    border-radius: 50%;
    border: none;
    background: rgba(255,255,255,0.08);
    color: var(--text);
    font-size: 13px;
    cursor: pointer;
    transition: background 0.15s var(--ease), transform 0.1s;
  }
  .step-btn:hover { background: rgba(255,255,255,0.16); }
  .step-btn:active { transform: scale(0.92); }
  .step-val {
    min-width: 26px;
    text-align: center;
    font-size: 12px;
    font-weight: 600;
    font-variant-numeric: tabular-nums;
  }

  /* Collapsible log drawer */
  .log-toggle {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 11px 18px;
    width: 100%;
    background: transparent;
    border: none;
    color: var(--muted);
    font-size: 12px;
    font-weight: 500;
    cursor: pointer;
    font-family: inherit;
    transition: background 0.18s var(--ease);
  }
  .log-toggle:hover { background: var(--glass-hover); color: var(--text); }
  .chev { transition: transform 0.28s var(--ease); font-size: 11px; }
  .chev.open { transform: rotate(180deg); }

  .log-wrap {
    max-height: 0;
    overflow: hidden;
    transition: max-height 0.35s var(--ease);
  }
  .log-wrap.open { max-height: 210px; }

  .log-box {
    margin: 0 12px 12px;
    padding: 10px 12px;
    background: rgba(8, 10, 14, 0.72);
    border: 1px solid var(--hairline);
    border-radius: var(--radius-md);
    font-family: "Cascadia Code", "Consolas", monospace;
    font-size: 10.5px;
    line-height: 1.5;
    color: #c7cedb;
    height: 185px;
    overflow-y: auto;
    user-select: text;
  }
  .log-box::-webkit-scrollbar { width: 5px; }
  .log-box::-webkit-scrollbar-thumb { background: rgba(255,255,255,0.16); border-radius: 99px; }

  .toast {
    position: fixed;
    bottom: 18px;
    left: 50%;
    transform: translateX(-50%) translateY(20px);
    opacity: 0;
    pointer-events: none;
    background: rgba(34, 37, 44, 0.94);
    backdrop-filter: blur(18px);
    border: 1px solid var(--hairline);
    color: var(--text);
    padding: 9px 16px;
    border-radius: 999px;
    font-size: 12px;
    font-weight: 500;
    box-shadow: 0 14px 36px rgba(0,0,0,0.45);
    transition: all 0.28s var(--ease);
    white-space: nowrap;
  }
  .toast.show {
    opacity: 1;
    transform: translateX(-50%) translateY(0);
  }
</style>
</head>
<body>
  <div class="shell">
    <!-- Top Glass Status Card -->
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
        <div class="chip-row">
          <span id="appChip" class="chip">App …</span>
        </div>
      </div>
    </div>

    <!-- Main Actions Card -->
    <div class="card">
      <div class="section-label">Điều khiển nhanh</div>
      <button id="btnStart" class="row">
        <div class="row-left">
          <div class="row-icon green">▶</div>
          <div>
            <div class="row-title">Bắt đầu kiếm điểm ngay</div>
            <div class="row-desc">Tự chạy lặp tới khi đạt MAX PC & Mobile</div>
          </div>
        </div>
        <span class="row-meta">Tự động ›</span>
      </button>

      <button id="btnStop" class="row" disabled>
        <div class="row-left">
          <div class="row-icon red">■</div>
          <div>
            <div class="row-title">Dừng lượt đang chạy</div>
            <div class="row-desc">Ngắt an toàn tiến trình hiện tại</div>
          </div>
        </div>
        <span class="row-meta" id="stopMeta">Đang nghỉ</span>
      </button>

      <div class="divider"></div>

      <button id="btnLogin" class="row">
        <div class="row-left">
          <div class="row-icon blue">🔑</div>
          <div>
            <div class="row-title">Đăng nhập tài khoản Microsoft</div>
            <div class="row-desc" id="loginDesc">Chỉ cần đăng nhập 1 lần đầu tiên</div>
          </div>
        </div>
        <span class="row-meta">Mở ›</span>
      </button>

      <button id="btnTray" class="row">
        <div class="row-left">
          <div class="row-icon">◫</div>
          <div>
            <div class="row-title">Mở icon khay hệ thống</div>
            <div class="row-desc">Hiện bảng nổi nhỏ ở góc phải Taskbar</div>
          </div>
        </div>
        <span class="row-meta" id="trayMeta">Bật ›</span>
      </button>
    </div>

    <!-- Settings Card with smooth iOS toggles -->
    <div class="card">
      <div class="section-label">Tùy chọn</div>

      <div class="row">
        <div class="row-left">
          <div>
            <div class="row-title">Tìm kiếm PC</div>
            <div class="row-desc">Tối đa 90 điểm / ngày</div>
          </div>
        </div>
        <label class="switch"><input id="swPc" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="row">
        <div class="row-left">
          <div>
            <div class="row-title">Tìm kiếm Mobile</div>
            <div class="row-desc">Tối đa 60 điểm / ngày</div>
          </div>
        </div>
        <label class="switch"><input id="swMob" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="row">
        <div class="row-left">
          <div>
            <div class="row-title">App Microsoft Rewards Desktop</div>
            <div class="row-desc">Tự bỏ qua nếu máy chưa cài app</div>
          </div>
        </div>
        <label class="switch"><input id="swApp" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="row">
        <div class="row-left">
          <div>
            <div class="row-title">Duyệt Edge 30 phút</div>
            <div class="row-desc">Chỉ bật nếu tài khoản có mục này</div>
          </div>
        </div>
        <label class="switch"><input id="swEdge" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="divider"></div>

      <div class="row">
        <div class="row-left">
          <div>
            <div class="row-title">Tự chạy sau khi mở máy 5 phút</div>
            <div class="row-desc">Không cần thao tác hàng ngày</div>
          </div>
        </div>
        <label class="switch"><input id="swAuto" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="row">
        <div class="row-left">
          <div>
            <div class="row-title">Hiện cửa sổ trình duyệt khi chạy</div>
            <div class="row-desc">Dùng khi muốn xem bot thao tác</div>
          </div>
        </div>
        <label class="switch"><input id="swShow" type="checkbox" /><span class="slider"></span></label>
      </div>

      <div class="row">
        <div class="row-left">
          <div>
            <div class="row-title">Thời gian nghỉ Cooldown</div>
            <div class="row-desc">Số phút chờ giữa các đợt khi bị giới hạn</div>
          </div>
        </div>
        <div class="stepper">
          <button class="step-btn" id="cdMinus">−</button>
          <span class="step-val" id="cdVal">3</span>
          <button class="step-btn" id="cdPlus">+</button>
        </div>
      </div>

      <div class="divider"></div>

      <button id="btnClean" class="row">
        <div class="row-left">
          <div>
            <div class="row-title">Dọn rác & nhẹ máy</div>
            <div class="row-desc">Xóa cache tạm & log cũ (&gt; 60 ngày), giữ nguyên đăng nhập</div>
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
  let cooldown = 3;
  let toastTimer = null;
  let lastLogCount = 0;

  const $ = (id) => document.getElementById(id);

  function showToast(msg) {
    const el = $('toast');
    el.textContent = msg;
    el.classList.add('show');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove('show'), 2600);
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

    $('pointsPill').textContent = pts.toLocaleString('en-US') + ' pts';
    $('pcLabel').textContent = `${pcCur}/${pcMax}`;
    $('mobLabel').textContent = `${mobCur}/${mobMax}`;
    $('pcBar').style.width = `${Math.min(100, Math.round((pcCur / pcMax) * 100))}%`;
    $('mobBar').style.width = `${Math.min(100, Math.round((mobCur / mobMax) * 100))}%`;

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
      const data = await r.json();
      render(data);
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
