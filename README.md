# Pocket Money Rewards / Công cụ kiếm tiền tiêu vặt

> **Bilingual README** — [English](#-english) | [Tiếng Việt](#-tiếng-việt)
>
> Upgraded fork of [nguyencongbaongoc/bing_bot](https://github.com/nguyencongbaongoc/bing_bot) with a **Cartoon Pastel 3D UI**, **macOS-style traffic lights**, **diagonal macOS Genie minimize effect**, **~120fps sub-pixel spring animations** on `rewards-tray.exe`, **15 built-in languages** (default: English), and the **Phase 9.0 Polyglot** automation pipeline.

<p align="center">
  <img src="docs/screenshots/app_ui.png" alt="Pocket Money Rewards UI" width="380" />
</p>

---

## 🇺🇸 English

### Key Upgrades vs. Original
- **Cartoon Pastel 3D UI (`app_web_server.py`)**
  - Redesigned interface (`#DFF6FF` → `#FFF8E7` → `#E6FFF3`) with crisp `#2B2D42` comic ink borders, bouncy damped-spring hover pill, and animated custom cursors across every button, toggle, and option row.
  - Native Windows 11 DWM pastel title bar theming (`DWMWA_CAPTION_COLOR`, `DWMWCP_ROUND`) preserving smooth drop shadow, anti-aliased rounded corners, Aero Snap, and native maximize/restore transitions.
  - Isolated UI browser profile with `F12`, `DevTools`, and browser context menu disabled.
- **Real Diagonal macOS Genie Minimize**
  - Captures the window once via `PrintWindow(PW_RENDERFULLCONTENT)` (no Chromium reflow/lag).
  - Warps the captured frame into a curved funnel aimed straight at the app's taskbar icon using `StretchBlt` with **`HALFTONE`**, `2px` horizontal strips, and **quintic smootherstep** easing.
  - Temporarily disables Windows' default minimize transition (`DWMWA_TRANSITIONS_FORCEDISABLED`) so no ghost window appears behind the funnel.
- **Dedicated Taskbar Identity**
  - Sets `PKEY_AppUserModel_ID`, display name, icon, and relaunch command via `SHGetPropertyStoreForWindow` so right-clicking the taskbar shows the app's own name and icon instead of Microsoft Edge.
- **Ultra-Smooth `rewards-tray.exe` (~120fps Sub-Pixel)**
  - Exact outer corner radius matched to Windows 11 `DWMWCP_ROUND` (8 DIPs).
  - Crisp `2px` bold `#2B2D42` hover outline + `2px` cartoon bottom shadow.
  - Sub-pixel SDF rendering (`drawGlassPillF`), background gradient cache (`bgCache`), `timeBeginPeriod(1)` only while animating (0% idle CPU), and sub-stepped spring physics (`stiffness = 400`, `damping = 24`).
- **15 Languages (Default: English, Synced with Tray)**
  - Instant `0ms` switching inside **Options → Interface Language**, automatically persisted to `data/ui_lang.txt` and live-synced to `rewards-tray.exe`:
    `English (default)` · `Tiếng Việt` · `ภาษาไทย` · `中文 (简体)` · `हिन्दी` · `Español` · `Français` · `العربية (RTL)` · `Português` · `Русский` · `日本語` · `한국어` · `Deutsch` · `Bahasa Indonesia` · `Italiano`
- **Phase 9.0 Polyglot Core Improvements**
  - Combines **Google Trends RSS** + local **`words.js`** keyword pool with 30-day SQLite deduplication and Jaccard filtering (`core/planner.py`).
  - Automatic **Microsoft Rewards Desktop App** discovery via Registry + CDP (`browser-worker/src/rewards_app.ts`), cleanly skipping if not installed.
  - Auto-loops until **PC `90/90` & Mobile `60/60`** are MAXed (`run_until_max.ps1`, `run_polyglot.bat`).

### Quick Start
1. **First-time setup:** double-click **`setup_all.bat`** (sets up Python `.venv`, builds `browser-worker`, and launches the UI).
2. **Daily use:** double-click **`run_tool.bat`** to start both **`rewards-tray.exe`** and the control panel.
3. Sign in once via **Sign In to Microsoft** (saved locally in `profiles/default/`).
4. Click **Start Earning Now** to run automatically until daily search targets are maxed.
5. Change language anytime in **Options → Interface Language** — both the app and tray update together.

*(CLI shortcuts: `run_polyglot.bat`, `run_polyglot.bat --debug`, `run_polyglot.bat --once`.)*

---

## 🇻🇳 Tiếng Việt

### Những nâng cấp nổi bật so với bản gốc
- **Giao diện Cartoon Pastel 3D (`app_web_server.py`)**
  - Thiết kế lại hoàn toàn (`#DFF6FF` → `#FFF8E7` → `#E6FFF3`), viền mực đậm `#2B2D42`, thanh trượt lò xo nảy mượt và con trỏ chuột hoạt hình đồng bộ trên mọi nút, công tắc và dòng tùy chọn.
  - Nhuộm thanh tiêu đề Windows 11 qua DWM (`DWMWA_CAPTION_COLOR`, `DWMWCP_ROUND`) giữ nguyên bóng đổ, bo góc mịn, Aero Snap và animation phóng to/thu nhỏ gốc.
  - Hồ sơ riêng, chặn `F12`, `DevTools` và menu chuột phải trình duyệt.
- **Hiệu ứng thu nhỏ macOS Genie chéo thật**
  - Chụp cửa sổ 1 lần bằng `PrintWindow(PW_RENDERFULLCONTENT)` — không resize Edge nên không giật/reflow.
  - Bẻ cong từng dải ngang `2px` bằng `StretchBlt` chế độ **`HALFTONE`** + đường cong **quintic smootherstep**, hút chéo thẳng vào đúng icon app trên Taskbar (tự tìm bằng `UIAutomationClient`).
  - Tạm tắt hiệu ứng thu nhỏ mặc định của Windows (`DWMWA_TRANSITIONS_FORCEDISABLED`) để không hiện cửa sổ bóng ma phía sau.
- **Định danh riêng trên Taskbar**
  - Gán `PKEY_AppUserModel_ID`, tên, icon và lệnh khởi chạy qua `SHGetPropertyStoreForWindow` để chuột phải trên Taskbar hiện đúng tên & icon app thay vì Microsoft Edge.
- **Khay hệ thống `rewards-tray.exe` siêu mượt (~120fps sub-pixel)**
  - Bo góc viền ngoài khớp sát `DWMWCP_ROUND` (8 DIPs) của Windows 11, không còn lòi nền ở 4 góc.
  - Khung đen đậm `#2B2D42` dày `2px` + bóng đáy `2px` bao quanh mục đang hover.
  - Vẽ sub-pixel (`drawGlassPillF`), cache nền (`bgCache`), `timeBeginPeriod(1)` theo refcount (**0% CPU khi nghỉ**), vật lý lò xo đồng bộ với app (`stiffness = 400`, `damping = 24`).
- **15 ngôn ngữ (Mặc định: Tiếng Anh, đồng bộ trực tiếp với Tray)**
  - Chuyển tức thì `0ms` trong **Tùy chọn → Ngôn ngữ giao diện**, lưu vào `data/ui_lang.txt` và đồng bộ sang `rewards-tray.exe`:
    `English (mặc định)` · `Tiếng Việt` · `ภาษาไทย` · `中文 (简体)` · `हिन्दी` · `Español` · `Français` · `العربية (RTL)` · `Português` · `Русский` · `日本語` · `한국어` · `Deutsch` · `Bahasa Indonesia` · `Italiano`
- **Nâng cấp lõi tự động hóa Phase 9.0 Polyglot**
  - Kết hợp **Google Trends RSS VN + `words.js`** (`core/planner.py`), lọc trùng 30 ngày SQLite + Jaccard.
  - Tự tìm & làm nhiệm vụ trên **Microsoft Rewards Desktop App** qua Registry + CDP (`browser-worker/src/rewards_app.ts`), tự bỏ qua nếu máy chưa cài.
  - Tự lặp tới khi đạt **MAX `90/90 PC` & `60/60 Mobile`** (`run_until_max.ps1`, `run_polyglot.bat`).

### Hướng dẫn sử dụng nhanh
1. **Cài đặt lần đầu:** nhấp đúp **`setup_all.bat`** (tự cài Python `.venv`, build `browser-worker` và mở giao diện).
2. **Dùng hằng ngày:** nhấp đúp **`run_tool.bat`** để mở cùng lúc **`rewards-tray.exe`** và bảng điều khiển.
3. Bấm **Đăng nhập tài khoản Microsoft** (chỉ 1 lần đầu; tự lưu trong `profiles/default/`).
4. Bấm **Bắt đầu kiếm điểm ngay** để tự chạy tới khi đạt MAX điểm trong ngày.
5. Đổi ngôn ngữ trong **Tùy chọn → Ngôn ngữ giao diện** — cả app và tray sẽ tự đổi theo ngay lập tức.

*(Dòng lệnh nhanh: `run_polyglot.bat`, `run_polyglot.bat --debug`, `run_polyglot.bat --once`.)*
