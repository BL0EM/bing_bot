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
    _gdi32 = ctypes.windll.gdi32
    _dwmapi = ctypes.windll.dwmapi
    _SWP_NOSIZE = 0x0001
    _SWP_NOZORDER = 0x0004
    _SWP_NOACTIVATE = 0x0010
    _SW_HIDE = 0
    _SW_SHOWNA = 8
    _SW_MINIMIZE = 6
    _SW_SHOWMINIMIZED = 2
    _SW_MAXIMIZE = 3
    _SW_RESTORE = 9
    _WM_CLOSE = 0x0010
    _WS_POPUP = 0x80000000
    _WS_EX_LAYERED = 0x00080000
    _WS_EX_TRANSPARENT = 0x00000020
    _WS_EX_TOPMOST = 0x00000008
    _WS_EX_TOOLWINDOW = 0x00000080
    _WS_EX_NOACTIVATE = 0x08000000
    _LWA_COLORKEY = 0x00000001
    _LWA_ALPHA = 0x00000002
    _SRCCOPY = 0x00CC0020
    _HALFTONE = 4
    _PW_RENDERFULLCONTENT = 0x00000002
    _DWMWA_TRANSITIONS_FORCEDISABLED = 3
    _DWMWA_USE_IMMERSIVE_DARK_MODE = 20
    _DWMWA_WINDOW_CORNER_PREFERENCE = 33
    _DWMWA_BORDER_COLOR = 34
    _DWMWA_CAPTION_COLOR = 35
    _DWMWA_TEXT_COLOR = 36
    _DWMWCP_ROUND = 2

    class _WINDOWPLACEMENT(ctypes.Structure):
        _fields_ = [
            ("length", wintypes.UINT),
            ("flags", wintypes.UINT),
            ("showCmd", wintypes.UINT),
            ("ptMinPosition", wintypes.POINT),
            ("ptMaxPosition", wintypes.POINT),
            ("rcNormalPosition", wintypes.RECT),
        ]


def _find_ui_hwnd() -> int:
    global _UI_HWND
    if sys.platform != "win32":
        return 0
    if _UI_HWND and _user32.IsWindow(_UI_HWND):
        return _UI_HWND
    found = [0]

    _UI_TITLE_MARKERS = (
        "Công cụ kiếm tiền tiêu vặt",
        "Pocket Money Rewards",
        "Rewards-Werkzeug",
        "เครื่องมือสะสมแต้ม Rewards",
        "お小遣いリワードツール",
        "용돈 리워드 도구",
        "零花钱积分工具",
        "Outil Récompenses",
        "Herramienta de Recompensas",
        "रिवॉर्ड्स टूल",
        "أداة مكافآت Bing",
        "Ferramenta de Recompensas",
        "Инструмент Rewards",
        "Alat Rewards",
        "Strumento Rewards",
    )

    @ctypes.WINFUNCTYPE(wintypes.BOOL, wintypes.HWND, wintypes.LPARAM)
    def _enum_cb(hwnd: int, _lp: int) -> bool:
        if not _user32.IsWindowVisible(hwnd):
            return True
        buf = ctypes.create_unicode_buffer(256)
        _user32.GetWindowTextW(hwnd, buf, 256)
        title = buf.value
        if any(m in title for m in _UI_TITLE_MARKERS):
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


def _set_dwm_int(hwnd: int, attr: int, val: int) -> None:
    try:
        cval = ctypes.c_uint32(val)
        _dwmapi.DwmSetWindowAttribute(hwnd, attr, ctypes.byref(cval), ctypes.sizeof(cval))
    except Exception:
        pass


def _set_window_app_identity(hwnd: int) -> None:
    """Set Windows taskbar Jump List identity (AppUserModelID, display name, icon, relaunch command)
    so right-clicking the taskbar button shows the app's name & icon instead of Microsoft Edge."""
    if sys.platform != "win32" or not hwnd:
        return

    class _GUID(ctypes.Structure):
        _fields_ = [
            ("Data1", wintypes.DWORD),
            ("Data2", wintypes.WORD),
            ("Data3", wintypes.WORD),
            ("Data4", ctypes.c_ubyte * 8),
        ]

    class _PROPERTYKEY(ctypes.Structure):
        _fields_ = [("fmtid", _GUID), ("pid", wintypes.DWORD)]

    class _PROPVARIANT(ctypes.Structure):
        _fields_ = [
            ("vt", wintypes.WORD),
            ("wReserved1", wintypes.WORD),
            ("wReserved2", wintypes.WORD),
            ("wReserved3", wintypes.WORD),
            ("pwszVal", wintypes.LPWSTR),
            ("_pad", ctypes.c_void_p),
        ]

    def _make_pkey(pid: int) -> _PROPERTYKEY:
        # PKEY_AppUserModel_* FMTID: {9F4C2855-9F79-4B39-A8D0-E1D42DE1D5F3}
        g = _GUID(0x9F4C2855, 0x9F79, 0x4B39, (ctypes.c_ubyte * 8)(0xA8, 0xD0, 0xE1, 0xD4, 0x2D, 0xE1, 0xD5, 0xF3))
        return _PROPERTYKEY(g, pid)

    try:
        iid_ps = _GUID(0x886D8EEB, 0x8CF2, 0x4446, (ctypes.c_ubyte * 8)(0x8D, 0x02, 0xCD, 0xBA, 0x1D, 0xBD, 0xCF, 0x99))
        shell32 = ctypes.windll.shell32
        shell32.SHGetPropertyStoreForWindow.argtypes = [wintypes.HWND, ctypes.POINTER(_GUID), ctypes.POINTER(ctypes.c_void_p)]
        shell32.SHGetPropertyStoreForWindow.restype = ctypes.c_long

        pstore = ctypes.c_void_p()
        hr = shell32.SHGetPropertyStoreForWindow(hwnd, ctypes.byref(iid_ps), ctypes.byref(pstore))
        if hr != 0 or not pstore.value:
            return

        vtable = ctypes.cast(pstore, ctypes.POINTER(ctypes.POINTER(ctypes.c_void_p))).contents
        # IPropertyStore: 0=QI, 1=AddRef, 2=Release, 3=GetCount, 4=GetAt, 5=GetValue, 6=SetValue, 7=Commit
        set_value_fn = ctypes.WINFUNCTYPE(ctypes.c_long, ctypes.c_void_p, ctypes.POINTER(_PROPERTYKEY), ctypes.POINTER(_PROPVARIANT))(vtable[6])
        commit_fn = ctypes.WINFUNCTYPE(ctypes.c_long, ctypes.c_void_p)(vtable[7])
        release_fn = ctypes.WINFUNCTYPE(wintypes.ULONG, ctypes.c_void_p)(vtable[2])

        def _set_str(pid: int, text: str) -> None:
            pk = _make_pkey(pid)
            pv = _PROPVARIANT()
            pv.vt = 31  # VT_LPWSTR
            pv.pwszVal = text
            set_value_fn(pstore, ctypes.byref(pk), ctypes.byref(pv))

        pyw = ROOT_DIR / ".venv" / "Scripts" / "pythonw.exe"
        py_cmd = str(pyw) if pyw.exists() else sys.executable
        _set_str(5, "BingRewards.TienTieuVat.App")                           # PKEY_AppUserModel_ID
        _set_str(4, "Công cụ kiếm tiền tiêu vặt")                            # PKEY_AppUserModel_RelaunchDisplayNameResource
        _set_str(2, f'"{py_cmd}" "{ROOT_DIR / "app_web_server.py"}"')        # PKEY_AppUserModel_RelaunchCommand
        if APP_ICON_ICO.exists():
            _set_str(3, str(APP_ICON_ICO))                                   # PKEY_AppUserModel_RelaunchIconResource
        commit_fn(pstore)
        release_fn(pstore)
    except Exception:
        pass


def _query_taskbar_icon_center_x() -> int:
    """Locate the real taskbar button center X via UIAutomation (falls back to 63.9% of screen width)."""
    screen_w = _user32.GetSystemMetrics(0)
    fallback = round(screen_w * 0.639)
    try:
        ps = (
            'Add-Type -AssemblyName UIAutomationClient; '
            '$r=[System.Windows.Automation.AutomationElement]::RootElement; '
            '$tb=$r.FindFirst([System.Windows.Automation.TreeScope]::Children, '
            '(New-Object System.Windows.Automation.PropertyCondition([System.Windows.Automation.AutomationElement]::ClassNameProperty,"Shell_TrayWnd"))); '
            'if($tb){ '
            '$bs=$tb.FindAll([System.Windows.Automation.TreeScope]::Descendants, '
            '(New-Object System.Windows.Automation.PropertyCondition([System.Windows.Automation.AutomationElement]::ControlTypeProperty,[System.Windows.Automation.ControlType]::Button))); '
            'foreach($b in $bs){ $n=$b.Current.Name; '
            'if($n -like "*Công cụ*" -or $n -like "*Pocket Money*" -or $n -like "*Rewards*" -or $n -like "*kiếm tiền*" -or $n -like "*Microsoft Edge - *running*"){ '
            '$rc=$b.Current.BoundingRectangle; [math]::Round($rc.Left+$rc.Width/2); break } } }'
        )
        out = subprocess.check_output(
            ["powershell", "-NoProfile", "-Command", ps],
            creationflags=_no_window_flags(),
            timeout=3,
        ).decode("utf-8", errors="ignore").strip().splitlines()
        if out:
            val = int(out[-1].strip())
            if 50 < val < screen_w - 50:
                return val
    except Exception:
        pass
    return fallback


def _get_saved_ui_lang() -> str:
    f = DATA_DIR / "ui_lang.txt"
    if f.exists():
        val = f.read_text(encoding="utf-8").strip()
        if val:
            return val
    return "en"


def _apply_edge_translate_prefs(lang_code: str) -> None:
    """Configure Edge UI profile Preferences so built-in auto-translate translates the app to lang_code."""
    DATA_DIR.mkdir(parents=True, exist_ok=True)
    (DATA_DIR / "ui_lang.txt").write_text(lang_code, encoding="utf-8")
    prefs_path = UI_PROFILE_DIR / "Default" / "Preferences"
    prefs_path.parent.mkdir(parents=True, exist_ok=True)
    try:
        prefs = json.loads(prefs_path.read_text(encoding="utf-8")) if prefs_path.exists() else {}
    except Exception:
        prefs = {}
    prefs["translate"] = {"enabled": True}
    prefs["translate_site_blocklist"] = []
    prefs["translate_site_blacklist_with_time"] = {}
    prefs["translate_last_denied_time_for_language"] = {}
    prefs["translate_recent_target"] = lang_code
    allow = prefs.get("translate_allowlists")
    if not isinstance(allow, dict):
        allow = {}
    if lang_code == "vi":
        allow.pop("vi", None)
    else:
        allow["vi"] = lang_code
    prefs["translate_allowlists"] = allow
    try:
        prefs_path.write_text(json.dumps(prefs, ensure_ascii=False), encoding="utf-8")
    except Exception:
        pass


def _apply_frameless_style_async() -> None:
    """Apply matching cartoon pastel Windows 11 DWM chrome, taskbar app identity, and cache taskbar icon X."""
    if sys.platform != "win32":
        return

    def _worker() -> None:
        for _ in range(80):
            hwnd = _find_ui_hwnd()
            if hwnd:
                _set_dwm_int(hwnd, _DWMWA_USE_IMMERSIVE_DARK_MODE, 0)
                _set_dwm_int(hwnd, _DWMWA_WINDOW_CORNER_PREFERENCE, _DWMWCP_ROUND)
                _set_dwm_int(hwnd, _DWMWA_CAPTION_COLOR, 0x00FFF6DF)  # BGR #DFF6FF
                _set_dwm_int(hwnd, _DWMWA_TEXT_COLOR, 0x00422D2B)     # BGR #2B2D42
                _set_dwm_int(hwnd, _DWMWA_BORDER_COLOR, 0x00422D2B)   # BGR #2B2D42
                _set_window_app_identity(hwnd)
                time.sleep(0.5)
                STATE._taskbar_cx = _query_taskbar_icon_center_x()
                return
            time.sleep(0.15)

    threading.Thread(target=_worker, daemon=True).start()


def _play_genie_minimize(hwnd: int) -> None:
    """True macOS Genie funnel warp rendered on a layered overlay window using GDI StretchBlt strips.
    Uses explicit 64-bit ctypes signatures, disables DWM's conflicting minimize transition while
    minimizing the real window so no ghost window appears behind the funnel, and warps smoothly
    down into the taskbar."""
    import math

    # Explicit 64-bit-safe ctypes signatures
    _user32.GetDC.argtypes = [wintypes.HWND]
    _user32.GetDC.restype = wintypes.HDC
    _user32.ReleaseDC.argtypes = [wintypes.HWND, wintypes.HDC]
    _user32.CreateWindowExW.argtypes = [
        wintypes.DWORD, wintypes.LPCWSTR, wintypes.LPCWSTR, wintypes.DWORD,
        ctypes.c_int, ctypes.c_int, ctypes.c_int, ctypes.c_int,
        wintypes.HWND, wintypes.HMENU, wintypes.HINSTANCE, wintypes.LPVOID,
    ]
    _user32.CreateWindowExW.restype = wintypes.HWND
    _user32.DestroyWindow.argtypes = [wintypes.HWND]
    _user32.ShowWindow.argtypes = [wintypes.HWND, ctypes.c_int]
    _user32.UpdateWindow.argtypes = [wintypes.HWND]
    _user32.SetLayeredWindowAttributes.argtypes = [wintypes.HWND, wintypes.COLORREF, wintypes.BYTE, wintypes.DWORD]
    _user32.PrintWindow.argtypes = [wintypes.HWND, wintypes.HDC, wintypes.UINT]
    _user32.FillRect.argtypes = [wintypes.HDC, ctypes.POINTER(wintypes.RECT), wintypes.HBRUSH]

    _gdi32.CreateCompatibleDC.argtypes = [wintypes.HDC]
    _gdi32.CreateCompatibleDC.restype = wintypes.HDC
    _gdi32.CreateCompatibleBitmap.argtypes = [wintypes.HDC, ctypes.c_int, ctypes.c_int]
    _gdi32.CreateCompatibleBitmap.restype = wintypes.HBITMAP
    _gdi32.SelectObject.argtypes = [wintypes.HDC, wintypes.HGDIOBJ]
    _gdi32.SelectObject.restype = wintypes.HGDIOBJ
    _gdi32.DeleteObject.argtypes = [wintypes.HGDIOBJ]
    _gdi32.DeleteDC.argtypes = [wintypes.HDC]
    _gdi32.CreateSolidBrush.argtypes = [wintypes.COLORREF]
    _gdi32.CreateSolidBrush.restype = wintypes.HBRUSH
    _gdi32.SetStretchBltMode.argtypes = [wintypes.HDC, ctypes.c_int]
    _gdi32.SetBrushOrgEx.argtypes = [wintypes.HDC, ctypes.c_int, ctypes.c_int, ctypes.c_void_p]
    _gdi32.StretchBlt.argtypes = [
        wintypes.HDC, ctypes.c_int, ctypes.c_int, ctypes.c_int, ctypes.c_int,
        wintypes.HDC, ctypes.c_int, ctypes.c_int, ctypes.c_int, ctypes.c_int,
        wintypes.DWORD,
    ]
    _gdi32.BitBlt.argtypes = [
        wintypes.HDC, ctypes.c_int, ctypes.c_int, ctypes.c_int, ctypes.c_int,
        wintypes.HDC, ctypes.c_int, ctypes.c_int, wintypes.DWORD,
    ]

    orig_rect = wintypes.RECT()
    if not _user32.GetWindowRect(hwnd, ctypes.byref(orig_rect)):
        _user32.ShowWindow(hwnd, _SW_MINIMIZE)
        return
    ol, ot, or_, ob = orig_rect.left, orig_rect.top, orig_rect.right, orig_rect.bottom
    w = or_ - ol
    h = ob - ot
    if w < 80 or h < 80:
        _user32.ShowWindow(hwnd, _SW_MINIMIZE)
        return

    screen_w = _user32.GetSystemMetrics(0)
    screen_h = _user32.GetSystemMetrics(1)

    # Target point on taskbar: aim diagonally right into the exact cached taskbar icon center X
    dock_w = max(44, round(w * 0.08))
    cached_cx = getattr(STATE, "_taskbar_cx", 0)
    if not cached_cx:
        cached_cx = round(screen_w * 0.639)
    dock_cx = max(dock_w, min(screen_w - dock_w, cached_cx))
    # Stop right at the top of the taskbar if visible
    tb = _user32.FindWindowW("Shell_TrayWnd", None)
    dock_y = screen_h - 4
    if tb:
        tbr = wintypes.RECT()
        if _user32.GetWindowRect(tb, ctypes.byref(tbr)) and tbr.top > 100:
            dock_y = tbr.top + 8

    # Overlay covers the full diagonal sweep bounding box from window to taskbar icon
    ov_l = max(0, min(ol, round(dock_cx - dock_w)))
    ov_t = max(0, ot)
    ov_r = min(screen_w, max(or_, round(dock_cx + dock_w)))
    ov_b = min(screen_h, dock_y + 4)
    ov_w = max(1, ov_r - ov_l)
    ov_h = max(1, ov_b - ov_t)

    src_dc = None
    src_bmp = None
    src_old = None
    back_dc = None
    back_bmp = None
    back_old = None
    ov_hwnd = None
    key_brush = None
    screen_dc = None
    disabled_dwm = False

    try:
        screen_dc = _user32.GetDC(None)
        src_dc = _gdi32.CreateCompatibleDC(screen_dc)
        src_bmp = _gdi32.CreateCompatibleBitmap(screen_dc, w, h)
        src_old = _gdi32.SelectObject(src_dc, src_bmp)

        # Capture crisp Chromium/Edge window image (PW_RENDERFULLCONTENT)
        if not _user32.PrintWindow(hwnd, src_dc, _PW_RENDERFULLCONTENT):
            _user32.ShowWindow(hwnd, _SW_MINIMIZE)
            return

        back_dc = _gdi32.CreateCompatibleDC(screen_dc)
        back_bmp = _gdi32.CreateCompatibleBitmap(screen_dc, ov_w, ov_h)
        back_old = _gdi32.SelectObject(back_dc, back_bmp)
        _gdi32.SetStretchBltMode(back_dc, _HALFTONE)
        _gdi32.SetBrushOrgEx(back_dc, 0, 0, None)

        # Magic magenta colorkey (0x00FF00FF in COLORREF BGR) for crisp transparent curved edges
        colorkey = 0x00FF00FF
        key_brush = _gdi32.CreateSolidBrush(colorkey)
        fill_rc = wintypes.RECT(0, 0, ov_w, ov_h)

        # Create borderless transparent click-through layered overlay window EXACTLY over the app window
        ov_hwnd = _user32.CreateWindowExW(
            _WS_EX_LAYERED | _WS_EX_TRANSPARENT | _WS_EX_TOPMOST | _WS_EX_TOOLWINDOW | _WS_EX_NOACTIVATE,
            "STATIC",
            "",
            _WS_POPUP,
            ov_l,
            ov_t,
            ov_w,
            ov_h,
            None,
            None,
            None,
            None,
        )
        if not ov_hwnd:
            _user32.ShowWindow(hwnd, _SW_MINIMIZE)
            return

        _user32.SetLayeredWindowAttributes(ov_hwnd, colorkey, 255, _LWA_COLORKEY | _LWA_ALPHA)

        rel_l = float(ol - ov_l)
        rel_r = float(or_ - ov_l)
        rel_t = float(ot - ov_t)
        rel_dock_l = float(dock_cx - dock_w * 0.5 - ov_l)
        rel_dock_r = float(dock_cx + dock_w * 0.5 - ov_l)
        rel_dock_y = float(dock_y - ov_t)
        strip_h = 2

        def _smootherstep(x: float) -> float:
            if x <= 0.0:
                return 0.0
            if x >= 1.0:
                return 1.0
            return x * x * x * (x * (x * 6.0 - 15.0) + 10.0)

        def _render_frame(progress: float) -> None:
            _user32.FillRect(back_dc, ctypes.byref(fill_rc), key_brush)

            p = max(0.0, min(1.0, progress))
            slide_p = max(0.0, (p - 0.14) / 0.86)
            slide_e = _smootherstep(slide_p)

            top_y = rel_t + (rel_dock_y - rel_t) * slide_e
            bot_p = min(1.0, p / 0.50)
            bot_e = 1.0 - (1.0 - bot_p) ** 3
            bot_y = (rel_t + h) + (rel_dock_y - (rel_t + h)) * bot_e

            cur_span_y = bot_y - top_y
            if cur_span_y < 2.0:
                return

            pinch_p = min(1.0, p / 0.66)
            pinch_global = 0.5 - 0.5 * math.cos(pinch_p * math.pi)

            sy = 0
            while sy < h:
                sh = strip_h if sy + strip_h <= h else h - sy
                t0 = sy / h
                t1 = (sy + sh) / h

                dy0 = top_y + cur_span_y * t0
                dy1 = top_y + cur_span_y * t1
                dh = max(1, round(dy1) - round(dy0))
                if dy0 >= ov_h:
                    break

                s_curve = 0.5 - 0.5 * math.cos(t0 * math.pi)
                row_pinch = pinch_global * (0.30 + 0.70 * s_curve) + slide_e * 0.70
                row_e = _smootherstep(row_pinch)

                dx_l = rel_l + (rel_dock_l - rel_l) * row_e
                dx_r = rel_r + (rel_dock_r - rel_r) * row_e
                dw = max(2, round(dx_r - dx_l))

                _gdi32.StretchBlt(back_dc, round(dx_l), round(dy0), dw, dh, src_dc, 0, sy, w, sh, _SRCCOPY)
                sy += strip_h

            alpha = 255 if p < 0.78 else max(0, round(255 * (1.0 - (p - 0.78) / 0.22)))
            _user32.SetLayeredWindowAttributes(ov_hwnd, colorkey, alpha, _LWA_COLORKEY | _LWA_ALPHA)

            ov_dc = _user32.GetDC(ov_hwnd)
            if ov_dc:
                _gdi32.BitBlt(ov_dc, 0, 0, ov_w, ov_h, back_dc, 0, 0, _SRCCOPY)
                _user32.ReleaseDC(ov_hwnd, ov_dc)

        # Draw exact unwarped frame FIRST, then instantly minimize real window with DWM transition disabled
        _render_frame(0.0)
        _user32.ShowWindow(ov_hwnd, _SW_SHOWNA)
        _user32.UpdateWindow(ov_hwnd)

        _set_dwm_int(hwnd, _DWMWA_TRANSITIONS_FORCEDISABLED, 1)
        disabled_dwm = True
        _user32.ShowWindow(hwnd, _SW_MINIMIZE)

        dur = 0.42
        t0 = time.perf_counter()
        while True:
            p = (time.perf_counter() - t0) / dur
            if p >= 1.0:
                break
            _render_frame(p)
            time.sleep(0.012)
    except Exception:
        _user32.ShowWindow(hwnd, _SW_MINIMIZE)
    finally:
        if disabled_dwm:
            _set_dwm_int(hwnd, _DWMWA_TRANSITIONS_FORCEDISABLED, 0)
        if ov_hwnd:
            _user32.DestroyWindow(ov_hwnd)
        if key_brush:
            _gdi32.DeleteObject(key_brush)
        if back_dc:
            if back_old:
                _gdi32.SelectObject(back_dc, back_old)
            if back_bmp:
                _gdi32.DeleteObject(back_bmp)
            _gdi32.DeleteDC(back_dc)
        if src_dc:
            if src_old:
                _gdi32.SelectObject(src_dc, src_old)
            if src_bmp:
                _gdi32.DeleteObject(src_bmp)
            _gdi32.DeleteDC(src_dc)
        if screen_dc:
            _user32.ReleaseDC(None, screen_dc)


def _win_action(action: str, payload: Optional[dict[str, Any]] = None) -> bool:
    if sys.platform != "win32":
        return False
    hwnd = _find_ui_hwnd()
    if not hwnd:
        return False
    if action == "drag_start":
        rect = wintypes.RECT()
        if not _user32.GetWindowRect(hwnd, ctypes.byref(rect)):
            return False
        STATE._drag_win_x = rect.left
        STATE._drag_win_y = rect.top
        return True
    if action == "drag_move" and payload:
        dx = int(payload.get("dx", 0))
        dy = int(payload.get("dy", 0))
        nx = getattr(STATE, "_drag_win_x", 0) + dx
        ny = getattr(STATE, "_drag_win_y", 0) + dy
        _user32.SetWindowPos(hwnd, 0, nx, ny, 0, 0, _SWP_NOSIZE | _SWP_NOZORDER | _SWP_NOACTIVATE)
        return True
    if action == "minimize":
        if getattr(STATE, "_minimizing", False) or _user32.IsIconic(hwnd):
            return True
        STATE._minimizing = True

        def _runner() -> None:
            try:
                _play_genie_minimize(hwnd)
            finally:
                STATE._minimizing = False

        threading.Thread(target=_runner, daemon=True).start()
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

  button, button *, a, a *, label, label *, .row, .row *, .switch, .switch *, .slider, .step-btn, .stepper, .stepper *, .log-toggle, .log-toggle *, .tl-btn, input[type="checkbox"] {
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

  html, body {
    scrollbar-width: none;
  }
  body::-webkit-scrollbar {
    display: none;
  }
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

  /* macOS Genie-style minimize & restore animation */
  body.genie-min .shell {
    transform-origin: 50% 100%;
    transition: transform 0.25s cubic-bezier(0.36, 0, 0.72, 0.12), opacity 0.22s ease;
    transform: perspective(900px) rotateX(18deg) translateY(36px) scale(0.72, 0.62);
    opacity: 0.25;
  }
  body.genie-restore .shell {
    transform-origin: 50% 100%;
    animation: genieRestore 0.34s var(--bounce) forwards;
  }
  @keyframes genieRestore {
    0% { opacity: 0.35; transform: perspective(900px) rotateX(14deg) translateY(28px) scale(0.84, 0.78); }
    100% { opacity: 1; transform: perspective(900px) rotateX(0deg) translateY(0) scale(1, 1); }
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
  button.row:disabled { opacity: 0.42; transform: none; }
  button.row:disabled, button.row:disabled * {
    cursor: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='30' height='30' viewBox='0 0 30 30'%3E%3Cpath d='M5 4 L22 14 L14.2 16.2 L11.5 24 Z' fill='%23ffd166' stroke='%232b2d42' stroke-width='2.6' stroke-linejoin='round' stroke-linecap='round'/%3E%3Ccircle cx='20' cy='22' r='3.2' fill='%2306d6a0' stroke='%232b2d42' stroke-width='1.8'/%3E%3C/svg%3E") 5 4, default !important;
  }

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

      <div class="row" data-pill="1">
        <div class="row-left">
          <span class="icon-badge sky">🌐</span>
          <div>
            <div class="row-title">Ngôn ngữ giao diện</div>
            <div class="row-desc">Hỗ trợ 15 ngôn ngữ phổ biến</div>
          </div>
        </div>
        <select id="langSelect" style="border:2px solid #2b2d42;border-radius:999px;padding:4px 10px;font-weight:700;font-size:12px;color:#2b2d42;background:#fff8e7;box-shadow:0 2px 0 #2b2d42;outline:none;">
          <option value="vi">Tiếng Việt</option>
          <option value="en">English</option>
          <option value="th">ภาษาไทย</option>
          <option value="zh-CN">中文 (简体)</option>
          <option value="hi">हिन्दी</option>
          <option value="es">Español</option>
          <option value="fr">Français</option>
          <option value="ar">العربية</option>
          <option value="pt">Português</option>
          <option value="ru">Русский</option>
          <option value="ja">日本語</option>
          <option value="ko">한국어</option>
          <option value="de">Deutsch</option>
          <option value="id">Bahasa Indonesia</option>
          <option value="it">Italiano</option>
        </select>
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
    if (typeof applyLang === 'function' && currentLang !== 'vi') applyLang(currentLang);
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
  // Built-in instant multi-language translator (works on 127.0.0.1 where Edge blocks auto-translate)
  const I18N_MAP = {
    en: {
      "Công cụ kiếm tiền tiêu vặt": "Pocket Money Rewards",
      "Sẵn sàng": "Ready",
      "Đang cày điểm…": "Earning points…",
      "MAX điểm hôm nay! 🎉": "MAX points today! 🎉",
      "ĐIỀU KHIỂN NHANH": "QUICK CONTROLS",
      "Bắt đầu kiếm điểm ngay": "Start Earning Now",
      "Tự chạy lặp tới khi đạt MAX PC & Mobile": "Auto-loop until PC & Mobile are MAXed",
      "Chạy ›": "Run ›",
      "Dừng lượt đang chạy": "Stop Current Run",
      "Ngắt an toàn tiến trình hiện tại": "Safely stop active session",
      "Đang nghỉ": "Idle",
      "Dừng ›": "Stop ›",
      "Đăng nhập tài khoản Microsoft": "Sign In to Microsoft",
      "Đã có hồ sơ đăng nhập sẵn": "Login profile ready",
      "Chưa đăng nhập — bấm để đăng nhập": "Not signed in — click to sign in",
      "Mở ›": "Open ›",
      "Icon khay hệ thống": "System Tray Icon",
      "Hiện bảng nổi nhỏ ở góc phải Taskbar": "Show floating tray widget on Taskbar",
      "Đang bật": "Active",
      "Bật ›": "Enable ›",
      "TÙY CHỌN": "OPTIONS",
      "Tìm kiếm PC": "PC Search",
      "Tối đa 90 điểm / ngày": "Up to 90 pts / day",
      "Tìm kiếm Mobile": "Mobile Search",
      "Tối đa 60 điểm / ngày": "Up to 60 pts / day",
      "App Microsoft Rewards Desktop": "Microsoft Rewards Desktop App",
      "Tự bỏ qua nếu máy chưa cài app": "Auto-skip if app is not installed",
      "Duyệt Edge 30 phút": "Edge Browsing (30 min)",
      "Chỉ bật nếu tài khoản có mục này": "Enable only if available on account",
      "Tự chạy sau khi mở máy 5 phút": "Auto-run 5 min after startup",
      "Không cần thao task hàng ngày": "No daily manual action needed",
      "Không cần thao tác hàng ngày": "No daily manual action needed",
      "Hiện trình duyệt khi chạy": "Show Browser While Running",
      "Dùng khi muốn xem bot thao tác": "Watch automation steps live",
      "Thời gian nghỉ Cooldown": "Cooldown Interval",
      "Số phút chờ khi bị giới hạn": "Wait minutes when rate-limited",
      "Ngôn ngữ giao diện": "Interface Language",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "15 popular languages",
      "Dọn rác & nhẹ máy": "Clean Cache & Optimize",
      "Xóa cache tạm & log cũ (> 60 ngày)": "Remove temp cache & logs (> 60 days)",
      "Dọn ›": "Clean ›",
      "Nhật ký hoạt động": "Activity Log",
      "App chờ": "App pending",
      "App ✓": "App ✓",
    },
    ja: {
      "Công cụ kiếm tiền tiêu vặt": "お小遣いリワードツール",
      "Sẵn sàng": "準備完了",
      "Đang cày điểm…": "ポイント獲得中…",
      "MAX điểm hôm nay! 🎉": "本日MAX達成! 🎉",
      "ĐIỀU KHIỂN NHANH": "クイック操作",
      "Bắt đầu kiếm điểm ngay": "今すぐポイント獲得",
      "Tự chạy lặp tới khi đạt MAX PC & Mobile": "PCとモバイルがMAXになるまで自動実行",
      "Chạy ›": "実行 ›",
      "Dừng lượt đang chạy": "実行中のタスクを停止",
      "Ngắt an toàn tiến trình hiện tại": "現在のセッションを安全に停止",
      "Đang nghỉ": "待機中",
      "Dừng ›": "停止 ›",
      "Đăng nhập tài khoản Microsoft": "Microsoftにサインイン",
      "Đã có hồ sơ đăng nhập sẵn": "ログイン済みプロファイルあり",
      "Mở ›": "開く ›",
      "Icon khay hệ thống": "システムトレイアイコン",
      "Hiện bảng nổi nhỏ ở góc phải Taskbar": "タスクバー右側にミニパネルを表示",
      "Đang bật": "有効",
      "Bật ›": "有効化 ›",
      "TÙY CHỌN": "オプション",
      "Tìm kiếm PC": "PC検索",
      "Tối đa 90 điểm / ngày": "1日最大90ポイント",
      "Tìm kiếm Mobile": "モバイル検索",
      "Tối đa 60 điểm / ngày": "1日最大60ポイント",
      "App Microsoft Rewards Desktop": "Rewardsデスクトップアプリ",
      "Tự bỏ qua nếu máy chưa cài app": "未インストール時は自動スキップ",
      "Duyệt Edge 30 phút": "Edge閲覧 (30分)",
      "Chỉ bật nếu tài khoản có mục này": "対象アカウントのみ有効化",
      "Tự chạy sau khi mở máy 5 phút": "起動5分後に自動実行",
      "Không cần thao tác hàng ngày": "毎日の手動操作は不要",
      "Hiện trình duyệt khi chạy": "実行時にブラウザを表示",
      "Dùng khi muốn xem bot thao tác": "動作をリアルタイムで確認",
      "Thời gian nghỉ Cooldown": "クールダウン時間",
      "Số phút chờ khi bị giới hạn": "制限時の待機時間(分)",
      "Ngôn ngữ giao diện": "表示言語",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "人気15言語に対応",
      "Dọn rác & nhẹ máy": "キャッシュ清掃・最適化",
      "Xóa cache tạm & log cũ (> 60 ngày)": "一時キャッシュと古いログを削除",
      "Dọn ›": "清掃 ›",
      "Nhật ký hoạt động": "アクティビティログ",
      "App chờ": "アプリ待機",
    },
    ko: {
      "Công cụ kiếm tiền tiêu vặt": "용돈 리워드 도구",
      "Sẵn sàng": "준비됨",
      "Đang cày điểm…": "포인트 적립 중…",
      "MAX điểm hôm nay! 🎉": "오늘 MAX 달성! 🎉",
      "ĐIỀU KHIỂN NHANH": "빠른 제어",
      "Bắt đầu kiếm điểm ngay": "지금 적립 시작",
      "Tự chạy lặp tới khi đạt MAX PC & Mobile": "PC/모바일 MAX까지 자동 반복",
      "Chạy ›": "실행 ›",
      "Dừng lượt đang chạy": "현재 실행 중지",
      "Ngắt an toàn tiến trình hiện tại": "진행 중인 작업 안전 종료",
      "Đang nghỉ": "대기 중",
      "Dừng ›": "중지 ›",
      "Đăng nhập tài khoản Microsoft": "Microsoft 계정 로그인",
      "Đã có hồ sơ đăng nhập sẵn": "로그인 프로필 준비됨",
      "Mở ›": "열기 ›",
      "Icon khay hệ thống": "시스템 트레이 아이콘",
      "Hiện bảng nổi nhỏ ở góc phải Taskbar": "작업 표시줄 우측 미니 위젯 표시",
      "Đang bật": "켜짐",
      "Bật ›": "켜기 ›",
      "TÙY CHỌN": "옵션",
      "Tìm kiếm PC": "PC 검색",
      "Tối đa 90 điểm / ngày": "하루 최대 90포인트",
      "Tìm kiếm Mobile": "모바일 검색",
      "Tối đa 60 điểm / ngày": "하루 최대 60포인트",
      "App Microsoft Rewards Desktop": "Rewards 데스크톱 앱",
      "Tự bỏ qua nếu máy chưa cài app": "미설치 시 자동 건너뛰기",
      "Duyệt Edge 30 phút": "Edge 탐색 (30분)",
      "Chỉ bật nếu tài khoản có mục này": "해당 계정에만 활성화",
      "Tự chạy sau khi mở máy 5 phút": "부팅 5분 후 자동 실행",
      "Không cần thao tác hàng ngày": "매일 수동 실행 불필요",
      "Hiện trình duyệt khi chạy": "실행 시 브라우저 표시",
      "Dùng khi muốn xem bot thao tác": "작업 과정 실시간 보기",
      "Thời gian nghỉ Cooldown": "쿨다운 대기 시간",
      "Số phút chờ khi bị giới hạn": "제한 시 대기(분)",
      "Ngôn ngữ giao diện": "언어 설정",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "인기 15개 언어 지원",
      "Dọn rác & nhẹ máy": "캐시 정리 및 최적화",
      "Xóa cache tạm & log cũ (> 60 ngày)": "임시 캐시 및 오래된 로그 삭제",
      "Dọn ›": "정리 ›",
      "Nhật ký hoạt động": "활동 로그",
      "App chờ": "앱 대기",
    },
    "zh-CN": {
      "Công cụ kiếm tiền tiêu vặt": "零花钱积分工具",
      "Sẵn sàng": "已就绪",
      "Đang cày điểm…": "正在刷积分…",
      "MAX điểm hôm nay! 🎉": "今日已达MAX! 🎉",
      "ĐIỀU KHIỂN NHANH": "快捷控制",
      "Bắt đầu kiếm điểm ngay": "立即开始赚积分",
      "Tự chạy lặp tới khi đạt MAX PC & Mobile": "自动循环直至PC与移动端达到上限",
      "Chạy ›": "运行 ›",
      "Dừng lượt đang chạy": "停止当前任务",
      "Ngắt an toàn tiến trình hiện tại": "安全中止当前会话",
      "Đang nghỉ": "空闲中",
      "Dừng ›": "停止 ›",
      "Đăng nhập tài khoản Microsoft": "登录 Microsoft 账号",
      "Đã có hồ sơ đăng nhập sẵn": "已保存登录配置",
      "Mở ›": "打开 ›",
      "Icon khay hệ thống": "系统托盘图标",
      "Hiện bảng nổi nhỏ ở góc phải Taskbar": "在任务栏右侧显示悬浮面板",
      "Đang bật": "已启用",
      "Bật ›": "启用 ›",
      "TÙY CHỌN": "选项",
      "Tìm kiếm PC": "PC 搜索",
      "Tối đa 90 điểm / ngày": "每日最高 90 积分",
      "Tìm kiếm Mobile": "移动端搜索",
      "Tối đa 60 điểm / ngày": "每日最高 60 积分",
      "App Microsoft Rewards Desktop": "Rewards 桌面应用",
      "Tự bỏ qua nếu máy chưa cài app": "未安装时自动跳过",
      "Duyệt Edge 30 phút": "Edge 浏览 (30分钟)",
      "Chỉ bật nếu tài khoản có mục này": "仅在账号有此项时开启",
      "Tự chạy sau khi mở máy 5 phút": "开机 5 分钟后自动运行",
      "Không cần thao tác hàng ngày": "无需每日手动操作",
      "Hiện trình duyệt khi chạy": "运行时显示浏览器",
      "Dùng khi muốn xem bot thao tác": "实时查看自动化过程",
      "Thời gian nghỉ Cooldown": "冷却等待时间",
      "Số phút chờ khi bị giới hạn": "受限时等待分钟数",
      "Ngôn ngữ giao diện": "界面语言",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "支持 15 种常用语言",
      "Dọn rác & nhẹ máy": "清理缓存与优化",
      "Xóa cache tạm & log cũ (> 60 ngày)": "清理临时缓存和60天前日志",
      "Dọn ›": "清理 ›",
      "Nhật ký hoạt động": "运行日志",
      "App chờ": "应用待完成",
    },
    fr: {
      "Công cụ kiếm tiền tiêu vặt": "Outil Récompenses",
      "Sẵn sàng": "Prêt",
      "Đang cày điểm…": "Collecte en cours…",
      "ĐIỀU KHIỂN NHANH": "CONTRÔLES RAPIDES",
      "Bắt đầu kiếm điểm ngay": "Démarrer la collecte",
      "Dừng lượt đang chạy": "Arrêter la session",
      "Đăng nhập tài khoản Microsoft": "Connexion Microsoft",
      "Icon khay hệ thống": "Icône barre des tâches",
      "TÙY CHỌN": "OPTIONS",
      "Tìm kiếm PC": "Recherche PC",
      "Tìm kiếm Mobile": "Recherche Mobile",
      "Duyệt Edge 30 phút": "Navigation Edge (30 min)",
      "Tự chạy sau khi mở máy 5 phút": "Lancement auto (5 min après démarrage)",
      "Hiện trình duyệt khi chạy": "Afficher le navigateur",
      "Thời gian nghỉ Cooldown": "Temps de pause",
      "Ngôn ngữ giao diện": "Langue de l'interface",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "15 langues populaires",
      "Dọn rác & nhẹ máy": "Nettoyer le cache",
      "Nhật ký hoạt động": "Journal d'activité",
    },
    es: {
      "Công cụ kiếm tiền tiêu vặt": "Herramienta de Recompensas",
      "Sẵn sàng": "Listo",
      "Đang cày điểm…": "Sumando puntos…",
      "ĐIỀU KHIỂN NHANH": "CONTROLES RÁPIDOS",
      "Bắt đầu kiếm điểm ngay": "Iniciar ahora",
      "Dừng lượt đang chạy": "Detener ejecución",
      "Đăng nhập tài khoản Microsoft": "Iniciar sesión en Microsoft",
      "Icon khay hệ thống": "Icono en bandeja del sistema",
      "TÙY CHỌN": "OPCIONES",
      "Tìm kiếm PC": "Búsqueda PC",
      "Tìm kiếm Mobile": "Búsqueda Móvil",
      "Duyệt Edge 30 phút": "Navegar en Edge (30 min)",
      "Tự chạy sau khi mở máy 5 phút": "Inicio automático (5 min)",
      "Hiện trình duyệt khi chạy": "Mostrar navegador",
      "Thời gian nghỉ Cooldown": "Tiempo de espera",
      "Ngôn ngữ giao diện": "Idioma de la interfaz",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "15 idiomas populares",
      "Dọn rác & nhẹ máy": "Limpiar caché",
      "Nhật ký hoạt động": "Registro de actividad",
    },
    de: {
      "Công cụ kiếm tiền tiêu vặt": "Rewards-Werkzeug",
      "Sẵn sàng": "Bereit",
      "Đang cày điểm…": "Punkte sammeln…",
      "MAX điểm hôm nay! 🎉": "Heute MAX erreicht! 🎉",
      "ĐIỀU KHIỂN NHANH": "SCHNELLSTEUERUNG",
      "Bắt đầu kiếm điểm ngay": "Jetzt starten",
      "Dừng lượt đang chạy": "Lauf stoppen",
      "Đăng nhập tài khoản Microsoft": "Bei Microsoft anmelden",
      "Icon khay hệ thống": "Taskleisten-Symbol",
      "TÙY CHỌN": "OPTIONEN",
      "Tìm kiếm PC": "PC-Suche",
      "Tìm kiếm Mobile": "Mobile-Suche",
      "Duyệt Edge 30 phút": "Edge-Surfen (30 Min.)",
      "Tự chạy sau khi mở máy 5 phút": "Autostart (5 Min. nach Start)",
      "Hiện trình duyệt khi chạy": "Browser anzeigen",
      "Thời gian nghỉ Cooldown": "Abkühlzeit",
      "Ngôn ngữ giao diện": "Oberflächensprache",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "15 beliebte Sprachen",
      "Dọn rác & nhẹ máy": "Cache bereinigen",
      "Nhật ký hoạt động": "Aktivitätsprotokoll",
    },
    th: {
      "Công cụ kiếm tiền tiêu vặt": "เครื่องมือสะสมแต้ม Rewards",
      "Sẵn sàng": "พร้อมใช้งาน",
      "Đang cày điểm…": "กำลังสะสมแต้ม…",
      "MAX điểm hôm nay! 🎉": "แต้มเต็ม MAX วันนี้แล้ว! 🎉",
      "ĐIỀU KHIỂN NHANH": "ควบคุมด่วน",
      "Bắt đầu kiếm điểm ngay": "เริ่มสะสมแต้มเลย",
      "Tự chạy lặp tới khi đạt MAX PC & Mobile": "วนอัตโนมัติจน PC และมือถือเต็ม MAX",
      "Chạy ›": "เริ่ม ›",
      "Dừng lượt đang chạy": "หยุดรอบปัจจุบัน",
      "Ngắt an toàn tiến trình hiện tại": "หยุดการทำงานอย่างปลอดภัย",
      "Đang nghỉ": "พักอยู่",
      "Dừng ›": "หยุด ›",
      "Đăng nhập tài khoản Microsoft": "ลงชื่อเข้าใช้ Microsoft",
      "Đã có hồ sơ đăng nhập sẵn": "มีโปรไฟล์ล็อกอินแล้ว",
      "Chưa đăng nhập — bấm để đăng nhập": "ยังไม่ล็อกอิน — กดเพื่อเข้าสู่ระบบ",
      "Mở ›": "เปิด ›",
      "Icon khay hệ thống": "ไอคอนถาดระบบ",
      "Hiện bảng nổi nhỏ ở góc phải Taskbar": "แสดงแผงลอยมุมขวาล่าง Taskbar",
      "Đang bật": "เปิดอยู่",
      "Bật ›": "เปิด ›",
      "TÙY CHỌN": "ตัวเลือก",
      "Tìm kiếm PC": "ค้นหาบน PC",
      "Tối đa 90 điểm / ngày": "สูงสุด 90 แต้ม / วัน",
      "Tìm kiếm Mobile": "ค้นหาบนมือถือ",
      "Tối đa 60 điểm / ngày": "สูงสุด 60 แต้ม / วัน",
      "App Microsoft Rewards Desktop": "แอป Rewards เดสก์ท็อป",
      "Tự bỏ qua nếu máy chưa cài app": "ข้ามอัตโนมัติหากไม่ได้ติดตั้ง",
      "Duyệt Edge 30 phút": "ท่องเว็บ Edge (30 นาที)",
      "Chỉ bật nếu tài khoản có mục này": "เปิดเฉพาะบัญชีที่มีภารกิจนี้",
      "Tự chạy sau khi mở máy 5 phút": "รันอัตโนมัติหลังเปิดเครื่อง 5 นาที",
      "Không cần thao tác hàng ngày": "ไม่ต้องกดเองทุกวัน",
      "Hiện trình duyệt khi chạy": "แสดงเบราว์เซอร์ขณะรัน",
      "Dùng khi muốn xem bot thao tác": "ดูการทำงานแบบเรียลไทม์",
      "Thời gian nghỉ Cooldown": "เวลาพัก Cooldown",
      "Số phút chờ khi bị giới hạn": "นาทีที่รอเมื่อติดจำกัด",
      "Ngôn ngữ giao diện": "ภาษาของหน้าต่าง",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "รองรับ 15 ภาษายอดนิยม",
      "Dọn rác & nhẹ máy": "ล้างแคชและเพิ่มความเร็ว",
      "Xóa cache tạm & log cũ (> 60 ngày)": "ลบแคชชั่วคราวและล็อกเก่า (> 60 วัน)",
      "Dọn ›": "ล้าง ›",
      "Nhật ký hoạt động": "บันทึกการทำงาน",
      "App chờ": "รอทำแอป",
    },
    hi: {
      "Công cụ kiếm tiền tiêu vặt": "रिवॉर्ड्स टूल",
      "Sẵn sàng": "तैयार",
      "Đang cày điểm…": "अंक कमा रहे हैं…",
      "MAX điểm hôm nay! 🎉": "आज का MAX पूरा! 🎉",
      "ĐIỀU KHIỂN NHANH": "त्वरित नियंत्रण",
      "Bắt đầu kiếm điểm ngay": "अभी शुरू करें",
      "Dừng lượt đang chạy": "वर्तमान रन रोकें",
      "Đăng nhập tài khoản Microsoft": "Microsoft साइन इन",
      "Icon khay hệ thống": "सिस्टम ट्रे आइकन",
      "TÙY CHỌN": "विकल्प",
      "Tìm kiếm PC": "PC खोज",
      "Tìm kiếm Mobile": "मोबाइल खोज",
      "Duyệt Edge 30 phút": "Edge ब्राउज़िंग (30 मिनट)",
      "Tự chạy sau khi mở máy 5 phút": "स्टार्टअप के 5 मिनट बाद ऑटो-रन",
      "Hiện trình duyệt khi chạy": "ब्राउज़र दिखाएं",
      "Thời gian nghỉ Cooldown": "कूलडाउन समय",
      "Ngôn ngữ giao diện": "भाषा",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "15 लोकप्रिय भाषाएं",
      "Dọn rác & nhẹ máy": "कैश साफ करें",
      "Nhật ký hoạt động": "गतिविधि लॉग",
    },
    ar: {
      "Công cụ kiếm tiền tiêu vặt": "أداة مكافآت Bing",
      "Sẵn sàng": "جاهز",
      "Đang cày điểm…": "جارٍ جمع النقاط…",
      "MAX điểm hôm nay! 🎉": "اكتمل الحد الأقصى اليوم! 🎉",
      "ĐIỀU KHIỂN NHANH": "التحكم السريع",
      "Bắt đầu kiếm điểm ngay": "ابدأ الآن",
      "Dừng lượt đang chạy": "إيقاف التشغيل",
      "Đăng nhập tài khoản Microsoft": "تسجيل الدخول إلى Microsoft",
      "Icon khay hệ thống": "أيقونة شريط المهام",
      "TÙY CHỌN": "الخيارات",
      "Tìm kiếm PC": "بحث الكمبيوتر",
      "Tìm kiếm Mobile": "بحث الجوال",
      "Duyệt Edge 30 phút": "تصفح Edge (30 دقيقة)",
      "Tự chạy sau khi mở máy 5 phút": "تشغيل تلقائي بعد 5 دقائق",
      "Hiện trình duyệt khi chạy": "إظهار المتصفح",
      "Thời gian nghỉ Cooldown": "مدة التهدئة",
      "Ngôn ngữ giao diện": "اللغة",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "يدعم 15 لغة شائعة",
      "Dọn rác & nhẹ máy": "تنظيف الذاكرة المؤقتة",
      "Nhật ký hoạt động": "سجل النشاط",
    },
    pt: {
      "Công cụ kiếm tiền tiêu vặt": "Ferramenta de Recompensas",
      "Sẵn sàng": "Pronto",
      "Đang cày điểm…": "Ganhando pontos…",
      "MAX điểm hôm nay! 🎉": "MAX de hoje atingido! 🎉",
      "ĐIỀU KHIỂN NHANH": "CONTROLES RÁPIDOS",
      "Bắt đầu kiếm điểm ngay": "Iniciar agora",
      "Dừng lượt đang chạy": "Parar execução",
      "Đăng nhập tài khoản Microsoft": "Entrar na Microsoft",
      "Icon khay hệ thống": "Ícone na bandeja",
      "TÙY CHỌN": "OPÇÕES",
      "Tìm kiếm PC": "Pesquisa PC",
      "Tìm kiếm Mobile": "Pesquisa Mobile",
      "Duyệt Edge 30 phút": "Navegar no Edge (30 min)",
      "Tự chạy sau khi mở máy 5 phút": "Auto-iniciar (5 min)",
      "Hiện trình duyệt khi chạy": "Mostrar navegador",
      "Thời gian nghỉ Cooldown": "Tempo de pausa",
      "Ngôn ngữ giao diện": "Idioma",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "15 idiomas populares",
      "Dọn rác & nhẹ máy": "Limpar cache",
      "Nhật ký hoạt động": "Registro de atividades",
    },
    ru: {
      "Công cụ kiếm tiền tiêu vặt": "Инструмент Rewards",
      "Sẵn sàng": "Готово",
      "Đang cày điểm…": "Набор баллов…",
      "MAX điểm hôm nay! 🎉": "Сегодняшний MAX достигнут! 🎉",
      "ĐIỀU KHIỂN NHANH": "БЫСТРОЕ УПРАВЛЕНИЕ",
      "Bắt đầu kiếm điểm ngay": "Запустить сейчас",
      "Dừng lượt đang chạy": "Остановить",
      "Đăng nhập tài khoản Microsoft": "Вход в Microsoft",
      "Icon khay hệ thống": "Иконка в трее",
      "TÙY CHỌN": "НАСТРОЙКИ",
      "Tìm kiếm PC": "Поиск на ПК",
      "Tìm kiếm Mobile": "Мобильный поиск",
      "Duyệt Edge 30 phút": "Браузер Edge (30 мин)",
      "Tự chạy sau khi mở máy 5 phút": "Автозапуск (через 5 мин)",
      "Hiện trình duyệt khi chạy": "Показывать браузер",
      "Thời gian nghỉ Cooldown": "Пауза Cooldown",
      "Ngôn ngữ giao diện": "Язык интерфейса",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "15 популярных языков",
      "Dọn rác & nhẹ máy": "Очистить кэш",
      "Nhật ký hoạt động": "Журнал событий",
    },
    id: {
      "Công cụ kiếm tiền tiêu vặt": "Alat Rewards",
      "Sẵn sàng": "Siap",
      "Đang cày điểm…": "Mengumpulkan poin…",
      "MAX điểm hôm nay! 🎉": "Poin MAX hari ini! 🎉",
      "ĐIỀU KHIỂN NHANH": "KONTROL CEPAT",
      "Bắt đầu kiếm điểm ngay": "Mulai Sekarang",
      "Dừng lượt đang chạy": "Hentikan Sesi",
      "Đăng nhập tài khoản Microsoft": "Masuk Microsoft",
      "Icon khay hệ thống": "Ikon System Tray",
      "TÙY CHỌN": "OPSI",
      "Tìm kiếm PC": "Pencarian PC",
      "Tìm kiếm Mobile": "Pencarian Seluler",
      "Duyệt Edge 30 phút": "Browsing Edge (30 mnt)",
      "Tự chạy sau khi mở máy 5 phút": "Auto-jalan (5 mnt setelah boot)",
      "Hiện trình duyệt khi chạy": "Tampilkan browser",
      "Thời gian nghỉ Cooldown": "Waktu Cooldown",
      "Ngôn ngữ giao diện": "Bahasa",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "15 bahasa populer",
      "Dọn rác & nhẹ máy": "Bersihkan cache",
      "Nhật ký hoạt động": "Log Aktivitas",
    },
    it: {
      "Công cụ kiếm tiền tiêu vặt": "Strumento Rewards",
      "Sẵn sàng": "Pronto",
      "Đang cày điểm…": "Raccolta punti…",
      "MAX điểm hôm nay! 🎉": "MAX raggiunto oggi! 🎉",
      "ĐIỀU KHIỂN NHANH": "CONTROLLI RAPIDI",
      "Bắt đầu kiếm điểm ngay": "Avvia ora",
      "Dừng lượt đang chạy": "Ferma sessione",
      "Đăng nhập tài khoản Microsoft": "Accedi a Microsoft",
      "Icon khay hệ thống": "Icona barra applicazioni",
      "TÙY CHỌN": "OPZIONI",
      "Tìm kiếm PC": "Ricerca PC",
      "Tìm kiếm Mobile": "Ricerca Mobile",
      "Duyệt Edge 30 phút": "Navigazione Edge (30 min)",
      "Tự chạy sau khi mở máy 5 phút": "Avvio automatico (5 min)",
      "Hiện trình duyệt khi chạy": "Mostra browser",
      "Thời gian nghỉ Cooldown": "Tempo di attesa",
      "Ngôn ngữ giao diện": "Lingua",
      "Hỗ trợ 15 ngôn ngữ phổ biến": "15 lingue popolari",
      "Dọn rác & nhẹ máy": "Pulisci cache",
      "Nhật ký hoạt động": "Registro attività",
    },
  };
  let currentLang = 'en';
  function applyLang(lang) {
    currentLang = lang || 'vi';
    const dict = I18N_MAP[currentLang] || null;
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    const nodes = [];
    while (walker.nextNode()) nodes.push(walker.currentNode);
    let lowerDict = null;
    if (dict) {
      lowerDict = {};
      for (const [k, v] of Object.entries(dict)) lowerDict[k.toLowerCase()] = v;
    }
    for (const n of nodes) {
      if (n.parentElement && (n.parentElement.tagName === 'SCRIPT' || n.parentElement.tagName === 'STYLE' || n.parentElement.tagName === 'OPTION')) continue;
      if (n.__viOrig === undefined) {
        const raw = n.nodeValue.trim();
        if (!raw) continue;
        n.__viOrig = n.nodeValue;
        n.__viKey = raw;
      }
      if (!dict) {
        n.nodeValue = n.__viOrig;
      } else if (dict[n.__viKey]) {
        n.nodeValue = n.__viOrig.replace(n.__viKey, dict[n.__viKey]);
      } else if (lowerDict) {
        const cleanKey = n.__viKey.replace(/^[^\p{L}\p{N}]+/u, '').trim();
        if (lowerDict[n.__viKey.toLowerCase()]) {
          n.nodeValue = n.__viOrig.replace(n.__viKey, lowerDict[n.__viKey.toLowerCase()]);
        } else if (cleanKey && lowerDict[cleanKey.toLowerCase()]) {
          n.nodeValue = n.__viOrig.replace(cleanKey, lowerDict[cleanKey.toLowerCase()]);
        } else {
          n.nodeValue = n.__viOrig;
        }
      } else {
        n.nodeValue = n.__viOrig;
      }
    }
    const titleVi = "Công cụ kiếm tiền tiêu vặt";
    document.title = (dict && dict[titleVi]) ? dict[titleVi] : titleVi;
    document.documentElement.lang = currentLang;
    document.documentElement.dir = (currentLang === 'ar') ? 'rtl' : 'ltr';
  }

  $('btnClean').addEventListener('click', async () => { showToast('Đang dọn rác…'); showToast((await post('/api/cleanup')).message || 'Dọn xong!'); refresh(); });
  $('langSelect').value = 'en';
  applyLang('en');
  fetch('/api/language').then(r => r.json()).then(d => {
    if (d && d.lang) {
      $('langSelect').value = d.lang;
      applyLang(d.lang);
    }
  }).catch(() => {});
  $('langSelect').addEventListener('change', async (e) => {
    const lang = e.target.value;
    applyLang(lang);
    const res = await post('/api/language', { lang });
    showToast(lang === 'vi' ? 'Đã chuyển sang Tiếng Việt' : `Language: ${e.target.options[e.target.selectedIndex].text} ✨`);
  });
  $('logToggle').addEventListener('click', () => { $('logWrap').classList.toggle('open'); $('logChev').classList.toggle('open'); });

  // Wire macOS traffic-light buttons + reliable smooth dragging
  $('winClose').addEventListener('click', (e) => {
    e.stopPropagation();
    document.body.style.transition = 'opacity 0.14s ease, transform 0.14s ease';
    document.body.style.opacity = '0';
    document.body.style.transform = 'scale(0.95)';
    setTimeout(() => { post('/api/window/close'); window.close(); }, 130);
  });
  $('winMin').addEventListener('click', (e) => {
    e.stopPropagation();
    // Capture unwarped frame cleanly in Win32 layered Genie funnel overlay (no CSS skew before capture)
    post('/api/window/minimize');
  });
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') {
      document.body.classList.remove('genie-min', 'genie-restore');
      void document.body.offsetWidth;
      document.body.classList.add('genie-restore');
      setTimeout(() => document.body.classList.remove('genie-restore'), 380);
    }
  });
  $('winMax').addEventListener('click', (e) => {
    e.stopPropagation();
    post('/api/window/maximize');
  });
  let dragging = false, dragStartX = 0, dragStartY = 0, dragPending = false, dragDx = 0, dragDy = 0;
  $('macBar').addEventListener('pointerdown', (e) => {
    if (e.target.closest('.tl-btn') || e.button !== 0) return;
    dragging = true;
    dragStartX = e.screenX;
    dragStartY = e.screenY;
    $('macBar').setPointerCapture(e.pointerId);
    post('/api/window/drag_start');
  });
  $('macBar').addEventListener('pointermove', (e) => {
    if (!dragging) return;
    dragDx = Math.round(e.screenX - dragStartX);
    dragDy = Math.round(e.screenY - dragStartY);
    if (!dragPending) {
      dragPending = true;
      requestAnimationFrame(() => {
        dragPending = false;
        if (dragging) post('/api/window/drag_move', { dx: dragDx, dy: dragDy });
      });
    }
  });
  const endDrag = () => { dragging = false; };
  $('macBar').addEventListener('pointerup', endDrag);
  $('macBar').addEventListener('pointercancel', endDrag);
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
        if path == "/api/language":
            self._send_json({"lang": _get_saved_ui_lang()})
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
        if path == "/api/language":
            lang = str(data.get("lang") or "vi").strip() or "vi"
            _apply_edge_translate_prefs(lang)
            msg = "Đã đặt Tiếng Việt (mặc định)." if lang == "vi" else f"Đã bật dịch tự động của Edge sang '{lang}'! Chuột phải → Translate nếu Edge chưa tự dịch."
            self._send_json({"ok": True, "lang": lang, "message": msg})
            return
        if path in ("/api/window/drag_start", "/api/window/drag_move", "/api/window/minimize", "/api/window/maximize", "/api/window/close"):
            act = path.rsplit("/", 1)[-1]
            ok = _win_action(act, data)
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
        ui_lang = _get_saved_ui_lang()
        _apply_edge_translate_prefs(ui_lang)
        subprocess.Popen(
            [
                edge,
                f"--app={url}",
                f"--user-data-dir={UI_PROFILE_DIR}",
                "--window-size=500,840",
                "--disable-features=msEdgeSidebarV2",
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
