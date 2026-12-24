"""Unit tests for core/config.py persistence, enable_* gating, and emergency mode in core/planner.py."""

from __future__ import annotations

import asyncio
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import AsyncMock, patch

ROOT_DIR = Path(__file__).resolve().parent.parent
if str(ROOT_DIR) not in sys.path:
    sys.path.insert(0, str(ROOT_DIR))

from core import planner
from core.config import default_config, load_config, save_config
from core.state_db import StateDB, atomic_write_json


class TestConfigAndEmergency(unittest.TestCase):
    def setUp(self) -> None:
        self._tmpdir = tempfile.TemporaryDirectory()
        self.tmp_path = Path(self._tmpdir.name)
        self.db_path = self.tmp_path / "rewards.db"
        self.today = __import__("datetime").date.today().isoformat()

    def tearDown(self) -> None:
        self._tmpdir.cleanup()

    def test_config_roundtrip_partial_merge_and_corrupt_recovery(self) -> None:
        # Missing -> creates default
        cfg = load_config(self.tmp_path)
        self.assertFalse(cfg["respect_running_apps"])
        self.assertTrue(all(not a["enabled"] for a in cfg["sleep_block_apps"]))

        # Round-trip save creates .bak
        cfg["auto_sleep_mode"] = "hibernate"
        cfg["auto_sleep_wait_sec"] = 30
        cfg["enable_edge_browsing"] = False
        cfg["sleep_block_apps"] = [{"exe": "Blender.exe", "enabled": True}]
        save_config(cfg, self.tmp_path)
        save_config(cfg, self.tmp_path)
        self.assertTrue((self.tmp_path / "config.json.bak").exists())

        reloaded = load_config(self.tmp_path)
        self.assertEqual(reloaded["auto_sleep_mode"], "hibernate")
        self.assertEqual(reloaded["auto_sleep_wait_sec"], 30)
        self.assertFalse(reloaded["enable_edge_browsing"])
        self.assertEqual(reloaded["sleep_block_apps"], [{"exe": "Blender.exe", "enabled": True}])

        # Corrupt main file -> quarantined & recovered from .bak
        (self.tmp_path / "config.json").write_text("{not valid json", encoding="utf-8")
        recovered = load_config(self.tmp_path)
        self.assertEqual(recovered["auto_sleep_mode"], "hibernate")
        corrupt_files = list(self.tmp_path.glob("config.json.corrupt.*"))
        self.assertTrue(len(corrupt_files) >= 1)

        # Partial JSON preserves saved values & fills missing defaults
        (self.tmp_path / "config.json").write_text(
            json.dumps({"active_start": "09:15", "enable_pc_search": False, "sleep_block_apps": []}),
            encoding="utf-8",
        )
        partial = load_config(self.tmp_path)
        self.assertEqual(partial["active_start"], "09:15")
        self.assertFalse(partial["enable_pc_search"])
        self.assertEqual(partial["sleep_block_apps"], [])
        self.assertEqual(partial["max_emergency_rounds"], 10)

    def test_planner_respects_enable_flags(self) -> None:
        cfg = default_config()
        cfg["enable_pc_search"] = False
        cfg["enable_mobile_search"] = False
        cfg["enable_visual_search"] = False
        cfg["enable_edge_browsing"] = False
        cfg["enable_rewards_app"] = False
        save_config(cfg, self.tmp_path)

        db = StateDB(self.db_path)
        db.update_daily_fields(
            self.today,
            "default",
            pc_cur=0,
            pc_max=90,
            mobile_cur=0,
            mobile_max=60,
            daily_activities_done=True,
            checkin_done=True,
            read_to_earn_done=True,
            visual_search_done=False,
            edge_browsing_minutes=0,
            rewards_app_done=False,
        )
        fake_api = {
            "found_pc": True,
            "pc_cur": 0,
            "pc_max": 90,
            "found_mobile": True,
            "mobile_cur": 0,
            "mobile_max": 60,
            "balance": 1000,
        }
        with (
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_api)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
        ):
            plan = asyncio.run(
                planner.build_batch_plan(account="default", root_dir=self.tmp_path, data_dir=self.tmp_path)
            )
        self.assertEqual(plan["pc_queries"], [])
        self.assertEqual(plan["mobile_queries"], [])
        self.assertFalse(plan["run_visual_search"])
        self.assertFalse(plan["run_edge_browsing"])
        self.assertFalse(plan["run_rewards_app"])
        self.assertFalse(plan["has_browser_tasks"])

    def test_planner_emergency_full_quota_and_drops_attempt_caps(self) -> None:
        db = StateDB(self.db_path)
        db.update_daily_fields(
            self.today,
            "default",
            pc_cur=0,
            pc_max=90,
            mobile_cur=0,
            mobile_max=60,
            daily_activities_done=True,
            checkin_done=True,
            read_to_earn_done=True,
            visual_search_done=False,
            visual_search_attempts=2,
            edge_browsing_minutes=15,
            rewards_app_done=False,
            rewards_app_attempts=2,
        )
        fake_api = {
            "found_pc": True,
            "pc_cur": 0,
            "pc_max": 90,
            "found_mobile": True,
            "mobile_cur": 0,
            "mobile_max": 60,
            "balance": 5000,
        }
        with (
            patch.dict(os.environ, {"MS_REWARDS_EMERGENCY": "1"}, clear=False),
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_api)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
            patch.object(planner, "_download_bing_daily_vs_images", return_value=0),
        ):
            plan = asyncio.run(
                planner.build_batch_plan(account="default", root_dir=self.tmp_path, data_dir=self.tmp_path)
            )
        self.assertTrue(plan["emergency"])
        self.assertFalse(plan["exit_on_cooldown"])
        self.assertEqual(len(plan["pc_queries"]), 30)
        self.assertEqual(len(plan["mobile_queries"]), 20)
        self.assertTrue(plan["run_visual_search"])
        self.assertTrue(plan["run_rewards_app"])
        self.assertTrue(plan["run_edge_browsing"])
        self.assertEqual(plan["edge_browsing_slice_sec"], 360)

        # In emergency mode, done=True still skips Visual Search and RewardsApp
        db.update_daily_fields(
            self.today,
            "default",
            visual_search_done=True,
            rewards_app_done=True,
        )
        with (
            patch.dict(os.environ, {"MS_REWARDS_EMERGENCY": "1"}, clear=False),
            patch.object(planner, "run_all_api_tasks", new=AsyncMock(return_value=fake_api)),
            patch.object(planner, "_fetch_live_vn_headlines", return_value=[]),
        ):
            plan2 = asyncio.run(
                planner.build_batch_plan(account="default", root_dir=self.tmp_path, data_dir=self.tmp_path)
            )
        self.assertFalse(plan2["run_visual_search"])
        self.assertFalse(plan2["run_rewards_app"])

    def test_ingester_no_exit_20_when_all_done_or_emergency(self) -> None:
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
            rewards_app_done=True,
            last_points=5000,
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
                "pc_completed": 1,
                "pc_cur": 90,
                "pc_max": 90,
                "mobile_cur": 60,
                "mobile_max": 60,
                "points_before": 5000,
                "points_after": 5000,
                "cooldown_detected": True,
            },
        )
        rc_done = planner.ingest_worker_result(account="default", exit_on_cooldown=True, data_dir=self.tmp_path)
        self.assertEqual(rc_done, 0)

        # Not all_done, but emergency=1 -> must return 0 instead of 20
        db.update_daily_fields(self.today, "default", visual_search_done=False)
        with patch.dict(os.environ, {"MS_REWARDS_EMERGENCY": "1"}, clear=False):
            rc_em = planner.ingest_worker_result(account="default", exit_on_cooldown=True, data_dir=self.tmp_path)
        self.assertEqual(rc_em, 0)


if __name__ == "__main__":
    unittest.main()
