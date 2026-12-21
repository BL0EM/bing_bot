"""Unit tests for 30-day search_history deduplication, RSS headline planner, 2-step chains, and result ingestion."""

from __future__ import annotations

import contextlib
import datetime
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

ROOT_DIR = Path(__file__).resolve().parent.parent
if str(ROOT_DIR) not in sys.path:
    sys.path.insert(0, str(ROOT_DIR))

from core import planner
from core.query_engine import is_too_similar
from core.state_db import StateDB, atomic_write_json


SAMPLE_VNEXPRESS_RSS = """<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>VnExpress - Tin mới nhất</title>
    <item><title>Giá vàng nhẫn hôm nay tăng vọt lập đỉnh mới - VnExpress</title></item>
    <item><title>"Apple ra mắt chip M4 mới cho dòng máy tính bảng" - Tuổi Trẻ Online</title></item>
    <item><title>Bão số 9 tiến nhanh vào khu vực giữa Biển Đông gây mưa lớn diện rộng</title></item>
    <item><title>Tuyển Việt Nam chuẩn bị lực lượng cho vòng loại giải châu Á</title></item>
    <item><title>Phát hiện loài sinh vật biển mới tại vùng nước sâu Thái Bình Dương</title></item>
    <item><title>Ngân hàng Nhà nước điều hành tỷ giá trung tâm ổn định đầu tuần</title></item>
  </channel>
</rss>
"""


class TestSearchHistoryAndRSSPlanner(unittest.TestCase):
    def setUp(self) -> None:
        self._tmpdir = tempfile.TemporaryDirectory()
        self.tmp_path = Path(self._tmpdir.name)
        self.db_path = self.tmp_path / "rewards.db"

    def tearDown(self) -> None:
        self._tmpdir.cleanup()

    def test_normalize_query_punctuation_and_whitespace(self) -> None:
        q1 = "  Thời tiết,   Hà Nội - hôm nay?! "
        q2 = "thời tiết hà nội hôm nay"
        q3 = "Giá vàng SJC (hôm nay): tăng mạnh!"
        self.assertEqual(StateDB.normalize_query(q1), q2)
        self.assertEqual(StateDB.normalize_query(q3), "giá vàng sjc hôm nay tăng mạnh")

    def test_search_history_table_record_get_and_prune_30_days(self) -> None:
        db = StateDB(self.db_path)

        # Verify schema exists
        with contextlib.closing(db.connect()) as conn, conn:
            row = conn.execute(
                "SELECT name FROM sqlite_master WHERE type='table' AND name='search_history'"
            ).fetchone()
            self.assertIsNotNone(row)

        db.record_used_queries(
            ["  Thời tiết Hà Nội hôm nay?! ", "Giá vàng SJC mới nhất"],
            surface="pc",
        )
        recent = db.get_recent_queries(days=30)
        self.assertIsInstance(recent, set)
        self.assertIn("thời tiết hà nội hôm nay", recent)
        self.assertIn("giá vàng sjc mới nhất", recent)

        # Insert an expired record (35 days ago) and a still-valid record (10 days ago)
        old_ts = (datetime.datetime.now() - datetime.timedelta(days=35)).isoformat()
        valid_ts = (datetime.datetime.now() - datetime.timedelta(days=10)).isoformat()
        with contextlib.closing(db.connect()) as conn, conn:
            conn.execute(
                "INSERT INTO search_history (query_norm, raw_query, surface, used_at) VALUES (?, ?, ?, ?)",
                ("tin cũ quá 30 ngày", "Tin cũ quá 30 ngày", "mobile", old_ts),
            )
            conn.execute(
                "INSERT INTO search_history (query_norm, raw_query, surface, used_at) VALUES (?, ?, ?, ?)",
                ("tin mới trong 10 ngày", "Tin mới trong 10 ngày", "mobile", valid_ts),
            )
            conn.commit()

        # Re-initializing StateDB must auto-prune entries older than 30 days
        db2 = StateDB(self.db_path)
        recent_after = db2.get_recent_queries(days=30)
        self.assertNotIn("tin cũ quá 30 ngày", recent_after)
        self.assertIn("tin mới trong 10 ngày", recent_after)
        self.assertIn("thời tiết hà nội hôm nay", recent_after)

        # Explicit prune check returns 0 when nothing else is expired
        self.assertEqual(db2.prune_old_search_history(days=30), 0)

    def test_rss_parsing_cleaning_and_6h_cache(self) -> None:
        parsed = planner._parse_rss_headlines(SAMPLE_VNEXPRESS_RSS)
        self.assertEqual(len(parsed), 6)

        cleaned = [planner._clean_rss_headline(h) for h in parsed]
        self.assertTrue(all(cleaned))
        for q in cleaned:
            words = q.split()
            self.assertGreaterEqual(len(words), 4)
            self.assertLessEqual(len(words), 9)
            self.assertNotIn("VnExpress", q)
            self.assertNotIn("Tuổi Trẻ", q)

        class _FakeResp(io.BytesIO):
            def __enter__(self):
                return self

            def __exit__(self, *args):
                self.close()

        with patch.object(
            planner.urllib.request,
            "urlopen",
            return_value=_FakeResp(SAMPLE_VNEXPRESS_RSS.encode("utf-8")),
        ) as mock_open:
            first = planner._fetch_live_vn_headlines(
                data_dir=self.tmp_path,
                feeds=("https://example.com/rss.xml",),
            )
            self.assertEqual(len(first), 6)
            self.assertEqual(mock_open.call_count, 1)

            cache_file = self.tmp_path / "rss_cache.json"
            self.assertTrue(cache_file.exists())
            cache_data = json.loads(cache_file.read_text(encoding="utf-8"))
            self.assertIn("fetched_at", cache_data)

            # Second call within 6h TTL must use rss_cache.json without hitting network
            second = planner._fetch_live_vn_headlines(
                data_dir=self.tmp_path,
                feeds=("https://example.com/rss.xml",),
            )
            self.assertEqual(second, first)
            self.assertEqual(mock_open.call_count, 1)

    def test_two_step_chain_30d_dedup_and_pc_mobile_separation(self) -> None:
        db = StateDB(self.db_path)
        headlines = planner._parse_rss_headlines(SAMPLE_VNEXPRESS_RSS)

        # Pre-mark one headline as already searched in last 30 days
        blocked_clean = planner._clean_rss_headline(headlines[0])
        db.record_used_queries([blocked_clean], surface="pc")

        pc_q, mob_q = planner.generate_queries_for_plan(
            pc_count=3,
            mob_count=3,
            db=db,
            account="default",
            data_dir=self.tmp_path,
            headlines=headlines,
        )

        self.assertEqual(len(pc_q), 3)
        self.assertEqual(len(mob_q), 3)

        # Blocked headline must not appear
        blocked_norm = StateDB.normalize_query(blocked_clean)
        all_norms = [StateDB.normalize_query(q) for q in pc_q + mob_q]
        self.assertNotIn(blocked_norm, all_norms)
        self.assertEqual(len(set(all_norms)), 6)

        # PC and Mobile must never overlap or share topic similarity
        for mq in mob_q:
            self.assertFalse(
                is_too_similar(mq, pc_q, threshold=0.35),
                f"Mobile query {mq!r} overlaps with PC queries {pc_q!r}",
            )

        # Verify 2-step chain formed within PC (first 2 queries share subject)
        self.assertTrue(
            is_too_similar(pc_q[1], [pc_q[0]], threshold=0.25)
            or StateDB.normalize_query(pc_q[0]) in StateDB.normalize_query(pc_q[1]),
            f"Expected 2-step contextual chain in {pc_q[:2]!r}",
        )

    def test_evergreen_fallback_when_rss_unavailable(self) -> None:
        db = StateDB(self.db_path)
        with patch.object(planner, "_fetch_live_vn_headlines", return_value=[]):
            pc_q, mob_q = planner.generate_queries_for_plan(
                pc_count=3,
                mob_count=3,
                db=db,
                account="default",
                data_dir=self.tmp_path,
            )
        self.assertEqual(len(pc_q), 3)
        self.assertEqual(len(mob_q), 3)
        self.assertEqual(len({StateDB.normalize_query(q) for q in pc_q + mob_q}), 6)
        for mq in mob_q:
            self.assertFalse(is_too_similar(mq, pc_q, threshold=0.35))

    def test_ingest_worker_result_records_only_executed_slice(self) -> None:
        db = StateDB(self.db_path)
        atomic_write_json(
            self.tmp_path / "batch_plan.json",
            {
                "schema_version": "1.0",
                "account": "default",
                "pc_queries": ["câu tìm kiếm pc một", "câu tìm kiếm pc hai", "câu tìm kiếm pc ba"],
                "mobile_queries": ["câu tìm kiếm mobile một", "câu tìm kiếm mobile hai"],
                "known_points_before": 1000,
            },
        )
        atomic_write_json(
            self.tmp_path / "worker_result.json",
            {
                "schema_version": "1.0",
                "account": "default",
                "status": "partial",
                "pc_completed": 2,
                "mobile_completed": 1,
                "pc_cur": 6,
                "pc_max": 90,
                "mobile_cur": 3,
                "mobile_max": 60,
                "points_before": 1000,
                "points_after": 1009,
            },
        )

        rc = planner.ingest_worker_result(account="default", exit_on_cooldown=False, data_dir=self.tmp_path)
        self.assertEqual(rc, 0)

        recent = db.get_recent_queries(days=30)
        self.assertIn("câu tìm kiếm pc một", recent)
        self.assertIn("câu tìm kiếm pc hai", recent)
        self.assertNotIn("câu tìm kiếm pc ba", recent)
        self.assertIn("câu tìm kiếm mobile một", recent)
        self.assertNotIn("câu tìm kiếm mobile hai", recent)


if __name__ == "__main__":
    unittest.main()
