"""
Shared persistent configuration manager for MS Rewards Bot (data/config.json).
Matches supervisor/internal/shared/config.go schema and Windows atomic write semantics.
"""

from __future__ import annotations

import copy
import ctypes
import datetime
import json
import os
import re
import shutil
import sys
import time
from pathlib import Path
from typing import Any

from core.state_db import DEFAULT_DATA_DIR

CONFIG_SCHEMA_VERSION = 1
_HHMM_RE = re.compile(r"^(?:[01]\d|2[0-3]):[0-5]\d$")

MOVEFILE_REPLACE_EXISTING = 0x00000001
MOVEFILE_WRITE_THROUGH = 0x00000008
_ATOMIC_MOVE_RETRIES = 3
_ATOMIC_MOVE_DELAY_SEC = 0.05

DEFAULT_CONFIG: dict[str, Any] = {
    "schema_version": CONFIG_SCHEMA_VERSION,
    "active_hours_enabled": True,
    "active_start": "07:00",
    "active_end": "22:30",
    "schedule_start": "07:05",
    "schedule_interval_min": 40,
    "bot_paused": False,
    "auto_sleep_enabled": True,
    "auto_sleep_mode": "sleep",
    "auto_sleep_wait_sec": 10,
    "respect_running_apps": False,
    "sleep_block_apps": [
        {"exe": "Antigravity.exe", "enabled": False},
        {"exe": "Code.exe", "enabled": False},
        {"exe": "Code - Insiders.exe", "enabled": False},
    ],
    "startup_jitter_enabled": True,
    "startup_jitter_min_sec": 15,
    "startup_jitter_max_sec": 30,
    "enable_pc_search": True,
    "enable_mobile_search": True,
    "enable_visual_search": True,
    "enable_edge_browsing": True,
    "enable_rewards_app": True,
    "max_emergency_rounds": 10,
    "notifications_enabled": True,
}


def default_config() -> dict[str, Any]:
    """Return a deep copy of the default configuration."""
    return copy.deepcopy(DEFAULT_CONFIG)


def _atomic_replace_file(src_path: Path, dst_path: Path) -> None:
    """Replace dst_path with src_path atomically (Win32 MoveFileExW with retries)."""
    last_err: Exception | None = None
    for attempt in range(_ATOMIC_MOVE_RETRIES):
        try:
            if sys.platform == "win32":
                flags = MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH
                ok = ctypes.windll.kernel32.MoveFileExW(
                    str(src_path),
                    str(dst_path),
                    flags,
                )
                if ok:
                    return
                err_code = ctypes.GetLastError()
                last_err = OSError(err_code, ctypes.FormatError(err_code))
            else:
                os.replace(src_path, dst_path)
                return
        except Exception as exc:
            last_err = exc
        if attempt < _ATOMIC_MOVE_RETRIES - 1:
            time.sleep(_ATOMIC_MOVE_DELAY_SEC)
    raise OSError(f"Failed to replace {dst_path} with {src_path}: {last_err}")


def _write_synced_bytes(path: Path, data: bytes) -> None:
    with open(path, "wb") as f:
        f.write(data)
        f.flush()
        os.fsync(f.fileno())


def _is_valid_hhmm(value: Any) -> bool:
    return isinstance(value, str) and bool(_HHMM_RE.match(value.strip()))


def _normalize_sleep_block_apps(raw_apps: Any) -> list[dict[str, Any]]:
    if not isinstance(raw_apps, list):
        return []
    out: list[dict[str, Any]] = []
    seen_idx: dict[str, int] = {}
    for item in raw_apps:
        if not isinstance(item, dict):
            continue
        exe_raw = str(item.get("exe") or "").strip()
        if not exe_raw:
            continue
        exe_name = os.path.basename(exe_raw).strip()
        if not exe_name:
            continue
        enabled = bool(item.get("enabled", False))
        key = exe_name.lower()
        if key in seen_idx:
            if enabled:
                out[seen_idx[key]]["enabled"] = True
            continue
        seen_idx[key] = len(out)
        out.append({"exe": exe_name, "enabled": enabled})
    return out


def normalize_config(raw: dict[str, Any]) -> dict[str, Any]:
    """Merge raw JSON dict onto defaults and sanitize invalid values without losing saved choices."""
    merged = default_config()
    if isinstance(raw, dict):
        for key, val in raw.items():
            if key == "sleep_block_apps":
                # Preserve explicit empty list [] rather than re-seeding defaults
                merged["sleep_block_apps"] = _normalize_sleep_block_apps(val)
            else:
                merged[key] = val

    if not isinstance(merged.get("schema_version"), int) or merged["schema_version"] <= 0:
        merged["schema_version"] = CONFIG_SCHEMA_VERSION

    for time_key, fallback in (
        ("active_start", "07:00"),
        ("active_end", "22:30"),
        ("schedule_start", "07:05"),
    ):
        if _is_valid_hhmm(merged.get(time_key)):
            merged[time_key] = str(merged[time_key]).strip()
        else:
            merged[time_key] = fallback

    try:
        interval = int(merged.get("schedule_interval_min", 40))
    except (TypeError, ValueError):
        interval = 40
    merged["schedule_interval_min"] = interval if interval >= 5 else 40

    mode = str(merged.get("auto_sleep_mode") or "sleep").strip().lower()
    merged["auto_sleep_mode"] = mode if mode in ("sleep", "hibernate") else "sleep"

    try:
        wait_sec = int(merged.get("auto_sleep_wait_sec", 10))
    except (TypeError, ValueError):
        wait_sec = 10
    merged["auto_sleep_wait_sec"] = wait_sec if wait_sec > 0 else 10

    try:
        j_min = max(0, int(merged.get("startup_jitter_min_sec", 15)))
    except (TypeError, ValueError):
        j_min = 15
    try:
        j_max = max(0, int(merged.get("startup_jitter_max_sec", 30)))
    except (TypeError, ValueError):
        j_max = 30
    if j_max < j_min:
        j_max = j_min
    merged["startup_jitter_min_sec"] = j_min
    merged["startup_jitter_max_sec"] = j_max

    try:
        max_em = int(merged.get("max_emergency_rounds", 10))
    except (TypeError, ValueError):
        max_em = 10
    merged["max_emergency_rounds"] = max_em if max_em > 0 else 10

    for bool_key in (
        "active_hours_enabled",
        "bot_paused",
        "auto_sleep_enabled",
        "respect_running_apps",
        "startup_jitter_enabled",
        "enable_pc_search",
        "enable_mobile_search",
        "enable_visual_search",
        "enable_edge_browsing",
        "enable_rewards_app",
        "notifications_enabled",
    ):
        merged[bool_key] = bool(merged.get(bool_key, DEFAULT_CONFIG[bool_key]))

    merged["sleep_block_apps"] = _normalize_sleep_block_apps(merged.get("sleep_block_apps", []))
    return merged


def save_config(cfg: dict[str, Any], data_dir: Path | str = DEFAULT_DATA_DIR) -> Path:
    """Atomically write data/config.json with fsync, .bak backup, and Win32 MoveFileExW."""
    data_root = Path(data_dir)
    data_root.mkdir(parents=True, exist_ok=True)
    target = data_root / "config.json"
    tmp_path = data_root / "config.json.tmp"
    bak_path = data_root / "config.json.bak"

    normalized = normalize_config(cfg)
    payload = (json.dumps(normalized, indent=2, ensure_ascii=False) + "\n").encode("utf-8")

    _write_synced_bytes(tmp_path, payload)

    if target.exists():
        try:
            existing_text = target.read_text(encoding="utf-8")
            if existing_text.strip() and isinstance(json.loads(existing_text), dict):
                shutil.copy2(target, bak_path)
        except Exception:
            pass

    _atomic_replace_file(tmp_path, target)
    return target


def _quarantine_corrupt(cfg_path: Path) -> Path:
    stamp = datetime.datetime.now().strftime("%Y%m%d_%H%M%S")
    corrupt_path = cfg_path.parent / f"config.json.corrupt.{stamp}"
    if corrupt_path.exists():
        corrupt_path = cfg_path.parent / f"config.json.corrupt.{stamp}_{int(time.time() * 1000) % 1000:03d}"
    try:
        os.replace(cfg_path, corrupt_path)
    except Exception:
        try:
            shutil.copy2(cfg_path, corrupt_path)
        except Exception:
            pass
    return corrupt_path


def load_config(data_dir: Path | str = DEFAULT_DATA_DIR, create_if_missing: bool = True) -> dict[str, Any]:
    """Safely load data/config.json with missing-field merge and .bak recovery."""
    data_root = Path(data_dir)
    cfg_path = data_root / "config.json"
    bak_path = data_root / "config.json.bak"

    if not cfg_path.exists():
        cfg = default_config()
        if create_if_missing:
            save_config(cfg, data_dir=data_root)
        return cfg

    try:
        raw_text = cfg_path.read_text(encoding="utf-8")
        if not raw_text.strip():
            raise ValueError("Empty config.json")
        parsed = json.loads(raw_text)
        if not isinstance(parsed, dict):
            raise ValueError("config.json root must be a JSON object")
        return normalize_config(parsed)
    except Exception:
        _quarantine_corrupt(cfg_path)
        if bak_path.exists():
            try:
                bak_text = bak_path.read_text(encoding="utf-8")
                bak_parsed = json.loads(bak_text)
                if isinstance(bak_parsed, dict):
                    recovered = normalize_config(bak_parsed)
                    if create_if_missing:
                        save_config(recovered, data_dir=data_root)
                    return recovered
            except Exception:
                pass
        cfg = default_config()
        if create_if_missing:
            save_config(cfg, data_dir=data_root)
        return cfg
