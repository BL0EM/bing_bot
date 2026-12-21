"""Unit tests for Rewards App desktop sweep state persistence, planner, and result ingester."""

from __future__ import annotations

import asyncio
import contextlib
import datetime
import io
import json
import sqlite3
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import AsyncMock, patch

ROOT_DIR = Path(__file__).resolve().parent.parent
if str(ROOT_DIR) not in sys.path:
    sys.path.insert(0, str(ROOT_DIR))

from PIL import Image

from core import planner
from core.state_db import (
    MAX_REWARDS_APP_ATTEMPTS_PER_DAY,
    MAX_VISUAL_SEARCH_ATTEMPTS_PER_DAY,
    StateDB,
    atomic_write_json,
)


def _base_all_done_prog() -> dict:
    return {
        "pc_cur": 90,
        "pc_max": 90,
        "mobile_cur": 60,
        "mobile_max": 60,
        "daily_activities_done": True,
        "checkin_done": True,
        "read_to_earn_done": True,
        "visual_search_done": True,
        "edge_browsing_done": True,
        "edge_browsing_minutes": 30,
        "rewards_app_done": False,
        "rewards_app_attempts": 0,
    }


class TestRewardsAppPlanner(unittest.TestCase):
    def setUp(self) -> None:
        self._tmpdir = tempfile.TemporaryDirectory()
        self.tmp_path = Path(self._tmpdir.name)
        self.db_path = self.tmp_path / "rewards.db"
        self.today = datetime.date.today().isoformat()

    def tearDown(self) -> None:
        self._tmpdir.cleanup()

    def test_auto_alter_table_migration_on_legacy_db(self) -> None:
        # Simulate pre-migration DB missing edge_browsing_minutes and the 3 rewards_app columns
        conn = sqlite3.connect(str(self.db_path))
        conn.executescript(
            """
            CREATE TABLE daily_progress (
                date_key TEXT NOT NULL,
                account TEXT NOT NULL,
                daily_activities_done INTEGER NOT NULL DEFAULT 0,
                checkin_done INTEGER NOT NULL DEFAULT 0,
                read_to_earn_done INTEGER NOT NULL DEFAULT 0,
                visual_search_done INTEGER NOT NULL DEFAULT 0,
                visual_search_attempts INTEGER NOT NULL DEFAULT 0,
                edge_browsing_done INTEGER NOT NULL DEFAULT 0,
                pc_cur INTEGER NOT NULL DEFAULT 0,
                pc_max INTEGER NOT NULL DEFAULT 90,
                mobile_cur INTEGER NOT NULL DEFAULT 0,
                mobile_max INTEGER NOT NULL DEFAULT 60,
                last_points INTEGER NOT NULL DEFAULT 0,
                bing_star_points INTEGER NOT NULL DEFAULT 0,
                attempted_offers TEXT NOT NULL DEFAULT '[]',
                attempted_quest_tasks TEXT NOT NULL DEFAULT '[]',
                updated_at TEXT NOT NULL,
                PRIMARY KEY (date_key, account)
            );
            """
        )
        conn.execute(
            "INSERT INTO daily_progress (date_key, account, pc_cur, updated_at) VALUES (?, ?, ?, ?)",
            (self.today, "default", 30, "2026-01-01T00:00:00"),
        )
        conn.commit()
        conn.close()

        db = StateDB(self.db_path)
        with contextlib.closing(db.connect()) as c:
            cols = {str(r[1]) for r in c.execute("PRAGMA table_info(daily_progress)").fetchall()}
        self.assertIn("edge_browsing_minutes", cols)
        self.assertIn("rewards_app_done", cols)
        self.assertIn("rewards_app_attempts", cols)
        self.assertIn("attempted_app_offers", cols)

        prog = db.get_daily_progress(self.today, "default")
        self.assertEqual(prog["pc_cur"], 30)
        self.assertIs(prog["rewards_app_done"], False)
        self.assertEqual(prog["rewards_app_attempts"], 0)
        self.assertEqual(prog["attempted_app_offers"], [])

    def test_monotonic_updates_attempts_cap_and_json_merge(self) -> None:
        db = StateDB(self.db_path)

        # Monotonic rewards_app_done & rewards_app_attempts
        prog = db.update_daily_fields(
            self.today,
            "default",
            rewards_app_done=True,
            rewards_app_attempts=1,
            attempted_app_offers=["  Offer A  ", "", "   ", None, "quest::q1::task 1", "Offer A"],
        )
        self.assertIs(prog["rewards_app_done"], True)
        self.assertEqual(prog["rewards_app_attempts"], 1)
        self.assertEqual(prog["attempted_app_offers"], ["Offer A", "quest::q1::task 1"])

        # Attempting to regress done=False, attempts=0 or -5, and merging new offers
        prog2 = db.update_daily_fields(
            self.today,
            "default",
            rewards_app_done=False,
            rewards_app_attempts=0,
            attempted_app_offers=["quest::q1::task 1", "  Offer B  "],
        )
        self.assertIs(prog2["rewards_app_done"], True)
        self.assertEqual(prog2["rewards_app_attempts"], 1)
        self.assertEqual(
            prog2["attempted_app_offers"],
            ["Offer A", "quest::q1::task 1", "Offer B"],
        )

        # Negative attempts ignored, empty list does not overwrite existing offers
        prog3 = db.update_daily_fields(
            self.today,
            "default",
            rewards_app_attempts=-3,
            attempted_app_offers=[],
        )
        self.assertEqual(prog3["rewards_app_attempts"], 1)
        self.assertEqual(
            prog3["attempted_app_offers"],
            ["Offer A", "quest::q1::task 1", "Offer B"],
        )

        # increment_rewards_app_attempts caps at MAX_REWARDS_APP_ATTEMPTS_PER_DAY (2)
        self.assertEqual(db.increment_rewards_app_attempts(self.today, "default", 1), 2)
        self.assertEqual(db.increment_rewards_app_attempts(self.today, "default", 1), MAX_REWARDS_APP_ATTEMPTS_PER_DAY)

    def test_is_daily_all_done_conditions(self) -> None:
        prog = _base_all_done_prog()
        self.assertFalse(planner.is_daily_all_done(prog))

        # Complete via rewards_app_done=True
        prog_done = dict(prog, rewards_app_done=True)
        self.assertTrue(planner.is_daily_all_done(prog_done))

        # Complete via reaching MAX_REWARDS_APP_ATTEMPTS_PER_DAY
        prog_max_attempts = dict(prog, rewards_app_done=False, rewards_app_attempts=MAX_REWARDS_APP_ATTEMPTS_PER_DAY)
        self.assertTrue(planner.is_daily_all_done(prog_max_attempts))

        # Still False if another task is incomplete even when rewards_app_done is True
        prog_missing_pc = dict(prog_done, pc_cur=87)
        self.assertFalse(planner.is_daily_all_done(prog_missing_pc))

    def test_build_batch_plan_rewards_app_flags_and_gating(self) -> None:
        db = StateDB(self.db_path)
        db.update_daily_fields(
            self.today,
            "default",
            pc_cur=90,
            pc_max=90,
            mobile_cur=60,
            mobile_max=60,
            daily_activities_done=True,
            checkin_done=True,
            read_to_earn_done=True,
            visual_search_done=True,
            edge_browsing_done=True,
            edge_browsing_minutes=30,
            rewards_app_done=False,
            rewards_app_attempts=1,
            attempted_app_offers=["existing offer"],
        )

        fake_api_summary = {
            "found_pc": True,
            "pc_cur": 90,
            "pc_max": 90,
            "found_mobile": True,
            "mobile_cur": 60,
            "mobile_max": 60,
            "balance": 5000,
        }

        buf = io.StringIO()
        with (
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_api_summary)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
            contextlib.redirect_stdout(buf),
        ):
            plan = asyncio.run(
                planner.build_batch_plan(
                    account="default",
                    root_dir=self.tmp_path,
                    data_dir=self.tmp_path,
                )
            )

        self.assertTrue(plan["run_rewards_app"])
        self.assertTrue(plan["has_browser_tasks"])
        self.assertEqual(plan["rewards_app_aumid"], planner.DEFAULT_REWARDS_APP_AUMID)
        self.assertEqual(plan["rewards_app_cdp_url"], planner.DEFAULT_REWARDS_APP_CDP_URL)
        self.assertEqual(plan["attempted_app_offers"], ["existing offer"])
        self.assertIn("rewards_app=True", buf.getvalue())

        with contextlib.closing(db.connect()) as c:
            row = c.execute(
                "SELECT details FROM session_logs WHERE phase='api-and-plan' ORDER BY id DESC LIMIT 1"
            ).fetchone()
        self.assertIsNotNone(row)
        self.assertIn("rewards_app=True", row["details"])

        # Reaching MAX_REWARDS_APP_ATTEMPTS_PER_DAY disables run_rewards_app and has_browser_tasks
        db.increment_rewards_app_attempts(self.today, "default", 1)
        with (
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_api_summary)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
        ):
            plan2 = asyncio.run(
                planner.build_batch_plan(
                    account="default",
                    root_dir=self.tmp_path,
                    data_dir=self.tmp_path,
                )
            )
        self.assertFalse(plan2["run_rewards_app"])
        self.assertFalse(plan2["has_browser_tasks"])

    def test_ingest_worker_result_rewards_app_ran_and_points_merge(self) -> None:
        db = StateDB(self.db_path)
        db.update_daily_fields(
            self.today,
            "default",
            pc_cur=90,
            pc_max=90,
            mobile_cur=60,
            mobile_max=60,
            daily_activities_done=True,
            checkin_done=True,
            read_to_earn_done=True,
            visual_search_done=True,
            edge_browsing_done=True,
            edge_browsing_minutes=30,
            last_points=5000,
            attempted_app_offers=["initial offer"],
        )
        atomic_write_json(
            self.tmp_path / "batch_plan.json",
            {"schema_version": "1.0", "account": "default", "known_points_before": 5000},
        )
        atomic_write_json(
            self.tmp_path / "worker_result.json",
            {
                "schema_version": "1.0",
                "account": "default",
                "status": "ok",
                "pc_completed": 0,
                "mobile_completed": 0,
                "points_before": 5000,
                "points_after": 5010,
                "rewards_app_ran": True,
                "rewards_app_done": False,
                "attempted_app_offers_added": ["  dashboard card 1  ", "initial offer"],
                "rewards_app_points": 5045,
            },
        )

        buf1 = io.StringIO()
        with contextlib.redirect_stdout(buf1):
            rc1 = planner.ingest_worker_result(account="default", exit_on_cooldown=False, data_dir=self.tmp_path)
        self.assertEqual(rc1, 0)
        self.assertIn("| RewardsApp=pending", buf1.getvalue())

        prog1 = db.get_daily_progress(self.today, "default")
        self.assertEqual(prog1["rewards_app_attempts"], 1)
        self.assertFalse(prog1["rewards_app_done"])
        self.assertEqual(prog1["last_points"], 5045)
        self.assertEqual(prog1["attempted_app_offers"], ["initial offer", "dashboard card 1"])
        daily_status1 = json.loads((self.tmp_path / "daily_status.json").read_text(encoding="utf-8"))
        self.assertFalse(daily_status1["all_done"])

        # Second run marks rewards_app_done=True; rewards_app_points lower than points_after keeps points_after
        atomic_write_json(
            self.tmp_path / "worker_result.json",
            {
                "schema_version": "1.0",
                "account": "default",
                "status": "ok",
                "pc_completed": 0,
                "mobile_completed": 0,
                "points_before": 5045,
                "points_after": 5080,
                "rewards_app_ran": True,
                "rewards_app_done": True,
                "attempted_app_offers_added": ["quest::daily::step 1"],
                "rewards_app_points": 5045,
            },
        )
        buf2 = io.StringIO()
        with contextlib.redirect_stdout(buf2):
            rc2 = planner.ingest_worker_result(account="default", exit_on_cooldown=False, data_dir=self.tmp_path)
        self.assertEqual(rc2, 0)
        self.assertIn("| RewardsApp=done", buf2.getvalue())

        prog2 = db.get_daily_progress(self.today, "default")
        self.assertEqual(prog2["rewards_app_attempts"], 2)
        self.assertTrue(prog2["rewards_app_done"])
        self.assertEqual(prog2["last_points"], 5080)
        self.assertEqual(
            prog2["attempted_app_offers"],
            ["initial offer", "dashboard card 1", "quest::daily::step 1"],
        )
        daily_status2 = json.loads((self.tmp_path / "daily_status.json").read_text(encoding="utf-8"))
        self.assertTrue(daily_status2["all_done"])

    def test_ingest_worker_result_does_not_increment_when_not_ran(self) -> None:
        db = StateDB(self.db_path)
        db.update_daily_fields(
            self.today,
            "default",
            rewards_app_done=True,
            rewards_app_attempts=1,
            attempted_app_offers=["saved offer"],
        )
        atomic_write_json(
            self.tmp_path / "batch_plan.json",
            {"schema_version": "1.0", "account": "default", "known_points_before": 1000},
        )
        atomic_write_json(
            self.tmp_path / "worker_result.json",
            {
                "schema_version": "1.0",
                "account": "default",
                "status": "ok",
                "points_before": 1000,
                "points_after": 1000,
                "rewards_app_ran": False,
                "rewards_app_done": False,
                "attempted_app_offers_added": [],
                "rewards_app_points": 0,
            },
        )

        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            rc = planner.ingest_worker_result(account="default", exit_on_cooldown=False, data_dir=self.tmp_path)
        self.assertEqual(rc, 0)
        self.assertIn("| RewardsApp=done", buf.getvalue())

        prog = db.get_daily_progress(self.today, "default")
        self.assertEqual(prog["rewards_app_attempts"], 1)
        self.assertTrue(prog["rewards_app_done"])
        self.assertEqual(prog["attempted_app_offers"], ["saved offer"])

    def test_build_batch_plan_pc_and_mobile_query_counts(self) -> None:
        db = StateDB(self.db_path)
        db.update_daily_fields(
            self.today,
            "default",
            pc_cur=0,
            pc_max=90,
            mobile_cur=0,
            mobile_max=60,
            daily_activities_done=False,
            checkin_done=True,
            read_to_earn_done=True,
            visual_search_done=False,
            edge_browsing_done=True,
            edge_browsing_minutes=30,
            rewards_app_done=True,
        )

        # 1. Both pc_cur < pc_max and mobile_cur < mobile_max even when run_activities=True -> 3-4 each
        fake_both_open = {
            "found_pc": True,
            "pc_cur": 0,
            "pc_max": 90,
            "found_mobile": True,
            "mobile_cur": 0,
            "mobile_max": 60,
            "balance": 5000,
        }
        for _ in range(5):
            with (
                patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_both_open)),
                patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
            ):
                plan = asyncio.run(
                    planner.build_batch_plan(
                        account="default",
                        root_dir=self.tmp_path,
                        data_dir=self.tmp_path,
                    )
                )
            self.assertTrue(plan["run_activities"])
            self.assertTrue(3 <= len(plan["pc_queries"]) <= 4, f"pc_queries={len(plan['pc_queries'])}")
            self.assertTrue(3 <= len(plan["mobile_queries"]) <= 4, f"mobile_queries={len(plan['mobile_queries'])}")

        # 2. PC maxed, Mobile incomplete -> PC=0, Mobile=3-4
        fake_mobile_only = {
            "found_pc": True,
            "pc_cur": 90,
            "pc_max": 90,
            "found_mobile": True,
            "mobile_cur": 0,
            "mobile_max": 60,
            "balance": 5000,
        }
        with (
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_mobile_only)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
        ):
            plan_mob = asyncio.run(
                planner.build_batch_plan(
                    account="default",
                    root_dir=self.tmp_path,
                    data_dir=self.tmp_path,
                )
            )
        self.assertEqual(len(plan_mob["pc_queries"]), 0)
        self.assertTrue(3 <= len(plan_mob["mobile_queries"]) <= 4)

        # 3. Mobile maxed, PC incomplete -> PC=3-4, Mobile=0
        fake_pc_only = {
            "found_pc": True,
            "pc_cur": 0,
            "pc_max": 90,
            "found_mobile": True,
            "mobile_cur": 60,
            "mobile_max": 60,
            "balance": 5000,
        }
        with (
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_pc_only)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
        ):
            plan_pc = asyncio.run(
                planner.build_batch_plan(
                    account="default",
                    root_dir=self.tmp_path,
                    data_dir=self.tmp_path,
                )
            )
        self.assertTrue(3 <= len(plan_pc["pc_queries"]) <= 4)
        self.assertEqual(len(plan_pc["mobile_queries"]), 0)

        # 4. Near-cap remainder (87/90 and 57/60) -> 1 query each
        fake_near_cap = {
            "found_pc": True,
            "pc_cur": 87,
            "pc_max": 90,
            "found_mobile": True,
            "mobile_cur": 57,
            "mobile_max": 60,
            "balance": 5000,
        }
        with (
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_near_cap)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
        ):
            plan_cap = asyncio.run(
                planner.build_batch_plan(
                    account="default",
                    root_dir=self.tmp_path,
                    data_dir=self.tmp_path,
                )
            )
        self.assertEqual(len(plan_cap["pc_queries"]), 1)
        self.assertEqual(len(plan_cap["mobile_queries"]), 1)

    def test_visual_search_legacy_alter_table_migration(self) -> None:
        conn = sqlite3.connect(str(self.db_path))
        conn.executescript(
            """
            CREATE TABLE daily_progress (
                date_key TEXT NOT NULL,
                account TEXT NOT NULL,
                daily_activities_done INTEGER NOT NULL DEFAULT 0,
                checkin_done INTEGER NOT NULL DEFAULT 0,
                read_to_earn_done INTEGER NOT NULL DEFAULT 0,
                visual_search_done INTEGER NOT NULL DEFAULT 0,
                edge_browsing_done INTEGER NOT NULL DEFAULT 0,
                pc_cur INTEGER NOT NULL DEFAULT 0,
                pc_max INTEGER NOT NULL DEFAULT 90,
                mobile_cur INTEGER NOT NULL DEFAULT 0,
                mobile_max INTEGER NOT NULL DEFAULT 60,
                last_points INTEGER NOT NULL DEFAULT 0,
                bing_star_points INTEGER NOT NULL DEFAULT 0,
                attempted_offers TEXT NOT NULL DEFAULT '[]',
                attempted_quest_tasks TEXT NOT NULL DEFAULT '[]',
                updated_at TEXT NOT NULL,
                PRIMARY KEY (date_key, account)
            );
            """
        )
        conn.commit()
        conn.close()

        db = StateDB(self.db_path)
        with contextlib.closing(db.connect()) as c:
            cols = {str(r[1]) for r in c.execute("PRAGMA table_info(daily_progress)").fetchall()}
        self.assertIn("visual_search_attempts", cols)
        prog = db.get_daily_progress(self.today, "default")
        self.assertEqual(prog["visual_search_attempts"], 0)

    def test_build_batch_plan_visual_search_first_run_fallback_jpeg_and_cap(self) -> None:
        self.assertEqual(MAX_VISUAL_SEARCH_ATTEMPTS_PER_DAY, 2)
        db = StateDB(self.db_path)
        db.update_daily_fields(
            self.today,
            "default",
            pc_cur=90,
            pc_max=90,
            mobile_cur=60,
            mobile_max=60,
            daily_activities_done=True,
            checkin_done=True,
            read_to_earn_done=True,
            visual_search_done=False,
            visual_search_attempts=0,
            edge_browsing_done=True,
            edge_browsing_minutes=30,
            rewards_app_done=True,
        )

        fake_all_maxed = {
            "found_pc": True,
            "pc_cur": 90,
            "pc_max": 90,
            "found_mobile": True,
            "mobile_cur": 60,
            "mobile_max": 60,
            "balance": 5000,
        }

        # Seed a corrupted/undersized (< 1 KB) temp_vs_upload.jpg to verify regeneration
        tiny_vs = self.tmp_path / "temp_vs_upload.jpg"
        tiny_vs.write_bytes(b"tiny")

        with (
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_all_maxed)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
            patch.object(planner, "_download_bing_daily_vs_images", return_value=0),
        ):
            plan1 = asyncio.run(
                planner.build_batch_plan(
                    account="default",
                    root_dir=self.tmp_path,
                    data_dir=self.tmp_path,
                )
            )

        # 1. Unlocked on first run of the day, independent of activities/pc_search/edge_browsing
        self.assertTrue(plan1["visual_search"])
        self.assertTrue(plan1["run_visual_search"])
        self.assertTrue(plan1["has_browser_tasks"])
        img_path = Path(plan1["visual_search_image_path"])
        self.assertTrue(img_path.exists())
        self.assertGreaterEqual(img_path.stat().st_size, 1024)
        with Image.open(img_path) as im:
            self.assertEqual(im.format, "JPEG")
            self.assertEqual(im.size, (320, 320))

        # 2. Failed attempt (vs_ran=True, vs_done=False) increments attempts to 1; 2nd run still enabled
        atomic_write_json(
            self.tmp_path / "worker_result.json",
            {
                "schema_version": "1.0",
                "account": "default",
                "status": "ok",
                "points_before": 5000,
                "points_after": 5000,
                "vs_ran": True,
                "vs_done": False,
            },
        )
        self.assertEqual(
            planner.ingest_worker_result(account="default", exit_on_cooldown=False, data_dir=self.tmp_path),
            0,
        )
        prog1 = db.get_daily_progress(self.today, "default")
        self.assertEqual(prog1["visual_search_attempts"], 1)
        self.assertFalse(prog1["visual_search_done"])

        with (
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_all_maxed)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
        ):
            plan2 = asyncio.run(
                planner.build_batch_plan(
                    account="default",
                    root_dir=self.tmp_path,
                    data_dir=self.tmp_path,
                )
            )
        self.assertTrue(plan2["visual_search"])
        self.assertTrue(plan2["run_visual_search"])

        # 3. Second failed attempt reaches cap (2) -> planner stops scheduling visual_search
        atomic_write_json(
            self.tmp_path / "worker_result.json",
            {
                "schema_version": "1.0",
                "account": "default",
                "status": "ok",
                "points_before": 5000,
                "points_after": 5000,
                "vs_ran": True,
                "vs_done": False,
            },
        )
        self.assertEqual(
            planner.ingest_worker_result(account="default", exit_on_cooldown=False, data_dir=self.tmp_path),
            0,
        )
        prog2 = db.get_daily_progress(self.today, "default")
        self.assertEqual(prog2["visual_search_attempts"], 2)
        self.assertFalse(prog2["visual_search_done"])

        with (
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_all_maxed)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
        ):
            plan3 = asyncio.run(
                planner.build_batch_plan(
                    account="default",
                    root_dir=self.tmp_path,
                    data_dir=self.tmp_path,
                )
            )
        self.assertFalse(plan3["visual_search"])
        self.assertFalse(plan3["run_visual_search"])
        self.assertFalse(plan3["has_browser_tasks"])

        # 4. Separate account: vs_done=True persists visual_search_done=True and disables subsequent runs
        db.update_daily_fields(
            self.today,
            "acc_vs_done",
            pc_cur=90,
            pc_max=90,
            mobile_cur=60,
            mobile_max=60,
            daily_activities_done=True,
            checkin_done=True,
            read_to_earn_done=True,
            visual_search_done=False,
            visual_search_attempts=0,
            edge_browsing_done=True,
            edge_browsing_minutes=30,
            rewards_app_done=True,
        )
        atomic_write_json(
            self.tmp_path / "batch_plan.json",
            {"schema_version": "1.0", "account": "acc_vs_done", "known_points_before": 5000},
        )
        atomic_write_json(
            self.tmp_path / "worker_result.json",
            {
                "schema_version": "1.0",
                "account": "acc_vs_done",
                "status": "ok",
                "points_before": 5000,
                "points_after": 5020,
                "vs_ran": True,
                "vs_done": True,
            },
        )
        self.assertEqual(
            planner.ingest_worker_result(account="acc_vs_done", exit_on_cooldown=False, data_dir=self.tmp_path),
            0,
        )
        prog_done = db.get_daily_progress(self.today, "acc_vs_done")
        self.assertTrue(prog_done["visual_search_done"])
        self.assertEqual(prog_done["visual_search_attempts"], 1)

        with (
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_all_maxed)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
        ):
            plan_after_done = asyncio.run(
                planner.build_batch_plan(
                    account="acc_vs_done",
                    root_dir=self.tmp_path,
                    data_dir=self.tmp_path,
                )
            )
        self.assertFalse(plan_after_done["visual_search"])
        self.assertFalse(plan_after_done["run_visual_search"])
        self.assertFalse(plan_after_done["has_browser_tasks"])

    def test_vs_images_filter_removes_junk_and_used_sha256(self) -> None:
        import hashlib

        db = StateDB(self.db_path)
        vs_dir = self.tmp_path / "vs_images"
        vs_dir.mkdir(parents=True, exist_ok=True)

        def _make_jpeg_bytes(seed_color: tuple[int, int, int], size: tuple[int, int] = (480, 360)) -> bytes:
            img = Image.new("RGB", size)
            pixels = [
                ((seed_color[0] + x) % 256, (seed_color[1] + y) % 256, (seed_color[2] + x + y) % 256)
                for y in range(size[1])
                for x in range(size[0])
            ]
            img.putdata(pixels)
            buf = io.BytesIO()
            img.save(buf, format="JPEG", quality=92)
            return buf.getvalue()

        # 1. Invalid extension
        bad_ext = vs_dir / "notes.txt"
        bad_ext.write_bytes(b"hello" * 2000)

        # 2. Undersized (< 5 KB)
        tiny_jpg = vs_dir / "tiny.jpg"
        tiny_jpg.write_bytes(b"\xff\xd8\xff\xe0" + b"0" * 1024)

        # 3. Corrupt JPEG (>= 5 KB)
        corrupt_jpg = vs_dir / "corrupt.jpg"
        corrupt_jpg.write_bytes(b"not-a-valid-image" * 500)

        # 4. Already-used SHA-256 image
        used_bytes = _make_jpeg_bytes((10, 20, 30))
        self.assertGreaterEqual(len(used_bytes), 5120)
        used_sha = hashlib.sha256(used_bytes).hexdigest().lower()
        db.mark_vs_image_used(used_sha, "old_used.jpg", self.today)
        used_file = vs_dir / "old_used.jpg"
        used_file.write_bytes(used_bytes)

        # 5. Clean unused Bing image + clean unused user image (user image should be prioritized)
        bing_bytes = _make_jpeg_bytes((60, 120, 180))
        self.assertGreaterEqual(len(bing_bytes), 5120)
        bing_file = vs_dir / "bing_vs_0_abcd1234.jpg"
        bing_file.write_bytes(bing_bytes)

        user_bytes = _make_jpeg_bytes((200, 50, 90))
        self.assertGreaterEqual(len(user_bytes), 5120)
        user_file = vs_dir / "my_custom_photo.jpg"
        user_file.write_bytes(user_bytes)

        with patch.object(planner, "_download_bing_daily_vs_images", return_value=0):
            chosen = Path(
                planner.prepare_visual_search_image(state_db=db, root_dir=self.tmp_path, data_dir=self.tmp_path)
            )

        self.assertEqual(chosen, user_file.resolve())
        self.assertFalse(bad_ext.exists())
        self.assertFalse(tiny_jpg.exists())
        self.assertFalse(corrupt_jpg.exists())
        self.assertFalse(used_file.exists())
        self.assertTrue(bing_file.exists())
        self.assertTrue(user_file.exists())

    def test_ingest_worker_result_vs_image_cleanup_and_lock_behavior(self) -> None:
        import hashlib

        db = StateDB(self.db_path)
        vs_dir = self.tmp_path / "vs_images"
        vs_dir.mkdir(parents=True, exist_ok=True)

        img = Image.new("RGB", (480, 360))
        img.putdata([((x * 3) % 256, (y * 5) % 256, ((x + y) * 2) % 256) for y in range(360) for x in range(480)])
        buf = io.BytesIO()
        img.save(buf, format="JPEG", quality=92)
        img_bytes = buf.getvalue()
        self.assertGreaterEqual(len(img_bytes), 5120)
        img_sha = hashlib.sha256(img_bytes).hexdigest().lower()

        vs_img = vs_dir / "bing_vs_0_test1234.jpg"
        vs_img.write_bytes(img_bytes)

        db.update_daily_fields(
            self.today,
            "default",
            pc_cur=90,
            pc_max=90,
            mobile_cur=60,
            mobile_max=60,
            daily_activities_done=True,
            checkin_done=True,
            read_to_earn_done=True,
            visual_search_done=False,
            visual_search_attempts=0,
            edge_browsing_done=True,
            edge_browsing_minutes=30,
            rewards_app_done=True,
        )

        atomic_write_json(
            self.tmp_path / "batch_plan.json",
            {
                "schema_version": "1.0",
                "account": "default",
                "known_points_before": 5000,
                "vs_image_path": str(vs_img.resolve()),
                "visual_search_image_path": str(vs_img.resolve()),
            },
        )

        # Case 1: vs_done=False -> image is NOT deleted, used_vs_images is NOT updated, visual_search_done stays False
        atomic_write_json(
            self.tmp_path / "worker_result.json",
            {
                "schema_version": "1.0",
                "account": "default",
                "status": "ok",
                "points_before": 5000,
                "points_after": 5000,
                "vs_ran": True,
                "vs_done": False,
            },
        )
        self.assertEqual(
            planner.ingest_worker_result(account="default", exit_on_cooldown=False, data_dir=self.tmp_path),
            0,
        )
        prog_fail = db.get_daily_progress(self.today, "default")
        self.assertFalse(prog_fail["visual_search_done"])
        self.assertEqual(prog_fail["visual_search_attempts"], 1)
        self.assertTrue(vs_img.exists())
        self.assertFalse(db.is_vs_image_used(img_sha))

        # Case 2: vs_done=True -> image IS deleted, SHA-256 IS recorded in used_vs_images, visual_search_done=True
        atomic_write_json(
            self.tmp_path / "worker_result.json",
            {
                "schema_version": "1.0",
                "account": "default",
                "status": "ok",
                "points_before": 5000,
                "points_after": 5020,
                "vs_ran": True,
                "vs_done": True,
            },
        )
        self.assertEqual(
            planner.ingest_worker_result(account="default", exit_on_cooldown=False, data_dir=self.tmp_path),
            0,
        )
        prog_ok = db.get_daily_progress(self.today, "default")
        self.assertTrue(prog_ok["visual_search_done"])
        self.assertEqual(prog_ok["visual_search_attempts"], 2)
        self.assertFalse(vs_img.exists())
        self.assertTrue(db.is_vs_image_used(img_sha))


if __name__ == "__main__":
    unittest.main()
