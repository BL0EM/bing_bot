"""
Planner & Result Ingester for MS Rewards Bot (Phase 9.0 Polyglot).
Produces data/batch_plan.json (Contract 1) and consumes data/worker_result.json (Contract 2).
"""

from __future__ import annotations

import datetime
import hashlib
import html
import io
import json
import math
import os
import random
import re
import urllib.request
import xml.etree.ElementTree as ET
from pathlib import Path
from typing import Any, Optional

from PIL import Image, ImageOps

from core.api_tasks import run_all_api_tasks
from core.config import load_config
from core.query_engine import fetch_google_trends_candidates, is_too_similar, normalize_tokens
from core.state_db import (
    DEFAULT_DATA_DIR,
    MAX_REWARDS_APP_ATTEMPTS_PER_DAY,
    MAX_VISUAL_SEARCH_ATTEMPTS_PER_DAY,
    ROOT_DIR,
    StateDB,
    atomic_write_json,
    safe_read_json,
)

DEFAULT_REWARDS_APP_AUMID = "Microsoft.24183918CCDA_8wekyb3d8bbwe!MicrosoftRewards"
DEFAULT_REWARDS_APP_CDP_URL = "http://127.0.0.1:9229"
VS_IMAGES_DIR = DEFAULT_DATA_DIR / "vs_images"
VS_VALID_EXTS = frozenset({".jpg", ".jpeg", ".png", ".webp"})
VS_MIN_IMAGE_BYTES = 5120
BING_HP_ARCHIVE_URL = "https://www.bing.com/HPImageArchive.aspx?format=js&idx=0&n=4&mkt=en-US"

VN_RSS_FEEDS: tuple[str, ...] = (
    "https://vnexpress.net/rss/tin-moi-nhat.rss",
    "https://vnexpress.net/rss/khoa-hoc.rss",
    "https://vnexpress.net/rss/so-hoa.rss",
    "https://news.google.com/rss?hl=vi&gl=VN&ceid=VN:vi",
)

EXTERNAL_WORDS_JS_PATH = Path(r"d:\BienLon MS Rewards\words.js")
_EXTERNAL_WORDS_CACHE: Optional[list[str]] = None


def _load_external_words_js(words_path: Path = EXTERNAL_WORDS_JS_PATH) -> list[str]:
    """Load keyword list from external words.js (let words = ["...", ...])."""
    global _EXTERNAL_WORDS_CACHE
    if _EXTERNAL_WORDS_CACHE is not None and words_path == EXTERNAL_WORDS_JS_PATH:
        return list(_EXTERNAL_WORDS_CACHE)

    out: list[str] = []
    try:
        if words_path.exists() and words_path.is_file():
            raw = words_path.read_text(encoding="utf-8", errors="ignore")
            matches = re.findall(r'"((?:[^"\\]|\\.)+)"', raw)
            seen: set[str] = set()
            for m in matches:
                cleaned = m.replace('\\"', '"').replace("\\'", "'").strip()
                if len(cleaned) < 2 or len(cleaned) > 80:
                    continue
                norm = StateDB.normalize_query(cleaned)
                if norm and norm not in seen:
                    seen.add(norm)
                    out.append(cleaned)
    except Exception:
        pass

    if words_path == EXTERNAL_WORDS_JS_PATH:
        _EXTERNAL_WORDS_CACHE = list(out)
    return out

RSS_CACHE_TTL_SECONDS = 6 * 3600
RSS_FETCH_TIMEOUT_SECONDS = 5.0
RSS_USER_AGENT = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
    "(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0"
)

_KNOWN_PUBLISHER_SUFFIX_RE = re.compile(
    r"\s+[-–—|]\s+(?:"
    r"vnexpress|tuổi trẻ(?:\s+online)?|báo thanh niên|thanh niên|dân trí|"
    r"vietnamnet|vietnamplus|báo lao động|lao động|người lao động|cafef|"
    r"znews|zingnews|vtv(?:\.vn|\s+online)?|tiền phong|kênh 14|kenh14|24h|"
    r"sức khỏe\s*&\s*đời sống|vov(?:\.vn)?|báo mới|báo\s+[^|\-–—]+"
    r")\s*$",
    flags=re.IGNORECASE,
)
_GENERIC_PUBLISHER_SUFFIX_RE = re.compile(r"\s+[-–—|]\s+[^|\-–—]{2,35}$")
_DANGLING_TAIL_WORDS = frozenset({
    "của", "và", "với", "tại", "ở", "cho", "về", "để", "khi", "nếu",
    "mà", "là", "trong", "trên", "từ", "đến", "sau", "trước", "vì",
    "do", "nhưng", "hoặc", "hay", "bởi", "theo", "này", "đó", "những", "các",
})

_FOLLOWUP_TEMPLATES: tuple[tuple[str, str], ...] = (
    ("prefix", "chi tiết"),
    ("prefix", "cập nhật mới nhất"),
    ("prefix", "nguyên nhân"),
    ("prefix", "đánh giá"),
    ("prefix", "diễn biến mới"),
    ("prefix", "thông tin về"),
    ("suffix", "mới nhất"),
    ("suffix", "chi tiết"),
)

EVERGREEN_TOPIC_POOL: dict[str, list[str]] = {
    "tech": [
        "đánh giá hiệu năng chip apple m4 mới",
        "so sánh card đồ họa rtx 4070 và 4060",
        "cách chọn mua màn hình 4k làm việc",
        "trải nghiệm tai nghe chống ồn sony wh1000xm5",
        "tìm hiểu chuẩn kết nối wifi 7 mới",
        "đánh giá laptop văn phòng pin trâu 2026",
        "so sánh ổ cứng ssd nvme gen 4 và gen 5",
        "cách kiểm tra độ chai pin laptop windows",
        "mẹo tăng tốc máy tính windows 11 mượt mà",
        "đánh giá bàn phím cơ không dây keychron",
    ],
    "coding": [
        "mẹo tối ưu truy vấn sql server hiệu quả",
        "cách dùng docker compose cho dự án python",
        "hướng dẫn xử lý bất đồng bộ trong typescript",
        "cách viết unit test chuẩn trong golang",
        "kinh nghiệm thiết kế api rest bảo mật",
        "mẹo debug hiệu năng react hook nhanh",
        "cách cấu hình git rebase sạch lịch sử",
        "hướng dẫn tối ưu bộ nhớ trong python",
        "cách dùng sqlite wal mode đồng thời an toàn",
        "mẹo viết regular expression nhanh và dễ hiểu",
    ],
    "recipe": [
        "cách làm phở bò truyền thống chuẩn vị",
        "công thức nấu bún bò huế thơm ngon",
        "hướng dẫn làm nem rán giòn rụm tại nhà",
        "cách nấu canh chua cá lóc miền tây",
        "bí quyết kho thịt tàu mềm rục đậm vị",
        "mẹo nấu bò sốt vang mềm thơm",
        "cách làm chả cá lã vọng hà nội",
        "công thức pha nước chấm bún chả chuẩn",
        "hướng dẫn làm bánh xèo miền tây giòn",
        "cách nấu lẩu thái hải sản chua cay",
    ],
    "weather": [
        "dự báo thời tiết hà nội cuối tuần này",
        "nhiệt độ hôm nay tại thành phố hồ chí minh",
        "thời tiết đà nẵng ba ngày tới có mưa không",
        "dự báo không khí lạnh miền bắc tuần này",
        "thời tiết sa pa cuối tuần có sương mù",
        "nhiệt độ hiện tại tại nha trang khánh hòa",
        "dự báo thời tiết biển phú quốc hôm nay",
        "thời tiết đà lạt tuần này bao nhiêu độ",
        "dự báo mưa dông khu vực nam bộ hôm nay",
        "thời tiết huế đầu tuần có nắng không",
    ],
    "sports": [
        "lịch thi đấu ngoại hạng anh cuối tuần này",
        "bảng xếp hạng champions league vòng bảng mới nhất",
        "lịch thi đấu đội tuyển bóng đá việt nam",
        "kết quả giải quần vợt atp tour hôm nay",
        "lịch thi đấu cầu lông thế giới tuần này",
        "bảng xếp hạng giải bóng đá v league mới nhất",
        "tin chuyển nhượng bóng đá châu âu hôm nay",
        "lịch thi đấu giải bóng rổ nba tuần này",
        "kết quả giải đua xe công thức 1 mới nhất",
        "thống kê vua phá lưới ngoại hạng anh",
    ],
    "finance": [
        "giá vàng sjc trong nước cập nhật hôm nay",
        "tỷ giá ngoại tệ usd vietcombank mới nhất",
        "giá xăng dầu bán lẻ trong nước hôm nay",
        "cách tính lãi suất tiết kiệm ngân hàng online",
        "diễn biến chỉ số vn index phiên hôm nay",
        "tỷ giá đồng euro ngân hàng thương mại hôm nay",
        "kinh nghiệm lập quỹ dự phòng tài chính cá nhân",
        "so sánh lãi suất gửi tiết kiệm kỳ hạn 12 tháng",
        "cách theo dõi biến động giá vàng thế giới",
        "quy định mới về thuế thu nhập cá nhân",
    ],
    "travel": [
        "kinh nghiệm du lịch tự túc hội an tiết kiệm",
        "lịch trình khám phá ninh bình hai ngày một đêm",
        "địa điểm săn mây đẹp nhất tại hà giang",
        "quán ăn đặc sản ngon giá rẻ tại huế",
        "kinh nghiệm đi đảo phú quý mùa biển lặng",
        "lịch trình du lịch quy nhơn phú yên tự túc",
        "gợi ý homestay view đẹp ở mộc châu",
        "kinh nghiệm cắm trại cuối tuần gần hà nội",
        "địa điểm check in đẹp tại đà lạt mùa thu",
        "hướng dẫn di chuyển khám phá đảo cát bà",
    ],
}


def _parse_rss_headlines(xml_text: str) -> list[str]:
    """Parse RSS/Atom XML payload and return clean unescaped item titles."""
    if not xml_text or not xml_text.strip():
        return []
    try:
        root = ET.fromstring(xml_text)
    except ET.ParseError:
        return []

    titles: list[str] = []
    # Standard RSS <item><title>...</title></item>
    for item in root.findall(".//item"):
        title_el = item.find("title")
        if title_el is not None and title_el.text:
            raw = html.unescape(title_el.text).strip()
            if raw:
                titles.append(raw)
    if titles:
        return titles

    # Atom fallback <entry><title>...</title></entry>
    for entry in root.findall(".//{http://www.w3.org/2005/Atom}entry"):
        title_el = entry.find("{http://www.w3.org/2005/Atom}title")
        if title_el is not None and title_el.text:
            raw = html.unescape(title_el.text).strip()
            if raw:
                titles.append(raw)
    return titles


def _fetch_live_vn_headlines(
    data_dir: Path | str = DEFAULT_DATA_DIR,
    ttl_seconds: int = RSS_CACHE_TTL_SECONDS,
    feeds: tuple[str, ...] = VN_RSS_FEEDS,
    timeout: float = RSS_FETCH_TIMEOUT_SECONDS,
) -> list[str]:
    """
    Fetch Vietnamese news headlines via RSS (urllib + ElementTree, max 5s/feed)
    and cache them in data/rss_cache.json with a 6-hour TTL.
    """
    cache_path = Path(data_dir) / "rss_cache.json"
    now = datetime.datetime.now()
    cached = safe_read_json(cache_path, default={})
    stale_headlines: list[str] = []
    if isinstance(cached, dict):
        raw_list = cached.get("headlines")
        if isinstance(raw_list, list):
            stale_headlines = [str(h).strip() for h in raw_list if str(h).strip()]
        fetched_at_str = str(cached.get("fetched_at") or "").strip()
        if fetched_at_str and stale_headlines:
            try:
                fetched_dt = datetime.datetime.fromisoformat(fetched_at_str.replace("Z", "+00:00"))
                if fetched_dt.tzinfo is not None:
                    age_sec = (datetime.datetime.now(datetime.timezone.utc) - fetched_dt).total_seconds()
                else:
                    age_sec = (now - fetched_dt).total_seconds()
                if 0 <= age_sec < ttl_seconds:
                    return stale_headlines
            except ValueError:
                pass

    per_feed: list[list[str]] = []
    for url in feeds:
        try:
            req = urllib.request.Request(url, headers={"User-Agent": RSS_USER_AGENT})
            with urllib.request.urlopen(req, timeout=min(5.0, float(timeout))) as resp:
                raw_bytes = resp.read()
            xml_text = raw_bytes.decode("utf-8", errors="replace")
            parsed = _parse_rss_headlines(xml_text)
            if parsed:
                per_feed.append(parsed)
        except Exception:
            continue

    if not per_feed:
        return stale_headlines

    # Interleave headlines across feeds so all topics are represented evenly
    merged: list[str] = []
    seen_norms: set[str] = set()
    max_len = max(len(lst) for lst in per_feed)
    for idx in range(max_len):
        for lst in per_feed:
            if idx < len(lst):
                title = lst[idx]
                norm = StateDB.normalize_query(title)
                if norm and norm not in seen_norms:
                    seen_norms.add(norm)
                    merged.append(title)

    if merged:
        atomic_write_json(
            cache_path,
            {
                "fetched_at": now.isoformat(),
                "headlines": merged,
            },
        )
        return merged

    return stale_headlines


def _clean_rss_headline(headline: str) -> str:
    """
    Strip publisher suffixes and extra punctuation from an RSS headline,
    returning a natural 4-9 word search phrase (or '' if too short).
    """
    text = html.unescape(str(headline or "")).strip()
    if not text:
        return ""

    text = _KNOWN_PUBLISHER_SUFFIX_RE.sub("", text).strip()
    candidate_prefix = _GENERIC_PUBLISHER_SUFFIX_RE.sub("", text).strip()
    if candidate_prefix != text and len(candidate_prefix.split()) >= 4:
        text = candidate_prefix

    # Strip quotes, brackets, and excess punctuation while keeping Vietnamese characters & numbers
    text = re.sub(r"[\"'“”‘’«»()\[\]{}?!:;.,…•·—–|/\\~@#$%^&*+=<>-]+", " ", text)
    text = re.sub(r"\s+", " ", text).strip()

    words = text.split()
    if len(words) < 4:
        return ""

    if len(words) > 9:
        words = words[: random.randint(6, 9)]
        while len(words) > 4 and words[-1].lower() in _DANGLING_TAIL_WORDS:
            words.pop()

    if not (4 <= len(words) <= 9):
        return ""
    return " ".join(words)


def _build_followup_query(base_query: str, forbidden_norms: set[str]) -> Optional[str]:
    """Build a natural 2nd-step contextual follow-up query for the same topic."""
    words = base_query.split()
    if len(words) < 4:
        return None

    core_words = words[: min(len(words), 6)]
    while len(core_words) > 4 and core_words[-1].lower() in _DANGLING_TAIL_WORDS:
        core_words.pop()
    core = " ".join(core_words)
    base_norm = StateDB.normalize_query(base_query)
    first_word = core_words[0].lower()

    templates = list(_FOLLOWUP_TEMPLATES)
    random.shuffle(templates)
    for kind, phrase in templates:
        phrase_words = phrase.split()
        if kind == "prefix":
            if first_word == phrase_words[0].lower():
                continue
            cand_words = phrase_words + core_words
        else:
            if core_words[-1].lower() == phrase_words[-1].lower():
                continue
            cand_words = core_words + phrase_words

        if len(cand_words) > 9:
            cand_words = cand_words[:9]
            while len(cand_words) > 4 and cand_words[-1].lower() in _DANGLING_TAIL_WORDS:
                cand_words.pop()

        if len(cand_words) < 4:
            continue
        cand = " ".join(cand_words)
        cand_norm = StateDB.normalize_query(cand)
        if cand_norm and cand_norm != base_norm and cand_norm not in forbidden_norms:
            return cand
    return None


def _select_queries_for_surface(
    target_count: int,
    headline_queries: list[str],
    evergreen_items: list[tuple[str, str]],
    forbidden_norms: set[str],
    forbidden_topic_texts: list[str],
    preferred_excluded_categories: Optional[set[str]] = None,
) -> tuple[list[str], set[str]]:
    """
    Select `target_count` natural queries for one surface (PC or Mobile),
    preferring 2-step contextual chains from live RSS headlines when count >= 2,
    falling back to diverse evergreen topics, and enforcing 30-day & cross-surface uniqueness.
    """
    if target_count <= 0:
        return [], set()

    selected: list[str] = []
    used_categories: set[str] = set()
    local_topic_texts = list(forbidden_topic_texts)

    # 1. Primary source: live Vietnamese RSS headlines (with 2-step query chains when remaining >= 2)
    for hq in headline_queries:
        if len(selected) >= target_count:
            break
        hq_norm = StateDB.normalize_query(hq)
        if not hq_norm or hq_norm in forbidden_norms:
            continue
        if is_too_similar(hq, local_topic_texts, threshold=0.35):
            continue

        remaining = target_count - len(selected)
        if remaining >= 2:
            followup = _build_followup_query(hq, forbidden_norms | {hq_norm})
            if followup:
                f_norm = StateDB.normalize_query(followup)
                selected.append(hq)
                selected.append(followup)
                forbidden_norms.add(hq_norm)
                forbidden_norms.add(f_norm)
                local_topic_texts.append(hq)
                local_topic_texts.append(followup)
                continue

        selected.append(hq)
        forbidden_norms.add(hq_norm)
        local_topic_texts.append(hq)

    # 2. Fallback source: rich Evergreen Pool across distinct categories
    if len(selected) < target_count:
        excluded_cats = set(preferred_excluded_categories or set())
        # Pass A: prefer categories not used by the other surface or this surface yet
        # Pass B: allow any remaining evergreen items if still short
        for strict_cat_guard in (True, False):
            if len(selected) >= target_count:
                break
            for cat, eq in evergreen_items:
                if len(selected) >= target_count:
                    break
                if strict_cat_guard and (cat in excluded_cats or cat in used_categories):
                    continue
                eq_norm = StateDB.normalize_query(eq)
                if not eq_norm or eq_norm in forbidden_norms:
                    continue
                if is_too_similar(eq, local_topic_texts, threshold=0.35):
                    continue

                remaining = target_count - len(selected)
                if remaining >= 2:
                    followup = _build_followup_query(eq, forbidden_norms | {eq_norm})
                    if followup:
                        f_norm = StateDB.normalize_query(followup)
                        selected.append(eq)
                        selected.append(followup)
                        forbidden_norms.add(eq_norm)
                        forbidden_norms.add(f_norm)
                        local_topic_texts.append(eq)
                        local_topic_texts.append(followup)
                        used_categories.add(cat)
                        continue

                selected.append(eq)
                forbidden_norms.add(eq_norm)
                local_topic_texts.append(eq)
                used_categories.add(cat)

    # 3. Pass C fallback (mainly for emergency full-quota batches when RSS is empty/scarce):
    # synthesize distinct natural modifier variants so we reliably reach target_count.
    if len(selected) < target_count and evergreen_items:
        fallback_prefixes = (
            "hướng dẫn",
            "tổng hợp",
            "kinh nghiệm",
            "cập nhật",
            "review",
            "mẹo",
            "tìm hiểu",
            "so sánh",
            "thông tin",
            "bài viết",
        )
        for mod in fallback_prefixes:
            if len(selected) >= target_count:
                break
            for _, eq in evergreen_items:
                if len(selected) >= target_count:
                    break
                cand = f"{mod} {eq}".strip()
                cand_norm = StateDB.normalize_query(cand)
                if not cand_norm or cand_norm in forbidden_norms:
                    continue
                selected.append(cand)
                forbidden_norms.add(cand_norm)
                local_topic_texts.append(cand)

    return selected, used_categories


def generate_queries_for_plan(
    pc_count: int,
    mob_count: int,
    db: StateDB,
    account: str = "default",
    data_dir: Path | str = DEFAULT_DATA_DIR,
    headlines: Optional[list[str]] = None,
) -> tuple[list[str], list[str]]:
    """
    Generate non-repeating PC and Mobile query lists using live VN RSS headlines
    (2-step contextual chains when count >= 2), 30-day search_history dedup,
    strict PC/Mobile topic separation, and evergreen fallback pool.
    """
    forbidden_norms = set(db.get_recent_queries(days=30))
    # Also avoid repeating topics already searched earlier today or in legacy recent history
    forbidden_topic_texts: list[str] = list(db.get_recent_raw_queries(days=1, limit=30))
    for legacy_q in db.get_recent_query_history(account, limit=15):
        if legacy_q not in forbidden_topic_texts:
            forbidden_topic_texts.append(legacy_q)

    raw_headlines: list[str] = []
    if headlines is not None:
        raw_headlines = list(headlines)
    else:
        # Primary source 1: Google Trends RSS Việt Nam
        trends_pairs = fetch_google_trends_candidates(geo="VN", limit=15)
        trends_queries = [q for _, q in trends_pairs if q]
        random.shuffle(trends_queries)

        # Primary source 2: External words.js list (d:\BienLon MS Rewards\words.js)
        external_words = _load_external_words_js()
        if external_words:
            random.shuffle(external_words)
            # Mix Google Trends VN + sample from words.js
            sampled_words = external_words[:120]
            raw_headlines = trends_queries + sampled_words
        else:
            raw_headlines = trends_queries + _fetch_live_vn_headlines(data_dir=data_dir)

    cleaned_headlines: list[str] = []
    seen_clean: set[str] = set()
    for raw_h in raw_headlines:
        cleaned = _clean_rss_headline(raw_h) if headlines is not None else " ".join(str(raw_h or "").split()).strip()
        if not cleaned:
            continue
        norm = StateDB.normalize_query(cleaned)
        if norm and norm not in seen_clean:
            seen_clean.add(norm)
            cleaned_headlines.append(cleaned)
    random.shuffle(cleaned_headlines)

    evergreen_items: list[tuple[str, str]] = [
        (cat, q)
        for cat, queries in EVERGREEN_TOPIC_POOL.items()
        for q in queries
    ]
    random.shuffle(evergreen_items)

    pc_queries, pc_categories = _select_queries_for_surface(
        target_count=pc_count,
        headline_queries=cleaned_headlines,
        evergreen_items=evergreen_items,
        forbidden_norms=forbidden_norms,
        forbidden_topic_texts=forbidden_topic_texts,
        preferred_excluded_categories=None,
    )

    mob_forbidden_topics = list(forbidden_topic_texts) + list(pc_queries)
    mobile_queries, _ = _select_queries_for_surface(
        target_count=mob_count,
        headline_queries=cleaned_headlines,
        evergreen_items=evergreen_items,
        forbidden_norms=forbidden_norms,
        forbidden_topic_texts=mob_forbidden_topics,
        preferred_excluded_categories=pc_categories,
    )

    return pc_queries, mobile_queries


def _encode_clean_baseline_jpeg(img: Image.Image, quality: int) -> bytes:
    """Reconstruct RGB pixels to strip all EXIF/ICC metadata and encode baseline JPEG."""
    clean = Image.frombytes("RGB", img.size, img.tobytes())
    buf = io.BytesIO()
    clean.save(
        buf,
        format="JPEG",
        quality=quality,
        optimize=True,
        progressive=False,
        subsampling=2,
    )
    return buf.getvalue()


def _ensure_valid_visual_search_jpeg(out_path: Path, size: tuple[int, int] = (320, 320)) -> str:
    """Ensure a valid baseline JPEG (>= 1 KB) exists at out_path, generating a 320x320 image if missing/small."""
    out_path.parent.mkdir(parents=True, exist_ok=True)
    if out_path.exists() and out_path.is_file():
        try:
            if out_path.stat().st_size >= 1024:
                return str(out_path.resolve())
        except OSError:
            pass

    w, h = size
    img = Image.new("RGB", (w, h))
    pixels: list[tuple[int, int, int]] = []
    for y in range(h):
        for x in range(w):
            r = (40 + (x * 175) // max(1, w - 1) + ((x // 16 + y // 16) % 2) * 18) % 256
            g = (90 + (y * 140) // max(1, h - 1) + ((x * 3 + y) % 17)) % 256
            b = (160 + ((x + y) * 80) // max(1, w + h - 2)) % 256
            pixels.append((r, g, b))
    img.putdata(pixels)
    data = _encode_clean_baseline_jpeg(img, 88)
    out_path.write_bytes(data)
    print(
        f"[Planner] Generated fallback Visual Search JPEG: {out_path.name} "
        f"({w}x{h}, {len(data)/1024:.1f} KB)",
        flush=True,
    )
    return str(out_path.resolve())


def _sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest().lower()


def _is_valid_vs_image_bytes(raw: bytes) -> bool:
    if len(raw) < VS_MIN_IMAGE_BYTES:
        return False
    try:
        with Image.open(io.BytesIO(raw)) as im:
            im.verify()
        return True
    except Exception:
        return False


def _download_bing_daily_vs_images(vs_dir: Path, state_db: StateDB, count: int = 4) -> int:
    """Download lightweight 480x360 Bing daily images into vs_dir if not previously used."""
    saved = 0
    try:
        req = urllib.request.Request(BING_HP_ARCHIVE_URL, headers={"User-Agent": RSS_USER_AGENT})
        with urllib.request.urlopen(req, timeout=8.0) as resp:
            payload = json.loads(resp.read().decode("utf-8", errors="replace"))
        images = payload.get("images") if isinstance(payload, dict) else None
        if not isinstance(images, list):
            return 0

        for idx, item in enumerate(images[:count]):
            if not isinstance(item, dict):
                continue
            urlbase = str(item.get("urlbase") or "").strip()
            raw_url = str(item.get("url") or "").strip()
            if urlbase:
                img_url = f"https://www.bing.com{urlbase}_480x360.jpg"
            elif raw_url:
                base_url = raw_url if raw_url.startswith("http") else f"https://www.bing.com{raw_url}"
                img_url = re.sub(r"_\d+x\d+\.jpg", "_480x360.jpg", base_url, flags=re.IGNORECASE)
                if "_480x360.jpg" not in img_url.lower():
                    img_url = f"{img_url.rstrip('/')}_480x360.jpg"
            else:
                continue

            try:
                img_req = urllib.request.Request(img_url, headers={"User-Agent": RSS_USER_AGENT})
                with urllib.request.urlopen(img_req, timeout=8.0) as img_resp:
                    raw_bytes = img_resp.read()
                if not _is_valid_vs_image_bytes(raw_bytes):
                    continue
                sha = _sha256_bytes(raw_bytes)
                if state_db.is_vs_image_used(sha):
                    continue
                target_path = vs_dir / f"bing_vs_{idx}_{sha[:8]}.jpg"
                target_path.write_bytes(raw_bytes)
                saved += 1
            except Exception:
                continue
    except Exception as exc:
        print(f"[Planner] Failed to fetch Bing HPImageArchive ({exc})", flush=True)
    return saved


def _scan_and_clean_vs_images(vs_dir: Path, state_db: StateDB) -> list[Path]:
    """Filter out invalid, undersized (< 5 KB), corrupt, or already-used images from vs_dir."""
    clean: list[Path] = []
    for entry in sorted(vs_dir.iterdir(), key=lambda p: p.name.lower()):
        if not entry.is_file():
            continue
        if entry.suffix.lower() not in VS_VALID_EXTS:
            entry.unlink(missing_ok=True)
            continue
        try:
            raw = entry.read_bytes()
        except OSError:
            entry.unlink(missing_ok=True)
            continue
        if not _is_valid_vs_image_bytes(raw):
            entry.unlink(missing_ok=True)
            continue
        sha = _sha256_bytes(raw)
        if state_db.is_vs_image_used(sha):
            entry.unlink(missing_ok=True)
            continue
        clean.append(entry)
    return clean


def prepare_visual_search_image(
    state_db: Optional[StateDB] = None,
    root_dir: Path = ROOT_DIR,
    data_dir: Path = DEFAULT_DATA_DIR,
) -> str:
    """
    Maintain the rotating Visual Search image pool in data/vs_images/:
      1. Remove invalid extensions, corrupt/undersized (< 5 KB) files, and used SHA-256 images.
      2. Auto-download 4 lightweight Bing daily images if fewer than 2 clean images remain.
      3. Return absolute path of the first valid image (user-added images prioritized).
    """
    data_root = Path(data_dir)
    db = state_db if state_db is not None else StateDB(data_root / "rewards.db")
    vs_dir = data_root / "vs_images"
    vs_dir.mkdir(parents=True, exist_ok=True)

    clean_images = _scan_and_clean_vs_images(vs_dir, db)
    if len(clean_images) < 2:
        downloaded = _download_bing_daily_vs_images(vs_dir, db, count=4)
        if downloaded > 0:
            clean_images = _scan_and_clean_vs_images(vs_dir, db)

    if clean_images:
        user_images = [p for p in clean_images if not p.name.startswith("bing_vs_")]
        bing_images = [p for p in clean_images if p.name.startswith("bing_vs_")]
        ordered = sorted(user_images, key=lambda p: p.name.lower()) + sorted(
            bing_images, key=lambda p: p.name.lower()
        )
        chosen = ordered[0]
        print(
            f"[Planner] Selected Visual Search image from pool: {chosen.name} "
            f"({chosen.stat().st_size / 1024:.1f} KB, {len(clean_images)} remaining)",
            flush=True,
        )
        return str(chosen.resolve())

    out_path = data_root / "temp_vs_upload.jpg"
    return _ensure_valid_visual_search_jpeg(out_path)


def is_daily_all_done(
    prog: dict[str, Any],
    cfg: Optional[dict[str, Any]] = None,
    emergency: bool = False,
) -> bool:
    """Return True when all enabled daily MS Rewards tasks and search quotas are 100% complete."""
    enable_pc = bool(cfg.get("enable_pc_search", True)) if isinstance(cfg, dict) else True
    enable_mob = bool(cfg.get("enable_mobile_search", True)) if isinstance(cfg, dict) else True
    enable_vs = bool(cfg.get("enable_visual_search", True)) if isinstance(cfg, dict) else True
    enable_edge = bool(cfg.get("enable_edge_browsing", True)) if isinstance(cfg, dict) else True
    enable_app = bool(cfg.get("enable_rewards_app", True)) if isinstance(cfg, dict) else True

    pc_cur = int(prog.get("pc_cur") or 0)
    pc_max = int(prog.get("pc_max") or 90)
    if pc_max <= 0:
        pc_max = 90
    mob_cur = int(prog.get("mobile_cur") or 0)
    mob_max = int(prog.get("mobile_max") or 60)
    if mob_max <= 0:
        mob_max = 60
    edge_minutes = int(prog.get("edge_browsing_minutes") or 0)
    if emergency:
        rewards_app_ok = bool(prog.get("rewards_app_done"))
    else:
        rewards_app_ok = (
            bool(prog.get("rewards_app_done"))
            or int(prog.get("rewards_app_attempts") or 0) >= MAX_REWARDS_APP_ATTEMPTS_PER_DAY
        )
    return (
        ((not enable_pc) or pc_cur >= pc_max)
        and ((not enable_mob) or mob_cur >= mob_max)
        and bool(prog.get("daily_activities_done"))
        and bool(prog.get("checkin_done"))
        and bool(prog.get("read_to_earn_done"))
        and ((not enable_vs) or bool(prog.get("visual_search_done")))
        and ((not enable_edge) or edge_minutes >= 30 or bool(prog.get("edge_browsing_done")))
        and ((not enable_app) or rewards_app_ok)
    )


def write_daily_status(
    data_root: Path,
    date_key: str,
    prog: dict[str, Any],
    cfg: Optional[dict[str, Any]] = None,
    emergency: bool = False,
) -> dict[str, Any]:
    """Atomically write data/daily_status.json for the Go supervisor and native tray."""
    pc_max = int(prog.get("pc_max") or 90) or 90
    mob_max = int(prog.get("mobile_max") or 60) or 60
    attempted_offers = prog.get("attempted_offers") or []
    attempted_app_offers = prog.get("attempted_app_offers") or []
    payload: dict[str, Any] = {
        "date_key": date_key,
        "all_done": is_daily_all_done(prog, cfg=cfg, emergency=emergency),
        "updated_at": datetime.datetime.now().isoformat(),
        "points": int(prog.get("last_points") or 0),
        "pc_cur": int(prog.get("pc_cur") or 0),
        "pc_max": pc_max,
        "mobile_cur": int(prog.get("mobile_cur") or 0),
        "mobile_max": mob_max,
        "edge_browsing_minutes": max(0, int(prog.get("edge_browsing_minutes") or 0)),
        "visual_search_done": bool(prog.get("visual_search_done")),
        "rewards_app_done": bool(prog.get("rewards_app_done")),
        "attempted_offers_count": len(attempted_offers) if isinstance(attempted_offers, list) else 0,
        "attempted_app_offers_count": len(attempted_app_offers) if isinstance(attempted_app_offers, list) else 0,
    }
    atomic_write_json(data_root / "daily_status.json", payload)
    return payload


async def build_batch_plan(
    account: str = "default",
    exit_on_cooldown: bool = True,
    headless: bool = True,
    root_dir: Path = ROOT_DIR,
    data_dir: Path = DEFAULT_DATA_DIR,
) -> dict[str, Any]:
    """Run Tier-2 API tasks, read SQLite WAL state, and write data/batch_plan.json atomically."""
    clean_acc = (account or "default").strip() or "default"
    date_key = datetime.date.today().isoformat()
    data_root = Path(data_dir)
    cfg = load_config(data_root, create_if_missing=False)
    emergency = os.getenv("MS_REWARDS_EMERGENCY") == "1"

    enable_pc = bool(cfg.get("enable_pc_search", True))
    enable_mob = bool(cfg.get("enable_mobile_search", True))
    enable_vs = bool(cfg.get("enable_visual_search", True))
    enable_edge = bool(cfg.get("enable_edge_browsing", True))
    enable_app = bool(cfg.get("enable_rewards_app", True))

    db = StateDB(data_root / "rewards.db")
    db.seed_from_legacy_json_if_empty(date_key, clean_acc, data_dir=data_root)

    api_summary = await run_all_api_tasks(db, date_key, clean_acc, data_dir=data_root, country="vn")
    prog = db.get_daily_progress(date_key, clean_acc)

    pc_cur = int(api_summary.get("pc_cur") if api_summary.get("found_pc") else prog["pc_cur"])
    pc_max = int(api_summary.get("pc_max") if api_summary.get("found_pc") else prog["pc_max"]) or 90
    mob_cur = int(api_summary.get("mobile_cur") if api_summary.get("found_mobile") else prog["mobile_cur"])
    mob_max = int(api_summary.get("mobile_max") if api_summary.get("found_mobile") else prog["mobile_max"]) or 60

    pc_needed = math.ceil(max(0, pc_max - pc_cur) / 3.0)
    mob_needed = math.ceil(max(0, mob_max - mob_cur) / 3.0)

    run_activities = not bool(prog["daily_activities_done"])
    run_visual_search = (
        enable_vs
        and not bool(prog["visual_search_done"])
        and (emergency or int(prog["visual_search_attempts"]) < MAX_VISUAL_SEARCH_ATTEMPTS_PER_DAY)
    )
    vs_image_path: Optional[str] = None
    if run_visual_search:
        vs_image_path = prepare_visual_search_image(state_db=db, root_dir=root_dir, data_dir=data_root)
        candidate_vs = Path(vs_image_path) if vs_image_path else (data_root / "temp_vs_upload.jpg")
        if not candidate_vs.exists() or candidate_vs.stat().st_size < 1024:
            vs_image_path = _ensure_valid_visual_search_jpeg(candidate_vs)

    edge_browsing_minutes = max(0, int(prog.get("edge_browsing_minutes") or 0))
    run_edge_browsing = enable_edge and edge_browsing_minutes < 30
    edge_browsing_slice_sec = 360
    run_rewards_app = (
        enable_app
        and (not bool(prog.get("rewards_app_done")))
        and (emergency or int(prog.get("rewards_app_attempts") or 0) < MAX_REWARDS_APP_ATTEMPTS_PER_DAY)
    )

    # Normal Stateless Burst: 3-4 queries per surface.
    # Emergency mode: assign full remaining daily quota (up to 30 PC / 20 Mobile).
    if emergency:
        pc_count = min(30, pc_needed) if enable_pc else 0
        mob_count = min(20, mob_needed) if enable_mob else 0
    else:
        pc_count = min(random.randint(3, 4), pc_needed) if enable_pc else 0
        mob_count = min(random.randint(3, 4), mob_needed) if enable_mob else 0

    effective_exit_on_cooldown = False if emergency else bool(exit_on_cooldown)

    pc_queries, mobile_queries = generate_queries_for_plan(
        pc_count=pc_count,
        mob_count=mob_count,
        db=db,
        account=clean_acc,
        data_dir=data_root,
    )

    has_browser_tasks = bool(
        run_activities
        or run_visual_search
        or run_edge_browsing
        or run_rewards_app
        or pc_queries
        or mobile_queries
    )

    known_points = int(api_summary.get("balance") or prog["last_points"] or db.get_last_known_points(clean_acc) or 0)
    known_star = int(prog["bing_star_points"] or 0)

    profile_root = Path(root_dir) / "profiles" / clean_acc
    plan: dict[str, Any] = {
        "schema_version": "1.0",
        "generated_at": datetime.datetime.now().isoformat(),
        "date_key": date_key,
        "account": clean_acc,
        "profile_dir": str(profile_root),
        "desktop_profile_dir": str(profile_root / "desktop"),
        "mobile_profile_dir": str(profile_root / "mobile"),
        "headless": bool(headless),
        "exit_on_cooldown": effective_exit_on_cooldown,
        "emergency": emergency,
        "has_browser_tasks": has_browser_tasks,
        "run_activities": run_activities,
        "visual_search": run_visual_search,
        "run_visual_search": run_visual_search,
        "run_edge_browsing": run_edge_browsing,
        "edge_browsing_slice_sec": edge_browsing_slice_sec,
        "edge_browsing_minutes_before": edge_browsing_minutes,
        "run_rewards_app": run_rewards_app,
        "rewards_app_aumid": DEFAULT_REWARDS_APP_AUMID,
        "rewards_app_cdp_url": DEFAULT_REWARDS_APP_CDP_URL,
        "vs_image_path": vs_image_path,
        "visual_search_image_path": vs_image_path,
        "pc_queries": pc_queries,
        "mobile_queries": mobile_queries,
        "ctr_rate": 0.25,
        "dwell_ms_range": [3000, 5000],
        "known_points_before": known_points,
        "known_bing_star_before": known_star,
        "attempted_offers": list(prog.get("attempted_offers") or []),
        "attempted_quest_tasks": list(prog.get("attempted_quest_tasks") or []),
        "attempted_app_offers": list(prog.get("attempted_app_offers") or []),
        "api_summary": api_summary,
    }

    plan_path = data_root / "batch_plan.json"
    atomic_write_json(plan_path, plan)
    write_daily_status(data_root, date_key, prog, cfg=cfg, emergency=emergency)

    # Clear stale worker_result.json before worker runs
    result_path = data_root / "worker_result.json"
    if has_browser_tasks and result_path.exists():
        try:
            result_path.unlink()
        except Exception:
            pass

    db.log_session(
        account=clean_acc,
        date_key=date_key,
        phase="api-and-plan",
        status="ok",
        points_before=known_points,
        points_after=known_points,
        bing_star_points=known_star,
        details=(
            f"has_browser_tasks={has_browser_tasks}, pc={len(pc_queries)}, mob={len(mobile_queries)}, "
            f"vs={run_visual_search}, edge_browsing={run_edge_browsing} ({edge_browsing_minutes}/30), "
            f"rewards_app={run_rewards_app}"
        ),
    )
    print(
        f"[Planner] Plan ready: has_browser_tasks={has_browser_tasks} | "
        f"activities={run_activities} | visual_search={run_visual_search} | "
        f"edge_browsing={run_edge_browsing} ({edge_browsing_minutes}/30) | "
        f"rewards_app={run_rewards_app} | "
        f"PC={len(pc_queries)} ({pc_cur}/{pc_max}) | Mobile={len(mobile_queries)} ({mob_cur}/{mob_max})",
        flush=True,
    )
    return plan


def ingest_worker_result(
    account: str = "default",
    exit_on_cooldown: bool = True,
    data_dir: Path = DEFAULT_DATA_DIR,
) -> int:
    """
    Ingest data/worker_result.json into SQLite WAL and return Contract 3 exit code:
      0: ok / completed
      20: cooldown detected under Stateless Burst
      30: worker timeout
      1: system/worker error
    """
    clean_acc = (account or "default").strip() or "default"
    date_key = datetime.date.today().isoformat()
    data_root = Path(data_dir)
    cfg = load_config(data_root, create_if_missing=False)
    emergency = os.getenv("MS_REWARDS_EMERGENCY") == "1"
    db = StateDB(data_root / "rewards.db")
    plan = safe_read_json(data_root / "batch_plan.json", default={}) or {}
    result = safe_read_json(data_root / "worker_result.json", default=None)

    if not isinstance(result, dict):
        db.log_session(
            account=clean_acc,
            date_key=date_key,
            phase="ingest-result",
            status="error",
            details="Missing or unreadable data/worker_result.json",
        )
        print("[Ingester] Lỗi: Không tìm thấy data/worker_result.json.", flush=True)
        return 1

    status = str(result.get("status") or "error").lower()
    pc_used = [str(q).strip() for q in (result.get("pc_queries_used") or []) if str(q).strip()]
    mob_used = [str(q).strip() for q in (result.get("mobile_queries_used") or []) if str(q).strip()]
    for q in pc_used:
        db.add_query_history(clean_acc, q, normalize_tokens(q), topic="pc_search")
    for q in mob_used:
        db.add_query_history(clean_acc, q, normalize_tokens(q), topic="mobile_search")

    if result.get("vs_ran") or result.get("visual_search_attempted"):
        db.increment_visual_search_attempts(date_key, clean_acc, 1)

    rewards_app_ran = bool(result.get("rewards_app_ran"))
    rewards_app_done_result = bool(result.get("rewards_app_done"))
    attempted_app_offers_added = list(result.get("attempted_app_offers_added") or [])
    rewards_app_points = max(0, int(result.get("rewards_app_points") or 0))
    if rewards_app_ran:
        db.increment_rewards_app_attempts(date_key, clean_acc, 1)

    prog_before = db.get_daily_progress(date_key, clean_acc)
    pts_before = int(result.get("points_before") or plan.get("known_points_before") or prog_before["last_points"] or 0)
    pts_after = int(result.get("points_after") or 0)
    if pts_after <= 0:
        pts_after = pts_before
    if rewards_app_points > pts_after:
        pts_after = rewards_app_points

    star_after = db.update_bing_star_monotonic(date_key, clean_acc, int(result.get("bing_star_points") or 0))

    pc_completed = max(0, int(result.get("pc_completed") or len(pc_used)))
    mob_completed = max(0, int(result.get("mobile_completed") or len(mob_used)))

    plan_pc_queries = [str(q).strip() for q in (plan.get("pc_queries") or []) if str(q).strip()]
    plan_mob_queries = [str(q).strip() for q in (plan.get("mobile_queries") or []) if str(q).strip()]
    if pc_completed > 0:
        executed_pc = plan_pc_queries[:pc_completed] if plan_pc_queries else pc_used[:pc_completed]
        if executed_pc:
            db.record_used_queries(executed_pc, "pc")
    if mob_completed > 0:
        executed_mob = plan_mob_queries[:mob_completed] if plan_mob_queries else mob_used[:mob_completed]
        if executed_mob:
            db.record_used_queries(executed_mob, "mobile")

    old_pc = int(prog_before["pc_cur"] or 0)
    old_mob = int(prog_before["mobile_cur"] or 0)
    pc_max = int(result.get("pc_max") or prog_before["pc_max"] or 90)
    if pc_max <= 0:
        pc_max = 90
    mob_max = int(result.get("mobile_max") or prog_before["mobile_max"] or 60)
    if mob_max <= 0:
        mob_max = 60

    raw_pc = int(result["pc_cur"]) if result.get("pc_cur") is not None else -1
    raw_mob = int(result["mobile_cur"]) if result.get("mobile_cur") is not None else -1

    if raw_pc >= 0:
        pc_cur = max(old_pc, raw_pc)
        db_pc_cur = pc_cur
    else:
        pc_cur = max(old_pc, min(90, old_pc + pc_completed * 3))
        db_pc_cur = pc_cur if pc_completed > 0 else -1

    if raw_mob >= 0:
        mob_cur = max(old_mob, raw_mob)
        db_mob_cur = mob_cur
    else:
        mob_cur = max(old_mob, min(60, old_mob + mob_completed * 3))
        db_mob_cur = mob_cur if mob_completed > 0 else -1

    old_edge_min = max(0, int(prog_before.get("edge_browsing_minutes") or 0))
    raw_edge_min = (
        int(result["edge_browsing_minutes"])
        if result.get("edge_browsing_minutes") is not None
        else -1
    )
    if raw_edge_min >= 0:
        edge_min = max(old_edge_min, min(30, raw_edge_min))
        db_edge_min = edge_min
    else:
        edge_min = old_edge_min
        db_edge_min = -1

    vs_done_this_run = bool(result.get("vs_done") or result.get("visual_search_done"))
    if vs_done_this_run:
        used_vs_path_str = str(
            plan.get("vs_image_path") or plan.get("visual_search_image_path") or ""
        ).strip()
        if used_vs_path_str:
            used_vs_path = Path(used_vs_path_str)
            if used_vs_path.exists() and used_vs_path.is_file():
                try:
                    used_sha = _sha256_bytes(used_vs_path.read_bytes())
                    db.mark_vs_image_used(used_sha, used_vs_path.name, date_key)
                except Exception:
                    pass
                try:
                    used_vs_path.unlink(missing_ok=True)
                except Exception:
                    pass

    vs_done = bool(prog_before["visual_search_done"] or vs_done_this_run)
    edge_done = bool(
        prog_before["edge_browsing_done"]
        or result.get("edge_browsing_done")
        or edge_min >= 30
    )
    acts_done = bool(
        prog_before["daily_activities_done"]
        or (
            bool(result.get("activities_done"))
            and bool(prog_before["checkin_done"])
            and bool(prog_before["read_to_earn_done"])
        )
    )

    rewards_app_done = bool(prog_before.get("rewards_app_done") or rewards_app_done_result)
    rewards_app_attempts = max(0, int(prog_before.get("rewards_app_attempts") or 0))

    db.update_daily_fields(
        date_key,
        clean_acc,
        daily_activities_done=acts_done,
        visual_search_done=vs_done,
        edge_browsing_done=edge_done,
        edge_browsing_minutes=db_edge_min,
        rewards_app_done=rewards_app_done,
        rewards_app_attempts=rewards_app_attempts,
        attempted_app_offers=attempted_app_offers_added,
        pc_cur=db_pc_cur,
        pc_max=pc_max,
        mobile_cur=db_mob_cur,
        mobile_max=mob_max,
        last_points=pts_after,
    )
    db.append_attempted_items(
        date_key,
        clean_acc,
        offers=list(result.get("attempted_offers_added") or []),
        quest_tasks=list(result.get("attempted_quest_tasks_added") or []),
    )

    latest_prog = db.get_daily_progress(date_key, clean_acc)
    daily_status = write_daily_status(data_root, date_key, latest_prog, cfg=cfg, emergency=emergency)

    errors = list(result.get("errors") or [])

    db.log_session(
        account=clean_acc,
        date_key=date_key,
        phase="ingest-result",
        status=status,
        points_before=pts_before,
        points_after=pts_after,
        pc_completed=pc_completed,
        mobile_completed=mob_completed,
        bing_star_points=star_after,
        details="; ".join(str(e) for e in errors[:5]),
    )

    print(
        f"[Ingester] status={status} | Points: {pts_before} -> {pts_after} | "
        f"PC={pc_completed} ({pc_cur}/{pc_max}) | Mobile={mob_completed} ({mob_cur}/{mob_max}) | "
        f"BingStar={star_after} | VS_done={vs_done} | EdgeBrowsing={edge_min}/30 | "
        f"RewardsApp={'done' if rewards_app_done else 'pending'} | "
        f"all_done={daily_status['all_done']}",
        flush=True,
    )

    if status == "timeout":
        return 30

    if daily_status["all_done"]:
        return 0

    if emergency:
        return 0

    searches_ran = (pc_completed + mob_completed) > 0
    not_maxed = (pc_cur < pc_max) or (mob_cur < mob_max)
    cooldown_hit = bool(result.get("cooldown_detected")) or (
        searches_ran and not_maxed and pts_after <= pts_before
    )
    if exit_on_cooldown and cooldown_hit:
        print("[Ingester] [Stateless Burst] Chạm Cooldown -> thoát sạch mã 20.", flush=True)
        return 20

    if status == "error":
        return 1
    return 0
