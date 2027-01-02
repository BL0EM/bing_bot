#!/usr/bin/env python3
"""
Giao diện web cục bộ phong cách Windows 11 Fluent / Apple macOS Dark Glass
cho "Công cụ kiếm tiền tiêu vặt" — đồng bộ thiết kế với rewards-tray.exe.
Chạy thuần Python stdlib + mở bằng Microsoft Edge --app= (không cần cài thêm thư viện).
"""

from __future__ import annotations

import ctypes
import ctypes.wintypes as wintypes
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
APP_ICON_PNG = ROOT_DIR / "app_icon.png"
APP_ICON_ICO = ROOT_DIR / "app_icon.ico"
UI_PROFILE_DIR = DATA_DIR / "ui_profile"


def _no_window_flags() -> int:
    return subprocess.CREATE_NO_WINDOW if sys.platform == "win32" else 0


# --- Win32 Frameless Window Helpers (strips black Edge title bar for macOS traffic-light bar) ---
_UI_HWND: int = 0

if sys.platform == "win32":
    _user32 = ctypes.windll.user32
    _dwmapi = ctypes.windll.dwmapi
    _GWL_STYLE = -16
    _WS_CAPTION = 0x00C00000
    _WS_THICKFRAME = 0x00040000
    _SWP_NOSIZE = 0x0001
    _SWP_NOMOVE = 0x0002
    _SWP_NOZORDER = 0x0004
    _SWP_FRAMECHANGED = 0x0020
    _SW_MINIMIZE = 6
    _SW_MAXIMIZE = 3
    _SW_RESTORE = 9
    _WM_NCLBUTTONDOWN = 0x00A1
    _WM_CLOSE = 0x0010
    _HTCAPTION = 2
    _DWMWA_WINDOW_CORNER_PREFERENCE = 33
    _DWMWCP_ROUND = 2


def _find_ui_hwnd() -> int:
    global _UI_HWND
    if sys.platform != "win32":
        return 0
    if _UI_HWND and _user32.IsWindow(_UI_HWND):
        return _UI_HWND
    found = [0]

    @ctypes.WINFUNCTYPE(wintypes.BOOL, wintypes.HWND, wintypes.LPARAM)
    def _enum_cb(hwnd: int, _lp: int) -> bool:
        if not _user32.IsWindowVisible(hwnd):
            return True
        buf = ctypes.create_unicode_buffer(256)
        _user32.GetWindowTextW(hwnd, buf, 256)
        if "Công cụ kiếm tiền tiêu vặt" in buf.value:
            cls = ctypes.create_unicode_buffer(128)
            _user32.GetClassNameW(hwnd, cls, 128)
            if "Chrome_WidgetWin" in cls.value:
                found[0] = hwnd
                return False
        return True

    _user32.EnumWindows(_enum_cb, 0)
    if found[0]:
        _UI_HWND = found[0]
    return _UI_HWND


def _apply_frameless_style_async() -> None:
    if sys.platform != "win32":
        return

    def _worker() -> None:
        for _ in range(40):
            hwnd = _find_ui_hwnd()
            if hwnd:
                style = _user32.GetWindowLongW(hwnd, _GWL_STYLE)
                new_style = style & ~_WS_CAPTION
                _user32.SetWindowLongW(hwnd, _GWL_STYLE, new_style)
                pref = ctypes.c_int(_DWMWCP_ROUND)
                try:
                    _dwmapi.DwmSetWindowAttribute(
                        hwnd,
                        _DWMWA_WINDOW_CORNER_PREFERENCE,
                        ctypes.byref(pref),
                        ctypes.sizeof(pref),
                    )
                except Exception:
                    pass
                _user32.SetWindowPos(
                    hwnd,
                    0,
                    0,
                    0,
                    0,
                    0,
                    _SWP_NOMOVE | _SWP_NOSIZE | _SWP_NOZORDER | _SWP_FRAMECHANGED,
                )
                return
            time.sleep(0.15)

    threading.Thread(target=_worker, daemon=True).start()


def _win_action(action: str) -> bool:
    if sys.platform != "win32":
        return False
    hwnd = _find_ui_hwnd()
    if not hwnd:
        return False
    if action == "drag":
        _user32.ReleaseCapture()
        _user32.SendMessageW(hwnd, _WM_NCLBUTTONDOWN, _HTCAPTION, 0)
        return True
    if action == "minimize":
        _user32.ShowWindow(hwnd, _SW_MINIMIZE)
        return True
    if action == "maximize":
        if _user32.IsZoomed(hwnd):
            _user32.ShowWindow(hwnd, _SW_RESTORE)
        else:
            _user32.ShowWindow(hwnd, _SW_MAXIMIZE)
        return True
    if action == "close":
        _user32.PostMessageW(hwnd, _WM_CLOSE, 0, 0)
        return True
    return False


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
<meta http-equiv="Cache-Control" content="no-store, no-cache, must-revalidate" />
<meta name="theme-color" content="#e6f4ff" />
<meta name="viewport" content="width=device-width, initial-scale=1.0" />
<link rel="icon" type="image/png" href="/app_icon.png" />
<link rel="shortcut icon" href="/favicon.ico" />
<link rel="manifest" href="/manifest.webmanifest" />
<title>Công cụ kiếm tiền tiêu vặt</title>
<style>
  :root {
    --ink: #2b2d42;
    --bg-sky: #dff6ff;
    --bg-cream: #fff8e7;
    --bg-mint: #e6fff3;
    --card: #ffffff;
    --text: #2b2d42;
    --muted: #64748b;
    --sun: #ffd166;
    --coral: #ff6b6b;
    --mint: #06d6a0;
    --mint-dark: #05a87d;
    --sky: #4cc9f0;
    --sky-dark: #2596be;
    --purple: #a78bfa;
    --radius-lg: 22px;
    --radius-md: 14px;
    --bounce: cubic-bezier(0.34, 1.56, 0.64, 1);
  }

  * {
    box-sizing: border-box;
    margin: 0;
    padding: 0;
    -webkit-font-smoothing: antialiased;
    user-select: none;
    cursor: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='30' height='30' viewBox='0 0 30 30'%3E%3Cpath d='M5 4 L22 14 L14.2 16.2 L11.5 24 Z' fill='%23ffd166' stroke='%232b2d42' stroke-width='2.6' stroke-linejoin='round' stroke-linecap='round'/%3E%3Ccircle cx='20' cy='22' r='3.2' fill='%2306d6a0' stroke='%232b2d42' stroke-width='1.8'/%3E%3C/svg%3E") 5 4, auto;
  }

  button, a, label, .switch, .slider, .step-btn, .log-toggle, .tl-btn, input[type="checkbox"] {
    cursor: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='32' height='32' viewBox='0 0 32 32'%3E%3Cpath d='M13 4 C13 2.5 16.5 2.5 16.5 4 L16.5 12.5 L18.5 12.5 C20 12.5 21 13.5 21 14.8 L22.5 14.8 C24 14.8 25 15.8 25 17.2 L25 21.5 C25 25.2 22.2 27.5 18.2 27.5 L13.8 27.5 C10.8 27.5 8.8 25.5 7.4 22.8 L5.2 18.4 C4.4 16.8 6.4 15.1 7.9 16.1 L11 18.2 L11 4 C11 2.5 13 2.5 13 4 Z' fill='%23ffffff' stroke='%232b2d42' stroke-width='2.4' stroke-linejoin='round' stroke-linecap='round'/%3E%3Crect x='10.5' y='24.5' width='12' height='4.5' rx='2.2' fill='%23ffd166' stroke='%232b2d42' stroke-width='2.2'/%3E%3Ccircle cx='14.7' cy='6.2' r='1.3' fill='%2306d6a0'/%3E%3C/svg%3E") 13 4, pointer !important;
  }

  /* macOS Traffic-Light Colorful Cartoon Title Bar */
  .mac-bar {
    position: sticky;
    top: 0;
    z-index: 50;
    width: 100%;
    max-width: 460px;
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 8px 14px;
    margin-bottom: 10px;
    border-radius: 999px;
    background: linear-gradient(90deg, #ffe5ec 0%, #fff3bf 48%, #d8f8ff 100%);
    border: 2.5px solid var(--ink);
    box-shadow: 0 4px 0 var(--ink), 0 8px 20px rgba(43, 45, 66, 0.14);
  }
  .mac-lights {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .tl-btn {
    width: 15px;
    height: 15px;
    border-radius: 50%;
    border: 2px solid var(--ink);
    display: grid;
    place-items: center;
    font-size: 9px;
    font-weight: 900;
    line-height: 1;
    color: transparent;
    transition: transform 0.22s var(--bounce), color 0.16s ease;
  }
  .mac-lights:hover .tl-btn { color: var(--ink); }
  .tl-btn:hover { transform: scale(1.22); }
  .tl-btn:active { transform: scale(0.9); }
  .tl-close { background: #ff5f57; }
  .tl-min { background: #febc2e; }
  .tl-max { background: #28c840; }

  .mac-title {
    display: flex;
    align-items: center;
    gap: 7px;
    font-size: 12px;
    font-weight: 800;
    color: var(--ink);
    letter-spacing: -0.01em;
    pointer-events: none;
  }
  .mac-title img { width: 18px; height: 18px; border-radius: 5px; }
  .mac-spacer { width: 58px; }

  body {
    font-family: "Segoe UI Variable Display", "Segoe UI Rounded", "Segoe UI", system-ui, sans-serif;
    background: linear-gradient(155deg, var(--bg-sky) 0%, var(--bg-cream) 52%, var(--bg-mint) 100%);
    color: var(--text);
    min-height: 100vh;
    padding: 16px 16px 24px;
    display: flex;
    justify-content: center;
    overflow-x: hidden;
    position: relative;
  }

  /* Floating cartoon bubbles */
  .bubble {
    position: fixed;
    border-radius: 50%;
    border: 2.5px solid var(--ink);
    opacity: 0.22;
    pointer-events: none;
    z-index: 0;
    animation: floatY 6s ease-in-out infinite;
  }
  .b1 { width: 70px; height: 70px; background: var(--sun); top: 18px; left: 10px; animation-delay: 0s; }
  .b2 { width: 46px; height: 46px; background: var(--sky); bottom: 32px; right: 18px; animation-delay: 1.5s; }
  .b3 { width: 32px; height: 32px; background: var(--coral); top: 180px; right: 14px; animation-delay: 0.8s; }

  @keyframes floatY {
    0%, 100% { transform: translateY(0) rotate(0deg); }
    50% { transform: translateY(-14px) rotate(8deg); }
  }

  .shell {
    width: 100%;
    max-width: 460px;
    display: flex;
    flex-direction: column;
    gap: 13px;
    position: relative;
    z-index: 1;
  }

  .card {
    background: rgba(255, 255, 255, 0.92);
    backdrop-filter: blur(24px) saturate(150%);
    -webkit-backdrop-filter: blur(24px) saturate(150%);
    border: 2px solid #cbd5e1;
    border-radius: 24px;
    box-shadow:
      0 10px 28px rgba(30, 41, 59, 0.08),
      0 3px 0 rgba(43, 45, 66, 0.14);
    position: relative;
    overflow: hidden;
    opacity: 0;
    transform: translateY(18px) scale(0.95);
    animation: popIn 0.55s var(--bounce) forwards;
  }
  .card:nth-child(2) { animation-delay: 0.06s; }
  .card:nth-child(3) { animation-delay: 0.12s; }
  .card:nth-child(4) { animation-delay: 0.18s; }

  @keyframes popIn {
    to { opacity: 1; transform: translateY(0) scale(1); }
  }

  /* Bouncy sliding highlight pill */
  .capsule-layer { position: relative; padding: 6px 0; }
  .liquid-pill {
    position: absolute;
    left: 8px;
    right: 8px;
    top: 0;
    height: 44px;
    border-radius: 14px;
    background: #fff3bf;
    border: 2px solid var(--ink);
    box-shadow: 0 2px 0 rgba(43, 45, 66, 0.2);
    pointer-events: none;
    opacity: 0;
    will-change: transform, height, opacity;
    z-index: 0;
  }
  .liquid-pill.danger {
    background: #ffd6d6;
  }

  /* Hero card */
  .hero {
    background: linear-gradient(135deg, #fffdf4, #f0fbff);
    padding: 15px 16px 14px;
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

  .brand { display: flex; align-items: center; gap: 11px; min-width: 0; }

  .mascot {
    width: 46px;
    height: 46px;
    border-radius: 15px;
    background: transparent;
    display: grid;
    place-items: center;
    flex-shrink: 0;
    animation: bob 2.6s ease-in-out infinite;
    overflow: hidden;
  }
  .mascot img { width: 100%; height: 100%; object-fit: contain; display: block; }
  @keyframes bob {
    0%, 100% { transform: translateY(0) rotate(-3deg); }
    50% { transform: translateY(-4px) rotate(4deg); }
  }

  .brand-text { display: flex; flex-direction: column; min-width: 0; }
  .title { font-size: 15px; font-weight: 800; color: var(--ink); letter-spacing: -0.01em; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .subtitle { font-size: 11.5px; font-weight: 600; color: var(--muted); display: flex; align-items: center; gap: 6px; margin-top: 1px; }

  .dot {
    width: 9px;
    height: 9px;
    border-radius: 50%;
    background: var(--mint);
    border: 2px solid var(--ink);
  }
  .dot.running {
    background: var(--sun);
    animation: pulse 0.9s var(--bounce) infinite;
  }
  @keyframes pulse {
    0%, 100% { transform: scale(1); }
    50% { transform: scale(1.4); }
  }

  .pts-pill {
    padding: 5px 12px;
    border-radius: 999px;
    background: var(--mint);
    border: 2.5px solid var(--ink);
    box-shadow: 0 3px 0 var(--ink);
    color: var(--ink);
    font-size: 12.5px;
    font-weight: 800;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
    transition: transform 0.35s var(--bounce);
  }
  .pts-pill.pop { transform: scale(1.18) rotate(-4deg); }

  /* Candy-striped progress bars */
  .metrics {
    display: grid;
    grid-template-columns: 1fr 1fr auto;
    align-items: end;
    gap: 10px;
  }
  .metric { display: flex; flex-direction: column; gap: 5px; }
  .metric-label { display: flex; justify-content: space-between; font-size: 11px; font-weight: 700; color: var(--ink); }

  .bar {
    height: 11px;
    border-radius: 999px;
    background: #eef2f7;
    border: 2px solid var(--ink);
    overflow: hidden;
  }
  .bar-fill {
    height: 100%;
    border-radius: 999px;
    background: repeating-linear-gradient(-45deg, var(--mint), var(--mint) 6px, #33e7b6 6px, #33e7b6 12px);
    width: 0%;
    transition: width 0.7s var(--bounce);
  }
  .bar-fill.pc {
    background: repeating-linear-gradient(-45deg, var(--sky), var(--sky) 6px, #72d6f6 6px, #72d6f6 12px);
  }
  .bar-fill.shimmer {
    background-size: 200% 100%;
    animation: stripes 1.2s linear infinite;
  }
  @keyframes stripes {
    from { background-position: 0 0; }
    to   { background-position: 24px 0; }
  }

  .chip {
    padding: 3px 10px;
    border-radius: 999px;
    font-size: 10.5px;
    font-weight: 800;
    border: 2px solid var(--ink);
    background: #f1f5f9;
    color: var(--ink);
    white-space: nowrap;
  }
  .chip.ok {
    background: var(--mint);
    box-shadow: 0 2px 0 var(--ink);
  }

  .section-label {
    font-size: 10.5px;
    font-weight: 800;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    color: var(--muted);
    padding: 8px 16px 3px;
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
    transition: transform 0.16s var(--bounce), opacity 0.2s;
  }
  button.row:active { transform: translateY(2px) scale(0.985); }
  button.row:disabled { opacity: 0.42; cursor: default; transform: none; }

  .row-left { display: flex; align-items: center; gap: 10px; min-width: 0; }

  .icon-badge {
    width: 30px;
    height: 30px;
    border-radius: 10px;
    border: 2px solid var(--ink);
    background: #f8fafc;
    box-shadow: 0 2px 0 var(--ink);
    display: grid;
    place-items: center;
    font-size: 15px;
    flex-shrink: 0;
    transition: transform 0.25s var(--bounce);
  }
  button.row:hover .icon-badge { transform: scale(1.12) rotate(-6deg); }
  .icon-badge.mint { background: var(--mint); }
  .icon-badge.coral { background: var(--coral); }
  .icon-badge.sky { background: var(--sky); }
  .icon-badge.purple { background: var(--purple); }
  .icon-badge.sun { background: var(--sun); }

  .row-title { font-size: 13px; font-weight: 700; color: var(--ink); }
  .row-desc { font-size: 10.5px; font-weight: 600; color: var(--muted); margin-top: 1px; }
  .row-meta { font-size: 11px; font-weight: 800; color: var(--ink); white-space: nowrap; flex-shrink: 0; }

  .divider {
    height: 2px;
    background: repeating-linear-gradient(90deg, #cbd5e1 0, #cbd5e1 6px, transparent 6px, transparent 10px);
    margin: 4px 16px;
    position: relative;
    z-index: 1;
  }

  /* Cartoon Bouncy Switch (pixel-perfect symmetric alignment) */
  .switch { position: relative; width: 46px; height: 26px; flex-shrink: 0; display: inline-block; }
  .switch input { opacity: 0; width: 0; height: 0; position: absolute; }
  .slider {
    position: absolute;
    inset: 0;
    border-radius: 999px;
    background: #e2e8f0;
    border: 2px solid var(--ink);
    transition: background 0.25s ease;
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
    border: 2px solid var(--ink);
    box-sizing: border-box;
    transition: transform 0.36s var(--bounce);
  }
  .switch input:checked + .slider { background: var(--mint); }
  .switch input:checked + .slider::before { transform: translateX(20px); }

  /* Comic Stepper */
  .stepper {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    background: #f8fafc;
    border: 2.5px solid var(--ink);
    border-radius: 999px;
    padding: 2px 4px;
    box-shadow: 0 2px 0 var(--ink);
  }
  .step-btn {
    width: 22px;
    height: 22px;
    border-radius: 50%;
    border: 2px solid var(--ink);
    background: var(--sun);
    color: var(--ink);
    font-size: 14px;
    font-weight: 800;
    line-height: 1;
    cursor: pointer;
    transition: transform 0.2s var(--bounce);
  }
  .step-btn:hover { transform: scale(1.1); }
  .step-btn:active { transform: scale(0.85); }
  .step-val { min-width: 24px; text-align: center; font-size: 12.5px; font-weight: 800; font-variant-numeric: tabular-nums; }

  /* Collapsible log drawer */
  .log-toggle {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 10px 16px;
    width: 100%;
    background: transparent;
    border: none;
    color: var(--ink);
    font-size: 12.5px;
    font-weight: 700;
    cursor: pointer;
    font-family: inherit;
  }
  .chev { transition: transform 0.35s var(--bounce); font-size: 13px; }
  .chev.open { transform: rotate(180deg); }

  .log-wrap { max-height: 0; overflow: hidden; transition: max-height 0.4s ease; }
  .log-wrap.open { max-height: 195px; }

  .log-box {
    margin: 0 12px 12px;
    padding: 9px 11px;
    background: #1e293b;
    border: 2.5px solid var(--ink);
    border-radius: var(--radius-md);
    font-family: "Cascadia Code", "Consolas", monospace;
    font-size: 10px;
    line-height: 1.5;
    color: #e2e8f0;
    height: 165px;
    overflow-y: auto;
    user-select: text;
  }

  .toast {
    position: fixed;
    bottom: 16px;
    left: 50%;
    transform: translateX(-50%) translateY(28px) scale(0.85);
    opacity: 0;
    pointer-events: none;
    background: var(--sun);
    border: 2.5px solid var(--ink);
    box-shadow: 0 4px 0 var(--ink);
    color: var(--ink);
    padding: 8px 18px;
    border-radius: 999px;
    font-size: 12px;
    font-weight: 800;
    transition: transform 0.38s var(--bounce), opacity 0.22s ease;
    white-space: nowrap;
    z-index: 10;
  }
  .toast.show { opacity: 1; transform: translateX(-50%) translateY(0) scale(1); }
</style>
</head>
<body>
  <div class="bubble b1"></div>
  <div class="bubble b2"></div>
  <div class="bubble b3"></div>

  <div class="shell">
    <!-- Custom Colorful macOS Traffic-Light Title Bar -->
    <div id="macBar" class="mac-bar">
      <div class="mac-lights">
        <button id="winClose" class="tl-btn tl-close" title="Đóng">×</button>
        <button id="winMin" class="tl-btn tl-min" title="Thu nhỏ">−</button>
        <button id="winMax" class="tl-btn tl-max" title="Phóng to">+</button>
      </div>
      <div class="mac-title">
        <img src="/app_icon.png" alt="" />
        <span>Công cụ kiếm tiền tiêu vặt</span>
      </div>
      <div class="mac-spacer"></div>
    </div>

    <!-- Hero Card -->
    <div class="card hero">
      <div class="hero-top">
        <div class="brand">
          <div class="mascot" aria-hidden="true"><img src="/app_icon.png" alt="coin" /></div>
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
          <div class="metric-label"><span>💻 PC</span><span id="pcLabel">0/90</span></div>
          <div class="bar"><div id="pcBar" class="bar-fill pc"></div></div>
        </div>
        <div class="metric">
          <div class="metric-label"><span>📱 Mobile</span><span id="mobLabel">0/60</span></div>
          <div class="bar"><div id="mobBar" class="bar-fill"></div></div>
        </div>
        <span id="appChip" class="chip">App …</span>
      </div>
    </div>

    <!-- Actions Card -->
    <div class="card capsule-layer">
      <div class="liquid-pill"></div>
      <div class="section-label">🎮 Điều khiển nhanh</div>

      <button id="btnStart" class="row" data-pill="1">
        <div class="row-left">
          <span class="icon-badge mint">🚀</span>
          <div>
            <div class="row-title">Bắt đầu kiếm điểm ngay</div>
            <div class="row-desc">Tự chạy lặp tới khi đạt MAX PC & Mobile</div>
          </div>
        </div>
        <span class="row-meta">Chạy ›</span>
      </button>

      <button id="btnStop" class="row" data-pill="1" data-danger="1" disabled>
        <div class="row-left">
          <span class="icon-badge coral">🛑</span>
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
          <span class="icon-badge sky">🔑</span>
          <div>
            <div class="row-title">Đăng nhập tài khoản Microsoft</div>
            <div class="row-desc" id="loginDesc">Chỉ cần đăng nhập 1 lần đầu tiên</div>
          </div>
        </div>
        <span class="row-meta">Mở ›</span>
      </button>

      <button id="btnTray" class="row" data-pill="1">
        <div class="row-left">
          <span class="icon-badge purple">🧩</span>
          <div>
            <div class="row-title">Icon khay hệ thống</div>
            <div class="row-desc">Hiện bảng nổi nhỏ ở góc phải Taskbar</div>
          </div>
        </div>
        <span class="row-meta" id="trayMeta">Bật ›</span>
      </button>
    </div>

    <!-- Settings Card -->
    <div class="card capsule-layer">
      <div class="liquid-pill"></div>
      <div class="section-label">⚙️ Tùy chọn</div>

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
          <span class="icon-badge sun">🧹</span>
          <div>
            <div class="row-title">Dọn rác & nhẹ máy</div>
            <div class="row-desc">Xóa cache tạm & log cũ (&gt; 60 ngày)</div>
          </div>
        </div>
        <span class="row-meta">Dọn ›</span>
      </button>
    </div>

    <!-- Log Card -->
    <div class="card">
      <button id="logToggle" class="log-toggle">
        <span>📜 Nhật ký hoạt động</span>
        <span id="logChev" class="chev">▾</span>
      </button>
      <div id="logWrap" class="log-wrap">
        <div id="logBox" class="log-box"></div>
      </div>
    </div>
  </div>

  <div id="toast" class="toast"></div>

<script>
  // Strict capture-phase blocker on window: F12, DevTools, View Source, Save, Print, Right-click menu
  const blockEvent = (e) => {
    e.preventDefault();
    e.stopPropagation();
    if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
    return false;
  };
  window.addEventListener('contextmenu', blockEvent, true);
  document.addEventListener('contextmenu', blockEvent, true);
  window.addEventListener('dragstart', blockEvent, true);
  window.addEventListener('keydown', (e) => {
    const k = (e.key || '').toLowerCase();
    const code = e.keyCode || e.which || 0;
    if (
      e.key === 'F12' || code === 123 ||
      (e.ctrlKey && e.shiftKey && (k === 'i' || k === 'j' || k === 'c' || k === 'k' || code === 73 || code === 74 || code === 67)) ||
      (e.ctrlKey && (k === 'u' || k === 's' || k === 'p' || code === 85 || code === 83 || code === 80)) ||
      (e.metaKey && e.altKey && (k === 'i' || k === 'j' || k === 'c'))
    ) {
      return blockEvent(e);
    }
  }, true);

  // Damped spring physics for bouncy sliding cartoon pill
  function attachLiquidCapsule(container) {
    const pill = container.querySelector('.liquid-pill');
    const items = container.querySelectorAll('[data-pill="1"]');
    if (!pill || !items.length) return;

    const st = { y: 0, vy: 0, ty: 0, h: 42, vh: 0, th: 42, a: 0, va: 0, ta: 0, init: false, raf: 0, last: 0 };
    const stiffness = 400;
    const damping = 24;

    function tick(now) {
      if (!st.last) st.last = now;
      const dt = Math.min(0.032, (now - st.last) / 1000);
      st.last = now;

      const ay = (st.ty - st.y) * stiffness - st.vy * damping;
      const ah = (st.th - st.h) * stiffness - st.vh * damping;
      const aa = (st.ta - st.a) * 280 - st.va * 24;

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

      if (moving) { st.raf = requestAnimationFrame(tick); }
      else { st.raf = 0; st.last = 0; if (st.ta === 0) st.init = false; }
    }

    function kick() { if (!st.raf) { st.last = 0; st.raf = requestAnimationFrame(tick); } }

    items.forEach((el) => {
      el.addEventListener('pointerenter', () => {
        if (el.disabled) return;
        const cRect = container.getBoundingClientRect();
        const r = el.getBoundingClientRect();
        st.ty = r.top - cRect.top;
        st.th = r.height;
        st.ta = 1;
        pill.classList.toggle('danger', el.dataset.danger === '1');
        if (!st.init) { st.y = st.ty; st.h = st.th; st.vy = 0; st.vh = 0; st.init = true; }
        kick();
      });
    });

    container.addEventListener('pointerleave', () => { st.ta = 0; kick(); });
  }

  document.querySelectorAll('.capsule-layer').forEach(attachLiquidCapsule);

  let cooldown = 3, lastPts = -1, toastTimer = null, lastLogCount = 0;
  const $ = (id) => document.getElementById(id);

  function showToast(msg) {
    const el = $('toast');
    el.textContent = msg;
    el.classList.add('show');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove('show'), 2500);
  }

  async function post(url, body = {}) {
    const r = await fetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
    return r.json();
  }

  function render(data) {
    const st = data.status || {};
    const pts = Number(st.points || 0);
    const pcCur = Number(st.pc_cur || 0), pcMax = Math.max(1, Number(st.pc_max || 90));
    const mobCur = Number(st.mobile_cur || 0), mobMax = Math.max(1, Number(st.mobile_max || 60));

    const pill = $('pointsPill');
    pill.textContent = pts.toLocaleString('en-US') + ' pts';
    if (lastPts !== -1 && pts !== lastPts) {
      pill.classList.remove('pop'); void pill.offsetWidth; pill.classList.add('pop');
      setTimeout(() => pill.classList.remove('pop'), 360);
    }
    lastPts = pts;

    $('pcLabel').textContent = `${pcCur}/${pcMax}`;
    $('mobLabel').textContent = `${mobCur}/${mobMax}`;
    $('pcBar').style.width = `${Math.min(100, Math.round((pcCur / pcMax) * 100))}%`;
    $('mobBar').style.width = `${Math.min(100, Math.round((mobCur / mobMax) * 100))}%`;
    $('pcBar').classList.toggle('shimmer', !!data.running);
    $('mobBar').classList.toggle('shimmer', !!data.running);

    const appChip = $('appChip');
    if (st.rewards_app_done) { appChip.textContent = 'App ✓'; appChip.classList.add('ok'); }
    else { appChip.textContent = 'App chờ'; appChip.classList.remove('ok'); }

    const dot = $('statusDot'), statusText = $('statusText');
    if (data.running) {
      dot.classList.add('running'); statusText.textContent = 'Đang cày điểm…';
      $('btnStart').disabled = true; $('btnStop').disabled = false; $('stopMeta').textContent = 'Dừng ›';
    } else {
      dot.classList.remove('running');
      statusText.textContent = (pcCur >= pcMax && mobCur >= mobMax) ? 'MAX điểm hôm nay! 🎉' : 'Sẵn sàng';
      $('btnStart').disabled = false; $('btnStop').disabled = true; $('stopMeta').textContent = 'Đang nghỉ';
    }

    $('trayMeta').textContent = data.tray_running ? 'Đang bật' : 'Bật ›';
    $('loginDesc').textContent = data.has_profile ? 'Đã có hồ sơ đăng nhập sẵn' : 'Chưa đăng nhập — bấm để đăng nhập';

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
    try { render(await (await fetch('/api/status', { cache: 'no-store' })).json()); } catch {}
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
    showToast('Đã lưu tùy chọn ✨');
  }

  ['swPc', 'swMob', 'swApp', 'swEdge', 'swShow'].forEach((id) => $(id).addEventListener('change', saveConfig));
  $('swAuto').addEventListener('change', async (e) => { showToast((await post('/api/autostart', { enable: e.target.checked })).message || 'Đã cập nhật'); refresh(); });
  $('cdMinus').addEventListener('click', () => { cooldown = Math.max(1, cooldown - 1); $('cdVal').textContent = String(cooldown); saveConfig(); });
  $('cdPlus').addEventListener('click', () => { cooldown = Math.min(30, cooldown + 1); $('cdVal').textContent = String(cooldown); saveConfig(); });
  $('btnStart').addEventListener('click', async () => { showToast((await post('/api/start', { cooldown_minutes: cooldown, show_browser: $('swShow').checked })).message || 'Bắt đầu!'); refresh(); });
  $('btnStop').addEventListener('click', async () => { showToast((await post('/api/stop')).message || 'Đã dừng'); refresh(); });
  $('btnLogin').addEventListener('click', async () => { showToast((await post('/api/login')).message || 'Đang mở đăng nhập'); });
  $('btnTray').addEventListener('click', async () => { showToast((await post('/api/tray')).message || 'Đã bật khay hệ thống'); refresh(); });
  $('btnClean').addEventListener('click', async () => { showToast('Đang dọn rác…'); showToast((await post('/api/cleanup')).message || 'Dọn xong!'); refresh(); });
  $('logToggle').addEventListener('click', () => { $('logWrap').classList.toggle('open'); $('logChev').classList.toggle('open'); });

  // Wire macOS traffic-light buttons + native frameless dragging
  $('winClose').addEventListener('click', (e) => { e.stopPropagation(); post('/api/window/close'); window.close(); });
  $('winMin').addEventListener('click', (e) => { e.stopPropagation(); post('/api/window/minimize'); });
  $('winMax').addEventListener('click', (e) => { e.stopPropagation(); post('/api/window/maximize'); });
  $('macBar').addEventListener('pointerdown', (e) => {
    if (e.target.closest('.tl-btn') || e.button !== 0) return;
    post('/api/window/drag');
  });
  $('macBar').addEventListener('dblclick', (e) => {
    if (e.target.closest('.tl-btn')) return;
    post('/api/window/maximize');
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
            self.send_header("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if path == "/app_icon.png" and APP_ICON_PNG.exists():
            body = APP_ICON_PNG.read_bytes()
            self.send_response(HTTPStatus.OK)
            self.send_header("Content-Type", "image/png")
            self.send_header("Cache-Control", "public, max-age=86400")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if path == "/favicon.ico" and APP_ICON_ICO.exists():
            body = APP_ICON_ICO.read_bytes()
            self.send_response(HTTPStatus.OK)
            self.send_header("Content-Type", "image/x-icon")
            self.send_header("Cache-Control", "public, max-age=86400")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if path == "/manifest.webmanifest":
            manifest = {
                "name": "Công cụ kiếm tiền tiêu vặt",
                "short_name": "Tiền Tiêu Vặt",
                "start_url": "/",
                "display": "standalone",
                "background_color": "#e6f4ff",
                "theme_color": "#e6f4ff",
                "icons": [{"src": "/app_icon.png", "sizes": "256x256", "type": "image/png"}],
            }
            self._send_json(manifest)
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
        if path in ("/api/window/drag", "/api/window/minimize", "/api/window/maximize", "/api/window/close"):
            act = path.rsplit("/", 1)[-1]
            ok = _win_action(act)
            self._send_json({"ok": ok})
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
        UI_PROFILE_DIR.mkdir(parents=True, exist_ok=True)
        subprocess.Popen(
            [
                edge,
                f"--app={url}",
                f"--user-data-dir={UI_PROFILE_DIR}",
                "--window-size=500,840",
                "--disable-features=msEdgeSidebarV2,Translate",
                "--disable-extensions",
                "--no-first-run",
                "--no-default-browser-check",
                "--disable-dev-tools",
            ],
            cwd=str(ROOT_DIR),
        )
        _apply_frameless_style_async()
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
