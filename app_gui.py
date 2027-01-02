#!/usr/bin/env python3
"""
Giao diện đồ họa trực quan cho "Công cụ kiếm tiền tiêu vặt".
Thiết kế đơn giản, tiếng Việt rõ ràng dành cho người dùng phổ thông.
"""

from __future__ import annotations

import datetime
import json
import os
import shutil
import sqlite3
import subprocess
import sys
import threading
import tkinter as tk
from pathlib import Path
from tkinter import messagebox, ttk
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

# Modern Windows 11 Dark Palette
BG_MAIN = "#12151c"
BG_CARD = "#1b202b"
BG_CARD_ALT = "#232a38"
BORDER = "#2d3648"
FG_TEXT = "#f3f6fc"
FG_MUTED = "#9aa6be"
ACCENT_BLUE = "#3b82f6"
ACCENT_GREEN = "#22c55e"
ACCENT_RED = "#ef4444"
ACCENT_AMBER = "#f59e0b"
ACCENT_PURPLE = "#8b5cf6"


def _no_window_flags() -> int:
    if sys.platform == "win32":
        return subprocess.CREATE_NO_WINDOW
    return 0


def read_daily_status() -> dict[str, Any]:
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
    if not STATUS_FILE.exists():
        return default
    try:
        raw = json.loads(STATUS_FILE.read_text(encoding="utf-8"))
        if isinstance(raw, dict):
            today = datetime.date.today().isoformat()
            if raw.get("date_key") != today:
                default["points"] = int(raw.get("points") or 0)
                return default
            default.update(raw)
    except Exception:
        pass
    return default


def is_autostart_enabled() -> bool:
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
        return cp.stdout.strip().lower() == "true"
    except Exception:
        return False


def set_autostart(enable: bool) -> tuple[bool, str]:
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
            return True, "Đã bật tự chạy sau khi mở máy 5 phút." if enable else "Đã tắt lịch tự chạy."
        return False, (cp.stderr or cp.stdout or "Không thể cập nhật lịch tự chạy.").strip()
    except Exception as exc:
        return False, str(exc)


def cleanup_caches_and_old_logs() -> tuple[int, int]:
    """Purge Edge cache folders (keeping login cookies) and trim session_logs > 60 days."""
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

    return freed_bytes, deleted_rows


class RewardsGuiApp:
    def __init__(self, root: tk.Tk) -> None:
        self.root = root
        self.root.title("Công cụ kiếm tiền tiêu vặt")
        self.root.geometry("760x720")
        self.root.minsize(700, 650)
        self.root.configure(bg=BG_MAIN)

        self.worker_proc: Optional[subprocess.Popen[str]] = None
        self.cfg = load_config(DATA_DIR)
        self.autostart_on = False

        self._setup_styles()
        self._build_ui()
        self._load_settings_into_ui()
        self._refresh_status()
        self._refresh_autostart_async()
        self._schedule_periodic_refresh()

        self.root.protocol("WM_DELETE_WINDOW", self._on_close)

    def _setup_styles(self) -> None:
        style = ttk.Style()
        try:
            style.theme_use("clam")
        except Exception:
            pass
        style.configure(
            "Green.Horizontal.TProgressbar",
            troughcolor=BG_CARD_ALT,
            background=ACCENT_GREEN,
            bordercolor=BG_CARD_ALT,
            lightcolor=ACCENT_GREEN,
            darkcolor=ACCENT_GREEN,
            thickness=12,
        )
        style.configure(
            "Blue.Horizontal.TProgressbar",
            troughcolor=BG_CARD_ALT,
            background=ACCENT_BLUE,
            bordercolor=BG_CARD_ALT,
            lightcolor=ACCENT_BLUE,
            darkcolor=ACCENT_BLUE,
            thickness=12,
        )

    def _build_ui(self) -> None:
        container = tk.Frame(self.root, bg=BG_MAIN, padx=18, pady=14)
        container.pack(fill=tk.BOTH, expand=True)

        # --- Header ---
        header = tk.Frame(container, bg=BG_MAIN)
        header.pack(fill=tk.X, pady=(0, 12))

        title_col = tk.Frame(header, bg=BG_MAIN)
        title_col.pack(side=tk.LEFT, fill=tk.X, expand=True)
        tk.Label(
            title_col,
            text="💰 Công cụ kiếm tiền tiêu vặt",
            font=("Segoe UI", 17, "bold"),
            fg=FG_TEXT,
            bg=BG_MAIN,
        ).pack(anchor="w")
        tk.Label(
            title_col,
            text="Tự động tìm kiếm & làm nhiệm vụ Microsoft Rewards — chỉ cần bấm nút",
            font=("Segoe UI", 9),
            fg=FG_MUTED,
            bg=BG_MAIN,
        ).pack(anchor="w", pady=(2, 0))

        self.points_badge = tk.Label(
            header,
            text="0 điểm",
            font=("Segoe UI", 13, "bold"),
            fg="#bbf7d0",
            bg="#143322",
            padx=14,
            pady=6,
        )
        self.points_badge.pack(side=tk.RIGHT, anchor="center")

        # --- Status & Progress Card ---
        card_prog = tk.Frame(container, bg=BG_CARD, highlightbackground=BORDER, highlightthickness=1, padx=16, pady=14)
        card_prog.pack(fill=tk.X, pady=(0, 12))

        top_status = tk.Frame(card_prog, bg=BG_CARD)
        top_status.pack(fill=tk.X, pady=(0, 10))

        self.status_label = tk.Label(
            top_status,
            text="● Sẵn sàng",
            font=("Segoe UI", 11, "bold"),
            fg=ACCENT_GREEN,
            bg=BG_CARD,
        )
        self.status_label.pack(side=tk.LEFT)

        self.app_badge = tk.Label(
            top_status,
            text="App Rewards: Chưa chạy",
            font=("Segoe UI", 9, "bold"),
            fg=FG_MUTED,
            bg=BG_CARD_ALT,
            padx=10,
            pady=3,
        )
        self.app_badge.pack(side=tk.RIGHT)

        # PC Progress
        pc_row = tk.Frame(card_prog, bg=BG_CARD)
        pc_row.pack(fill=tk.X, pady=(2, 4))
        tk.Label(pc_row, text="Tìm kiếm máy tính (PC)", font=("Segoe UI", 10), fg=FG_TEXT, bg=BG_CARD).pack(side=tk.LEFT)
        self.pc_text = tk.Label(pc_row, text="0 / 90 điểm", font=("Segoe UI", 10, "bold"), fg=ACCENT_BLUE, bg=BG_CARD)
        self.pc_text.pack(side=tk.RIGHT)
        self.pc_bar = ttk.Progressbar(card_prog, style="Blue.Horizontal.TProgressbar", maximum=90, value=0)
        self.pc_bar.pack(fill=tk.X, pady=(0, 10))

        # Mobile Progress
        mob_row = tk.Frame(card_prog, bg=BG_CARD)
        mob_row.pack(fill=tk.X, pady=(2, 4))
        tk.Label(mob_row, text="Tìm kiếm điện thoại (Mobile)", font=("Segoe UI", 10), fg=FG_TEXT, bg=BG_CARD).pack(side=tk.LEFT)
        self.mob_text = tk.Label(mob_row, text="0 / 60 điểm", font=("Segoe UI", 10, "bold"), fg=ACCENT_GREEN, bg=BG_CARD)
        self.mob_text.pack(side=tk.RIGHT)
        self.mob_bar = ttk.Progressbar(card_prog, style="Green.Horizontal.TProgressbar", maximum=60, value=0)
        self.mob_bar.pack(fill=tk.X)

        # --- Big Action Buttons ---
        btn_frame = tk.Frame(container, bg=BG_MAIN)
        btn_frame.pack(fill=tk.X, pady=(0, 12))

        self.btn_start = tk.Button(
            btn_frame,
            text="▶  Bắt đầu kiếm điểm ngay",
            font=("Segoe UI", 11, "bold"),
            fg="white",
            bg=ACCENT_GREEN,
            activebackground="#16a34a",
            activeforeground="white",
            relief=tk.FLAT,
            cursor="hand2",
            padx=16,
            pady=10,
            command=self._on_start,
        )
        self.btn_start.pack(side=tk.LEFT, fill=tk.X, expand=True, padx=(0, 8))

        self.btn_stop = tk.Button(
            btn_frame,
            text="■  Dừng lại",
            font=("Segoe UI", 11, "bold"),
            fg="white",
            bg="#374151",
            activebackground=ACCENT_RED,
            activeforeground="white",
            relief=tk.FLAT,
            cursor="hand2",
            padx=16,
            pady=10,
            state=tk.DISABLED,
            command=self._on_stop,
        )
        self.btn_stop.pack(side=tk.LEFT, padx=(0, 8))

        self.btn_login = tk.Button(
            btn_frame,
            text="🔑  Đăng nhập tài khoản",
            font=("Segoe UI", 10, "bold"),
            fg="white",
            bg=ACCENT_BLUE,
            activebackground="#2563eb",
            activeforeground="white",
            relief=tk.FLAT,
            cursor="hand2",
            padx=14,
            pady=10,
            command=self._on_login,
        )
        self.btn_login.pack(side=tk.LEFT)

        # --- Quick Settings Card ---
        card_cfg = tk.Frame(container, bg=BG_CARD, highlightbackground=BORDER, highlightthickness=1, padx=16, pady=12)
        card_cfg.pack(fill=tk.X, pady=(0, 12))

        tk.Label(
            card_cfg,
            text="Cài đặt nhanh (tự lưu ngay khi bạn chọn)",
            font=("Segoe UI", 10, "bold"),
            fg=FG_TEXT,
            bg=BG_CARD,
        ).pack(anchor="w", pady=(0, 8))

        grid = tk.Frame(card_cfg, bg=BG_CARD)
        grid.pack(fill=tk.X)

        self.var_pc = tk.BooleanVar(value=True)
        self.var_mob = tk.BooleanVar(value=True)
        self.var_app = tk.BooleanVar(value=True)
        self.var_edge = tk.BooleanVar(value=False)
        self.var_debug = tk.BooleanVar(value=False)
        self.var_cooldown = tk.StringVar(value="3")

        chk_opts = dict(
            bg=BG_CARD,
            fg=FG_TEXT,
            selectcolor=BG_CARD_ALT,
            activebackground=BG_CARD,
            activeforeground=FG_TEXT,
            font=("Segoe UI", 9),
            cursor="hand2",
        )

        tk.Checkbutton(grid, text="Tìm kiếm PC (90 điểm)", variable=self.var_pc, command=self._save_ui_settings, **chk_opts).grid(row=0, column=0, sticky="w", padx=(0, 20), pady=2)
        tk.Checkbutton(grid, text="Tìm kiếm Mobile (60 điểm)", variable=self.var_mob, command=self._save_ui_settings, **chk_opts).grid(row=0, column=1, sticky="w", padx=(0, 20), pady=2)
        tk.Checkbutton(grid, text="Hiện trình duyệt khi chạy", variable=self.var_debug, **chk_opts).grid(row=0, column=2, sticky="w", pady=2)

        tk.Checkbutton(grid, text="App MS Rewards (tự bỏ qua nếu chưa cài)", variable=self.var_app, command=self._save_ui_settings, **chk_opts).grid(row=1, column=0, sticky="w", padx=(0, 20), pady=2)
        tk.Checkbutton(grid, text="Duyệt Edge 30 phút (nếu tài khoản có)", variable=self.var_edge, command=self._save_ui_settings, **chk_opts).grid(row=1, column=1, sticky="w", padx=(0, 20), pady=2)

        cd_box = tk.Frame(grid, bg=BG_CARD)
        cd_box.grid(row=1, column=2, sticky="w", pady=2)
        tk.Label(cd_box, text="Nghỉ Cooldown (phút):", font=("Segoe UI", 9), fg=FG_MUTED, bg=BG_CARD).pack(side=tk.LEFT)
        tk.Spinbox(
            cd_box,
            from_=1,
            to=20,
            width=4,
            textvariable=self.var_cooldown,
            bg=BG_CARD_ALT,
            fg=FG_TEXT,
            buttonbackground=BG_CARD_ALT,
            relief=tk.FLAT,
            font=("Segoe UI", 9, "bold"),
        ).pack(side=tk.LEFT, padx=(6, 0))

        # --- Secondary Utility Row ---
        util_row = tk.Frame(container, bg=BG_MAIN)
        util_row.pack(fill=tk.X, pady=(0, 12))

        self.btn_autostart = tk.Button(
            util_row,
            text="⏰  Tự chạy khi mở máy (sau 5 phút): Đang kiểm tra...",
            font=("Segoe UI", 9, "bold"),
            fg=FG_TEXT,
            bg=BG_CARD,
            activebackground=BG_CARD_ALT,
            activeforeground=FG_TEXT,
            relief=tk.FLAT,
            cursor="hand2",
            padx=12,
            pady=8,
            command=self._on_toggle_autostart,
        )
        self.btn_autostart.pack(side=tk.LEFT, fill=tk.X, expand=True, padx=(0, 8))

        self.btn_clean = tk.Button(
            util_row,
            text="🧹  Dọn rác & nhẹ máy",
            font=("Segoe UI", 9, "bold"),
            fg=FG_TEXT,
            bg=BG_CARD,
            activebackground=BG_CARD_ALT,
            activeforeground=FG_TEXT,
            relief=tk.FLAT,
            cursor="hand2",
            padx=12,
            pady=8,
            command=self._on_cleanup,
        )
        self.btn_clean.pack(side=tk.LEFT)

        # --- Live Log Box ---
        log_card = tk.Frame(container, bg=BG_CARD, highlightbackground=BORDER, highlightthickness=1, padx=12, pady=10)
        log_card.pack(fill=tk.BOTH, expand=True)

        tk.Label(
            log_card,
            text="Nhật ký hoạt động",
            font=("Segoe UI", 9, "bold"),
            fg=FG_MUTED,
            bg=BG_CARD,
        ).pack(anchor="w", pady=(0, 6))

        log_inner = tk.Frame(log_card, bg=BG_CARD)
        log_inner.pack(fill=tk.BOTH, expand=True)

        self.log_text = tk.Text(
            log_inner,
            bg="#0e1117",
            fg="#d1d5db",
            font=("Consolas", 9),
            relief=tk.FLAT,
            wrap=tk.WORD,
            state=tk.DISABLED,
            padx=8,
            pady=6,
        )
        scroll = ttk.Scrollbar(log_inner, command=self.log_text.yview)
        self.log_text.configure(yscrollcommand=scroll.set)
        self.log_text.pack(side=tk.LEFT, fill=tk.BOTH, expand=True)
        scroll.pack(side=tk.RIGHT, fill=tk.Y)

        self._append_log("Chào mừng bạn đến với Công cụ kiếm tiền tiêu vặt!")
        if not PROFILES_DEFAULT_DIR.exists():
            self._append_log("⚠️ Chưa thấy hồ sơ đăng nhập. Hãy bấm nút 'Đăng nhập tài khoản' trước khi chạy.")

    def _load_settings_into_ui(self) -> None:
        self.var_pc.set(bool(self.cfg.get("enable_pc_search", True)))
        self.var_mob.set(bool(self.cfg.get("enable_mobile_search", True)))
        self.var_app.set(bool(self.cfg.get("enable_rewards_app", True)))
        self.var_edge.set(bool(self.cfg.get("enable_edge_browsing", False)))

    def _save_ui_settings(self) -> None:
        self.cfg["enable_pc_search"] = bool(self.var_pc.get())
        self.cfg["enable_mobile_search"] = bool(self.var_mob.get())
        self.cfg["enable_rewards_app"] = bool(self.var_app.get())
        self.cfg["enable_edge_browsing"] = bool(self.var_edge.get())
        try:
            save_config(self.cfg, DATA_DIR)
            self._append_log("Đã lưu cài đặt mới vào data/config.json.")
        except Exception as exc:
            self._append_log(f"Lỗi lưu cài đặt: {exc}")

    def _append_log(self, msg: str) -> None:
        stamp = datetime.datetime.now().strftime("%H:%M:%S")
        line = f"[{stamp}] {msg}\n"

        def _do() -> None:
            self.log_text.configure(state=tk.NORMAL)
            self.log_text.insert(tk.END, line)
            self.log_text.see(tk.END)
            self.log_text.configure(state=tk.DISABLED)

        self.root.after(0, _do)

    def _refresh_status(self) -> None:
        st = read_daily_status()
        pts = int(st.get("points") or 0)
        pc_cur = int(st.get("pc_cur") or 0)
        pc_max = max(1, int(st.get("pc_max") or 90))
        mob_cur = int(st.get("mobile_cur") or 0)
        mob_max = max(1, int(st.get("mobile_max") or 60))
        app_done = bool(st.get("rewards_app_done"))

        self.points_badge.configure(text=f"{pts:,} điểm")
        self.pc_bar.configure(maximum=pc_max, value=min(pc_cur, pc_max))
        self.mob_bar.configure(maximum=mob_max, value=min(mob_cur, mob_max))
        self.pc_text.configure(text=f"{pc_cur} / {pc_max} điểm" + (" ✓" if pc_cur >= pc_max else ""))
        self.mob_text.configure(text=f"{mob_cur} / {mob_max} điểm" + (" ✓" if mob_cur >= mob_max else ""))

        if app_done:
            self.app_badge.configure(text="App Rewards: Đã xong ✓", fg="#bbf7d0", bg="#143322")
        else:
            self.app_badge.configure(text="App Rewards: Chưa chạy", fg=FG_MUTED, bg=BG_CARD_ALT)

        running = self.worker_proc is not None and self.worker_proc.poll() is None
        if running:
            self.status_label.configure(text="● Đang chạy kiếm điểm...", fg=ACCENT_AMBER)
        elif pc_cur >= pc_max and mob_cur >= mob_max:
            self.status_label.configure(text="● Đã đạt MAX điểm tìm kiếm hôm nay ✓", fg=ACCENT_GREEN)
        else:
            self.status_label.configure(text="● Sẵn sàng", fg=ACCENT_GREEN)

    def _schedule_periodic_refresh(self) -> None:
        self._refresh_status()
        self.root.after(4000, self._schedule_periodic_refresh)

    def _refresh_autostart_async(self) -> None:
        def _worker() -> None:
            enabled = is_autostart_enabled()
            self.autostart_on = enabled
            self.root.after(0, self._update_autostart_button)

        threading.Thread(target=_worker, daemon=True).start()

    def _update_autostart_button(self) -> None:
        if self.autostart_on:
            self.btn_autostart.configure(
                text="⏰  Tự chạy khi mở máy (sau 5 phút): ĐANG BẬT ✓",
                fg="#bbf7d0",
                bg="#143322",
            )
        else:
            self.btn_autostart.configure(
                text="⏰  Tự chạy khi mở máy (sau 5 phút): ĐANG TẮT (Bấm để bật)",
                fg=FG_TEXT,
                bg=BG_CARD,
            )

    def _on_toggle_autostart(self) -> None:
        target = not self.autostart_on
        self.btn_autostart.configure(state=tk.DISABLED)

        def _worker() -> None:
            ok, msg = set_autostart(target)
            if ok:
                self.autostart_on = target
            self._append_log(msg)
            self.root.after(0, lambda: (self.btn_autostart.configure(state=tk.NORMAL), self._update_autostart_button()))

        threading.Thread(target=_worker, daemon=True).start()

    def _on_start(self) -> None:
        if self.worker_proc is not None and self.worker_proc.poll() is None:
            return

        self._save_ui_settings()
        try:
            cd_min = max(1, min(30, int(self.var_cooldown.get())))
        except ValueError:
            cd_min = 3
            self.var_cooldown.set("3")

        cmd = [
            "powershell.exe",
            "-NoProfile",
            "-ExecutionPolicy",
            "Bypass",
            "-File",
            str(RUN_UNTIL_MAX_PS1),
            "-CooldownMinutes",
            str(cd_min),
        ]
        if self.var_debug.get():
            cmd.append("-DebugMode")

        self._append_log(f"Bắt đầu chạy kiếm điểm (Cooldown={cd_min} phút)...")
        self.btn_start.configure(state=tk.DISABLED, bg="#374151")
        self.btn_stop.configure(state=tk.NORMAL, bg=ACCENT_RED)

        def _runner() -> None:
            try:
                self.worker_proc = subprocess.Popen(
                    cmd,
                    cwd=str(ROOT_DIR),
                    stdout=subprocess.PIPE,
                    stderr=subprocess.STDOUT,
                    text=True,
                    encoding="utf-8",
                    errors="replace",
                    creationflags=_no_window_flags(),
                )
                assert self.worker_proc.stdout is not None
                for raw_line in self.worker_proc.stdout:
                    clean = raw_line.strip()
                    if clean:
                        self._append_log(clean)
                rc = self.worker_proc.wait()
                self._append_log(f"Hoàn tất phiên chạy (mã thoát: {rc}).")
            except Exception as exc:
                self._append_log(f"Lỗi khi chạy công cụ: {exc}")
            finally:
                self.worker_proc = None
                self.root.after(0, self._on_worker_finished)

        threading.Thread(target=_runner, daemon=True).start()

    def _on_worker_finished(self) -> None:
        self.btn_start.configure(state=tk.NORMAL, bg=ACCENT_GREEN)
        self.btn_stop.configure(state=tk.DISABLED, bg="#374151")
        self._refresh_status()

    def _on_stop(self) -> None:
        if self.worker_proc is not None and self.worker_proc.poll() is None:
            self._append_log("Đang dừng công cụ theo yêu cầu...")
            try:
                subprocess.run(
                    ["taskkill", "/PID", str(self.worker_proc.pid), "/T", "/F"],
                    capture_output=True,
                    creationflags=_no_window_flags(),
                )
            except Exception:
                self.worker_proc.terminate()

    def _on_login(self) -> None:
        self._append_log("Đang mở cửa sổ đăng nhập Microsoft Rewards (Desktop + Mobile)...")
        py_exe = ROOT_DIR / ".venv" / "Scripts" / "python.exe"
        if not py_exe.exists():
            py_exe = Path(sys.executable)
        subprocess.Popen(
            ["cmd.exe", "/c", "start", "Dang nhap Microsoft Rewards", str(py_exe), str(SETUP_LOGIN_PY), "--both"],
            cwd=str(ROOT_DIR),
        )

    def _on_cleanup(self) -> None:
        self.btn_clean.configure(state=tk.DISABLED)
        self._append_log("Đang dọn cache trình duyệt & nhật ký cũ (> 60 ngày)...")

        def _worker() -> None:
            freed, rows = cleanup_caches_and_old_logs()
            mb = freed / (1024 * 1024)
            self._append_log(f"Dọn dẹp xong: giải phóng {mb:.1f} MB cache, xóa {rows} dòng log cũ (giữ nguyên đăng nhập).")
            self.root.after(0, lambda: self.btn_clean.configure(state=tk.NORMAL))

        threading.Thread(target=_worker, daemon=True).start()

    def _on_close(self) -> None:
        if self.worker_proc is not None and self.worker_proc.poll() is None:
            if not messagebox.askyesno(
                "Đang chạy kiếm điểm",
                "Công cụ đang chạy kiếm điểm. Bạn có chắc muốn dừng và đóng cửa sổ không?",
            ):
                return
            self._on_stop()
        self.root.destroy()


def main() -> None:
    root = tk.Tk()
    RewardsGuiApp(root)
    root.mainloop()


if __name__ == "__main__":
    main()
