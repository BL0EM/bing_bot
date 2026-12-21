"""
SQLite WAL persistence layer for MS Rewards Bot (Phase 9.0 Polyglot).
Manages daily_progress, query_history, and session_logs in data/rewards.db.
"""

from __future__ import annotations

import contextlib
import datetime
import json
import os
import re
import shutil
import sqlite3
import unicodedata
from pathlib import Path
from typing import Any, Iterator, Optional

ROOT_DIR = Path(__file__).resolve().parent.parent
DEFAULT_DATA_DIR = ROOT_DIR / "data"
DEFAULT_DB_PATH = DEFAULT_DATA_DIR / "rewards.db"
MAX_VISUAL_SEARCH_ATTEMPTS_PER_DAY = 2
MAX_REWARDS_APP_ATTEMPTS_PER_DAY = 2


def normalize_offer_title(title: str) -> str:
    """Normalize offer/card title by stripping point badges and collapsing whitespace."""
    text = str(title or "")
    text = re.sub(r"\(\+\d+\s*pts?\)", "", text, flags=re.IGNORECASE)
    text = re.sub(r"\+\d+\s*pts?\b", "", text, flags=re.IGNORECASE)
    text = re.sub(r"\s+", " ", text).strip().lower()
    return text


def atomic_write_json(path: Path | str, payload: Any) -> Path:
    """Atomically write UTF-8 JSON via temp file + fsync + os.replace."""
    target = Path(path)
    target.parent.mkdir(parents=True, exist_ok=True)
    tmp_file = Path(f"{target}.tmp")
    if target.exists():
        try:
            if target.stat().st_size > 0:
                json.loads(target.read_text(encoding="utf-8"))
                shutil.copy2(target, Path(f"{target}.bak"))
        except Exception:
            pass
    serialized = json.dumps(payload, indent=2, ensure_ascii=False)
    with open(tmp_file, "w", encoding="utf-8") as f:
        f.write(serialized)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp_file, target)
    return target


def safe_read_json(path: Path | str, default: Any = None) -> Any:
    """Safely read JSON file with fallback to .bak if corrupted."""
    target = Path(path)
    for candidate in (target, Path(f"{target}.bak")):
        if candidate.exists():
            try:
                raw = candidate.read_text(encoding="utf-8")
                if raw.strip():
                    return json.loads(raw)
            except Exception:
                continue
    return default() if callable(default) else default


class StateDB:
    """Thread- and process-safe SQLite WAL state manager."""

    def __init__(self, db_path: Path | str = DEFAULT_DB_PATH) -> None:
        self.db_path = Path(db_path)
        self.db_path.parent.mkdir(parents=True, exist_ok=True)
        self._init_schema()
        self.prune_old_search_history(days=30)

    def connect(self) -> sqlite3.Connection:
        conn = sqlite3.connect(str(self.db_path), timeout=5.0)
        conn.row_factory = sqlite3.Row
        conn.execute("PRAGMA journal_mode=WAL;")
        conn.execute("PRAGMA busy_timeout=5000;")
        conn.execute("PRAGMA foreign_keys=ON;")
        return conn

    @contextlib.contextmanager
    def _tx(self) -> Iterator[sqlite3.Connection]:
        conn = self.connect()
        try:
            with conn:
                yield conn
        finally:
            conn.close()

    def _init_schema(self) -> None:
        with self._tx() as conn:
            conn.executescript(
                """
                CREATE TABLE IF NOT EXISTS daily_progress (
                    date_key TEXT NOT NULL,
                    account TEXT NOT NULL,
                    daily_activities_done INTEGER NOT NULL DEFAULT 0,
                    checkin_done INTEGER NOT NULL DEFAULT 0,
                    read_to_earn_done INTEGER NOT NULL DEFAULT 0,
                    visual_search_done INTEGER NOT NULL DEFAULT 0,
                    visual_search_attempts INTEGER NOT NULL DEFAULT 0,
                    edge_browsing_done INTEGER NOT NULL DEFAULT 0,
                    edge_browsing_minutes INTEGER DEFAULT 0,
                    rewards_app_done INTEGER NOT NULL DEFAULT 0,
                    rewards_app_attempts INTEGER NOT NULL DEFAULT 0,
                    pc_cur INTEGER NOT NULL DEFAULT 0,
                    pc_max INTEGER NOT NULL DEFAULT 90,
                    mobile_cur INTEGER NOT NULL DEFAULT 0,
                    mobile_max INTEGER NOT NULL DEFAULT 60,
                    last_points INTEGER NOT NULL DEFAULT 0,
                    bing_star_points INTEGER NOT NULL DEFAULT 0,
                    attempted_offers TEXT NOT NULL DEFAULT '[]',
                    attempted_quest_tasks TEXT NOT NULL DEFAULT '[]',
                    attempted_app_offers TEXT NOT NULL DEFAULT '[]',
                    updated_at TEXT NOT NULL,
                    PRIMARY KEY (date_key, account)
                );

                CREATE TABLE IF NOT EXISTS query_history (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    account TEXT NOT NULL,
                    query_text TEXT NOT NULL,
                    normalized_tokens TEXT NOT NULL,
                    topic TEXT NOT NULL DEFAULT 'general',
                    created_at TEXT NOT NULL
                );

                CREATE INDEX IF NOT EXISTS idx_query_history_account_id
                    ON query_history (account, id DESC);

                CREATE TABLE IF NOT EXISTS session_logs (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    account TEXT NOT NULL,
                    date_key TEXT NOT NULL,
                    phase TEXT NOT NULL,
                    status TEXT NOT NULL,
                    points_before INTEGER NOT NULL DEFAULT 0,
                    points_after INTEGER NOT NULL DEFAULT 0,
                    pc_completed INTEGER NOT NULL DEFAULT 0,
                    mobile_completed INTEGER NOT NULL DEFAULT 0,
                    bing_star_points INTEGER NOT NULL DEFAULT 0,
                    details TEXT NOT NULL DEFAULT '',
                    created_at TEXT NOT NULL
                );

                CREATE TABLE IF NOT EXISTS search_history (
                    query_norm TEXT PRIMARY KEY,
                    raw_query TEXT NOT NULL,
                    surface TEXT NOT NULL,
                    used_at TEXT NOT NULL
                );

                CREATE INDEX IF NOT EXISTS idx_search_history_used_at
                    ON search_history(used_at);

                CREATE TABLE IF NOT EXISTS used_vs_images (
                    sha256 TEXT PRIMARY KEY,
                    filename TEXT NOT NULL DEFAULT '',
                    used_date TEXT NOT NULL
                );
                """
            )
            cols = {str(r[1]) for r in conn.execute("PRAGMA table_info(daily_progress)").fetchall()}
            migrations = (
                ("visual_search_attempts", "INTEGER DEFAULT 0"),
                ("edge_browsing_minutes", "INTEGER DEFAULT 0"),
                ("rewards_app_done", "INTEGER DEFAULT 0"),
                ("rewards_app_attempts", "INTEGER DEFAULT 0"),
                ("attempted_app_offers", "TEXT DEFAULT '[]'"),
            )
            for col_name, col_def in migrations:
                if col_name not in cols:
                    conn.execute(f"ALTER TABLE daily_progress ADD COLUMN {col_name} {col_def}")
            conn.commit()

    def get_journal_mode(self) -> str:
        with self._tx() as conn:
            row = conn.execute("PRAGMA journal_mode;").fetchone()
            return str(row[0]).lower() if row else ""

    def ensure_daily_row(self, date_key: str, account: str = "default") -> dict[str, Any]:
        now_iso = datetime.datetime.now().isoformat()
        with self._tx() as conn:
            conn.execute(
                """
                INSERT OR IGNORE INTO daily_progress (date_key, account, updated_at)
                VALUES (?, ?, ?)
                """,
                (date_key, account, now_iso),
            )
            conn.commit()
        return self.get_daily_progress(date_key, account)

    def get_daily_progress(self, date_key: str, account: str = "default") -> dict[str, Any]:
        now_iso = datetime.datetime.now().isoformat()
        with self._tx() as conn:
            row = conn.execute(
                "SELECT * FROM daily_progress WHERE date_key = ? AND account = ?",
                (date_key, account),
            ).fetchone()
            if row is None:
                conn.execute(
                    "INSERT INTO daily_progress (date_key, account, updated_at) VALUES (?, ?, ?)",
                    (date_key, account, now_iso),
                )
                conn.commit()
                row = conn.execute(
                    "SELECT * FROM daily_progress WHERE date_key = ? AND account = ?",
                    (date_key, account),
                ).fetchone()
        data = dict(row)
        data["daily_activities_done"] = bool(data.get("daily_activities_done"))
        data["checkin_done"] = bool(data.get("checkin_done"))
        data["read_to_earn_done"] = bool(data.get("read_to_earn_done"))
        data["visual_search_done"] = bool(data.get("visual_search_done"))
        data["visual_search_attempts"] = max(0, int(data.get("visual_search_attempts") or 0))
        data["edge_browsing_done"] = bool(data.get("edge_browsing_done"))
        data["edge_browsing_minutes"] = max(0, int(data.get("edge_browsing_minutes") or 0))
        data["rewards_app_done"] = bool(data.get("rewards_app_done"))
        data["rewards_app_attempts"] = max(0, int(data.get("rewards_app_attempts") or 0))
        for list_col in ("attempted_offers", "attempted_quest_tasks", "attempted_app_offers"):
            try:
                parsed = json.loads(data.get(list_col) or "[]")
                data[list_col] = parsed if isinstance(parsed, list) else []
            except Exception:
                data[list_col] = []
        return data

    def get_last_known_points(self, account: str = "default") -> int:
        with self._tx() as conn:
            row = conn.execute(
                """
                SELECT last_points FROM daily_progress
                WHERE account = ? AND last_points > 0
                ORDER BY date_key DESC LIMIT 1
                """,
                (account,),
            ).fetchone()
            return int(row["last_points"]) if row else 0

    def update_daily_fields(self, date_key: str, account: str = "default", **fields: Any) -> dict[str, Any]:
        """Update specific whitelisted fields in daily_progress."""
        allowed_bool = {
            "daily_activities_done",
            "checkin_done",
            "read_to_earn_done",
            "visual_search_done",
            "edge_browsing_done",
        }
        allowed_int = {
            "visual_search_attempts",
            "pc_max",
            "mobile_max",
            "last_points",
        }
        self.ensure_daily_row(date_key, account)
        assignments: list[str] = []
        params: list[Any] = []

        for key, val in fields.items():
            if key in allowed_bool:
                assignments.append(f"{key} = ?")
                params.append(1 if val else 0)
            elif key in allowed_int:
                assignments.append(f"{key} = ?")
                params.append(max(0, int(val or 0)))
            elif key == "rewards_app_done":
                assignments.append("rewards_app_done = MAX(COALESCE(rewards_app_done, 0), ?)")
                params.append(1 if val else 0)
            elif key in (
                "pc_cur",
                "mobile_cur",
                "bing_star_points",
                "edge_browsing_minutes",
                "rewards_app_attempts",
            ):
                # Monotonic enforcement within the same date_key; ignore negative values (< 0)
                if val is not None:
                    parsed = int(val)
                    if parsed >= 0:
                        assignments.append(f"{key} = MAX(COALESCE({key}, 0), ?)")
                        params.append(parsed)
            elif key in ("attempted_offers", "attempted_quest_tasks"):
                assignments.append(f"{key} = ?")
                params.append(json.dumps(list(val or []), ensure_ascii=False))

        if "attempted_app_offers" in fields or assignments:
            with self._tx() as conn:
                if "attempted_app_offers" in fields:
                    raw_val = fields["attempted_app_offers"]
                    incoming = [raw_val] if isinstance(raw_val, str) else list(raw_val or [])
                    row = conn.execute(
                        "SELECT attempted_app_offers FROM daily_progress WHERE date_key = ? AND account = ?",
                        (date_key, account),
                    ).fetchone()
                    existing_raw = row["attempted_app_offers"] if row else "[]"
                    try:
                        existing_list = json.loads(existing_raw or "[]")
                        if not isinstance(existing_list, list):
                            existing_list = []
                    except Exception:
                        existing_list = []
                    merged: list[str] = []
                    seen: set[str] = set()
                    for item in [*existing_list, *incoming]:
                        if item is None:
                            continue
                        clean = str(item).strip()
                        if clean and clean not in seen:
                            seen.add(clean)
                            merged.append(clean)
                    assignments.append("attempted_app_offers = ?")
                    params.append(json.dumps(merged, ensure_ascii=False))

                if assignments:
                    assignments.append("updated_at = ?")
                    params.append(datetime.datetime.now().isoformat())
                    params.extend([date_key, account])
                    sql = f"UPDATE daily_progress SET {', '.join(assignments)} WHERE date_key = ? AND account = ?"
                    conn.execute(sql, params)
                    conn.commit()

        return self.get_daily_progress(date_key, account)

    def update_bing_star_monotonic(self, date_key: str, account: str, new_points: int) -> int:
        """Persist bing_star_points monotonically as MAX(old, new_points)."""
        self.ensure_daily_row(date_key, account)
        val = max(0, int(new_points or 0))
        now_iso = datetime.datetime.now().isoformat()
        with self._tx() as conn:
            conn.execute(
                """
                UPDATE daily_progress
                SET bing_star_points = MAX(bing_star_points, ?),
                    updated_at = ?
                WHERE date_key = ? AND account = ?
                """,
                (val, now_iso, date_key, account),
            )
            conn.commit()
            row = conn.execute(
                "SELECT bing_star_points FROM daily_progress WHERE date_key = ? AND account = ?",
                (date_key, account),
            ).fetchone()
            return int(row["bing_star_points"]) if row else val

    def increment_visual_search_attempts(
        self,
        date_key: str,
        account: str = "default",
        delta: int = 1,
    ) -> int:
        """Increment visual_search_attempts capped at MAX_VISUAL_SEARCH_ATTEMPTS_PER_DAY."""
        self.ensure_daily_row(date_key, account)
        inc = max(0, int(delta))
        now_iso = datetime.datetime.now().isoformat()
        with self._tx() as conn:
            conn.execute(
                """
                UPDATE daily_progress
                SET visual_search_attempts = MIN(?, COALESCE(visual_search_attempts, 0) + ?),
                    updated_at = ?
                WHERE date_key = ? AND account = ?
                """,
                (MAX_VISUAL_SEARCH_ATTEMPTS_PER_DAY, inc, now_iso, date_key, account),
            )
            conn.commit()
            row = conn.execute(
                "SELECT visual_search_attempts FROM daily_progress WHERE date_key = ? AND account = ?",
                (date_key, account),
            ).fetchone()
            return int(row["visual_search_attempts"]) if row else 0

    def is_vs_image_used(self, sha256: str) -> bool:
        """Return True if the given SHA-256 image fingerprint has already been used."""
        digest = str(sha256 or "").strip().lower()
        if not digest:
            return False
        with self._tx() as conn:
            row = conn.execute(
                "SELECT 1 FROM used_vs_images WHERE sha256 = ? LIMIT 1",
                (digest,),
            ).fetchone()
            return row is not None

    def mark_vs_image_used(self, sha256: str, filename: str, date_key: str) -> None:
        """Record a successfully used Visual Search image SHA-256 in used_vs_images."""
        digest = str(sha256 or "").strip().lower()
        if not digest:
            return
        clean_name = str(filename or "").strip()
        clean_date = str(date_key or datetime.date.today().isoformat()).strip()
        with self._tx() as conn:
            conn.execute(
                """
                INSERT OR REPLACE INTO used_vs_images (sha256, filename, used_date)
                VALUES (?, ?, ?)
                """,
                (digest, clean_name, clean_date),
            )
            conn.commit()

    def increment_rewards_app_attempts(
        self,
        date_key: str,
        account: str = "default",
        delta: int = 1,
    ) -> int:
        """Increment rewards_app_attempts capped at MAX_REWARDS_APP_ATTEMPTS_PER_DAY."""
        self.ensure_daily_row(date_key, account)
        inc = max(0, int(delta))
        now_iso = datetime.datetime.now().isoformat()
        with self._tx() as conn:
            conn.execute(
                """
                UPDATE daily_progress
                SET rewards_app_attempts = MIN(?, COALESCE(rewards_app_attempts, 0) + ?),
                    updated_at = ?
                WHERE date_key = ? AND account = ?
                """,
                (MAX_REWARDS_APP_ATTEMPTS_PER_DAY, inc, now_iso, date_key, account),
            )
            conn.commit()
            row = conn.execute(
                "SELECT rewards_app_attempts FROM daily_progress WHERE date_key = ? AND account = ?",
                (date_key, account),
            ).fetchone()
            return int(row["rewards_app_attempts"]) if row else 0

    def append_attempted_items(
        self,
        date_key: str,
        account: str,
        offers: Optional[list[str]] = None,
        quest_tasks: Optional[list[str]] = None,
    ) -> None:
        prog = self.get_daily_progress(date_key, account)
        cur_offers = [normalize_offer_title(x) for x in prog["attempted_offers"] if normalize_offer_title(x)]
        for o in offers or []:
            norm = normalize_offer_title(o)
            if norm and norm not in cur_offers:
                cur_offers.append(norm)

        cur_quests = [str(x).strip() for x in prog["attempted_quest_tasks"] if str(x).strip()]
        for qt in quest_tasks or []:
            clean = str(qt).strip()
            if clean and clean not in cur_quests:
                cur_quests.append(clean)

        self.update_daily_fields(
            date_key,
            account,
            attempted_offers=cur_offers,
            attempted_quest_tasks=cur_quests,
        )

    def add_query_history(
        self,
        account: str,
        query_text: str,
        normalized_tokens: list[str],
        topic: str = "general",
    ) -> None:
        clean = str(query_text or "").strip()
        if not clean:
            return
        now_iso = datetime.datetime.now().isoformat()
        with self._tx() as conn:
            conn.execute(
                """
                INSERT INTO query_history (account, query_text, normalized_tokens, topic, created_at)
                VALUES (?, ?, ?, ?, ?)
                """,
                (account, clean, json.dumps(normalized_tokens, ensure_ascii=False), topic, now_iso),
            )
            conn.commit()

    @staticmethod
    def normalize_query(query: str) -> str:
        """Lowercase, strip excess punctuation, and collapse consecutive spaces."""
        text = unicodedata.normalize("NFC", str(query or "")).lower()
        text = re.sub(r"[^\w\s]|_", " ", text)
        return re.sub(r"\s+", " ", text).strip()

    @staticmethod
    def _is_before_cutoff(
        raw_ts: str,
        cutoff_naive: datetime.datetime,
        cutoff_aware: datetime.datetime,
    ) -> bool:
        s = str(raw_ts or "").strip()
        if not s:
            return True
        norm_s = s[:-1] + "+00:00" if s.endswith("Z") else s
        try:
            dt = datetime.datetime.fromisoformat(norm_s)
            if dt.tzinfo is None:
                return dt < cutoff_naive
            return dt < cutoff_aware
        except ValueError:
            return s < cutoff_naive.isoformat()

    def prune_old_search_history(self, days: int = 30) -> int:
        """Delete search_history entries older than `days` days."""
        keep_days = max(0, int(days))
        cutoff_naive = datetime.datetime.now() - datetime.timedelta(days=keep_days)
        cutoff_aware = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(days=keep_days)
        with self._tx() as conn:
            rows = conn.execute("SELECT query_norm, used_at FROM search_history").fetchall()
            expired = [
                (str(r["query_norm"]),)
                for r in rows
                if self._is_before_cutoff(str(r["used_at"]), cutoff_naive, cutoff_aware)
            ]
            if not expired:
                return 0
            conn.executemany("DELETE FROM search_history WHERE query_norm = ?", expired)
            conn.commit()
            return len(expired)

    def get_recent_queries(self, days: int = 30) -> set[str]:
        """Return set of normalized queries used within the last `days` days."""
        window_days = max(0, int(days))
        cutoff_naive = datetime.datetime.now() - datetime.timedelta(days=window_days)
        cutoff_aware = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(days=window_days)
        with self._tx() as conn:
            rows = conn.execute("SELECT query_norm, used_at FROM search_history").fetchall()
        return {
            str(r["query_norm"])
            for r in rows
            if str(r["query_norm"]) and not self._is_before_cutoff(str(r["used_at"]), cutoff_naive, cutoff_aware)
        }

    def get_recent_raw_queries(self, days: int = 1, limit: int = 30) -> list[str]:
        """Return recent raw queries from search_history for topic-similarity checks."""
        window_days = max(0, int(days))
        cutoff_naive = datetime.datetime.now() - datetime.timedelta(days=window_days)
        cutoff_aware = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(days=window_days)
        with self._tx() as conn:
            rows = conn.execute(
                "SELECT raw_query, used_at FROM search_history ORDER BY used_at DESC"
            ).fetchall()
        out: list[str] = []
        for r in rows:
            if not self._is_before_cutoff(str(r["used_at"]), cutoff_naive, cutoff_aware):
                raw = str(r["raw_query"] or "").strip()
                if raw:
                    out.append(raw)
                    if len(out) >= max(1, int(limit)):
                        break
        return out

    def record_used_queries(self, queries: list[str], surface: str) -> None:
        """Persist executed search queries into search_history."""
        if not queries:
            return
        clean_surface = str(surface or "pc").strip().lower() or "pc"
        now_iso = datetime.datetime.now().isoformat()
        rows: list[tuple[str, str, str, str]] = []
        for raw in queries:
            raw_str = str(raw or "").strip()
            if not raw_str:
                continue
            norm = self.normalize_query(raw_str)
            if not norm:
                continue
            rows.append((norm, raw_str, clean_surface, now_iso))
        if not rows:
            return
        with self._tx() as conn:
            conn.executemany(
                """
                INSERT OR REPLACE INTO search_history (query_norm, raw_query, surface, used_at)
                VALUES (?, ?, ?, ?)
                """,
                rows,
            )
            conn.commit()

    def get_recent_query_history(self, account: str = "default", limit: int = 15) -> list[str]:
        with self._tx() as conn:
            rows = conn.execute(
                """
                SELECT query_text FROM query_history
                WHERE account = ?
                ORDER BY id DESC
                LIMIT ?
                """,
                (account, max(1, int(limit))),
            ).fetchall()
        return [str(r["query_text"]) for r in rows]

    def log_session(
        self,
        account: str,
        date_key: str,
        phase: str,
        status: str,
        points_before: int = 0,
        points_after: int = 0,
        pc_completed: int = 0,
        mobile_completed: int = 0,
        bing_star_points: int = 0,
        details: str = "",
    ) -> None:
        now_iso = datetime.datetime.now().isoformat()
        with self._tx() as conn:
            conn.execute(
                """
                INSERT INTO session_logs (
                    account, date_key, phase, status,
                    points_before, points_after,
                    pc_completed, mobile_completed,
                    bing_star_points, details, created_at
                )
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                """,
                (
                    account,
                    date_key,
                    phase,
                    status,
                    int(points_before or 0),
                    int(points_after or 0),
                    int(pc_completed or 0),
                    int(mobile_completed or 0),
                    int(bing_star_points or 0),
                    str(details or ""),
                    now_iso,
                ),
            )
            conn.commit()

    def seed_from_legacy_json_if_empty(
        self,
        date_key: str,
        account: str = "default",
        data_dir: Path | str = DEFAULT_DATA_DIR,
    ) -> None:
        """
        One-time read-only migration from legacy Phase 8.6 JSON files into SQLite WAL
        without deleting or altering legacy profile/token files.
        """
        data_root = Path(data_dir)
        with self._tx() as conn:
            existing_row = conn.execute(
                "SELECT date_key FROM daily_progress WHERE date_key = ? AND account = ?",
                (date_key, account),
            ).fetchone()
            qh_count = conn.execute(
                "SELECT COUNT(*) FROM query_history WHERE account = ?",
                (account,),
            ).fetchone()[0]

        if existing_row is None:
            daily_file = data_root / f"daily_state_{account}.json"
            ledger_file = data_root / f"points_ledger_{account}.json"
            daily_json = safe_read_json(daily_file, default={}) or {}
            ledger_json = safe_read_json(ledger_file, default={}) or {}

            last_pts = 0
            try:
                last_pts = int(ledger_json.get("total_points", 0) or 0)
            except (TypeError, ValueError):
                last_pts = 0

            row_date = daily_json.get("date") or daily_json.get("completed_date")
            self.ensure_daily_row(date_key, account)
            updates: dict[str, Any] = {"last_points": last_pts}
            if row_date == date_key:
                updates.update(
                    {
                        "daily_activities_done": bool(daily_json.get("daily_activities_done") or daily_json.get("daily_activities_completed")),
                        "checkin_done": bool(daily_json.get("mobile_checkin_done")),
                        "read_to_earn_done": bool(daily_json.get("read_to_earn_done")),
                        "visual_search_attempts": int(daily_json.get("visual_search_attempts_today", 0) or 0),
                        "edge_browsing_done": bool(daily_json.get("edge_browsing_done")),
                        "edge_browsing_minutes": (
                            30
                            if daily_json.get("edge_browsing_done")
                            else min(30, int(daily_json.get("edge_browsing_seconds", 0) or 0) // 60)
                        ),
                        "bing_star_points": int(daily_json.get("bing_star_points", 0) or 0),
                        "attempted_offers": list(daily_json.get("attempted_offers") or []),
                        "attempted_quest_tasks": list(daily_json.get("attempted_quest_tasks") or []),
                    }
                )
            self.update_daily_fields(date_key, account, **updates)

        if qh_count == 0:
            hist_file = data_root / "searched_history.json"
            hist = safe_read_json(hist_file, default=[])
            if isinstance(hist, list):
                for kw in hist[-30:]:
                    clean_kw = str(kw or "").strip()
                    if clean_kw:
                        tokens = re.findall(r"\w+", clean_kw.lower())
                        self.add_query_history(account, clean_kw, tokens, topic="legacy")
