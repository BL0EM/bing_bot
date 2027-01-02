<div align="center">

# 💰 Pocket Money Rewards — Công cụ kiếm tiền tiêu vặt

<p>
  <img src="https://img.shields.io/badge/Platform-Windows%2010%20%2F%2011-0078D6?style=for-the-badge&logo=windows&logoColor=white" alt="Windows" />
  <img src="https://img.shields.io/badge/Python-3.9%2B-3776AB?style=for-the-badge&logo=python&logoColor=white" alt="Python" />
  <img src="https://img.shields.io/badge/Go-rewards--tray.exe-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go" />
  <img src="https://img.shields.io/badge/Languages-15%20Built--in-06D6A0?style=for-the-badge" alt="15 Languages" />
  <img src="https://img.shields.io/badge/UI-Cartoon%20Pastel%203D-FFD166?style=for-the-badge" alt="Cartoon UI" />
</p>

> 🌐 **Bilingual README:** [🇺🇸 English](#-english) · [🇻🇳 Tiếng Việt](#-tiếng-việt)
>
> ⭐ Upgraded fork of [nguyencongbaongoc/bing_bot](https://github.com/nguyencongbaongoc/bing_bot) with a **Cartoon Pastel 3D UI**, **macOS Traffic-Light Bar**, **Diagonal macOS Genie Minimize**, **~120fps Sub-Pixel Tray**, **15 Languages** *(Default: English)* & **Phase 9.0 Polyglot**.

<br />

<img src="docs/screenshots/app_ui.png" alt="Pocket Money Rewards — Cartoon Pastel 3D UI" width="400" />

</div>

---

## 🇺🇸 English

### ✨ Key Upgrades vs. Original

| Feature | Description |
| --- | :--- |
| 🎨 **Cartoon Pastel 3D UI** | Redesigned interface (`#DFF6FF` → `#FFF8E7` → `#E6FFF3`) with bold `#2B2D42` comic ink borders, bouncy spring hover pill, custom animated cursors & macOS traffic-light bar (`app_web_server.py`). |
| 🪟 **Windows 11 DWM Chrome** | Pastel-matched title bar with native DWM drop shadow, smooth rounded corners, Aero Snap, and native maximize/restore animations. |
| 🧞 **Diagonal macOS Genie Minimize** | One-shot `PrintWindow(PW_RENDERFULLCONTENT)` capture warped via `StretchBlt` **`HALFTONE`** (`2px` horizontal strips + quintic smootherstep) directly into the exact taskbar icon using `UIAutomationClient`. |
| 🏷️ **Dedicated Taskbar Identity** | Uses `SHGetPropertyStoreForWindow` (`PKEY_AppUserModel_*`) so right-clicking the taskbar shows the app's own name & icon instead of Microsoft Edge. |
| ⚡ **~120fps Sub-Pixel `rewards-tray.exe`** | Outer radius aligned flush with Windows 11 `DWMWCP_ROUND` (8 DIPs), crisp `2px` `#2B2D42` hover outline + drop shadow, `drawGlassPillF` sub-pixel SDF, `bgCache`, `timeBeginPeriod(1)` *(0% idle CPU)* & matched spring physics (`stiffness=400, damping=24`). |
| 🌍 **15 Built-in Languages (Default: English)** | Instant `0ms` switching in **Options → Interface Language**, saved to `data/ui_lang.txt` and live-synced to `rewards-tray.exe`! |
| 🔒 **Hardened UI Window** | Isolated Edge profile with `F12`, `DevTools`, and browser context menu disabled. |
| 🧠 **Phase 9.0 Polyglot Core** | Combines **Google Trends RSS** + local **`words.js`** with 30-day SQLite dedupe & Jaccard filtering (`core/planner.py`). |
| 🖥️ **Rewards Desktop App Sweep** | Auto-detects via Registry + CDP (`browser-worker/src/rewards_app.ts`), cleanly skipping if not installed. |
| 🔁 **Auto-Loop Until MAX** | Automatically loops until **PC `90/90` & Mobile `60/60`** are completed (`run_until_max.ps1`, `run_polyglot.bat`). |

### 🌍 Supported Languages (15)
🇬🇧 **English** *(default)* · 🇻🇳 Tiếng Việt · 🇹🇭 ภาษาไทย · 🇨🇳 中文 (简体) · 🇮🇳 हिन्दी  
🇪🇸 Español · 🇫🇷 Français · 🇸🇦 العربية *(RTL)* · 🇧🇷 Português · 🇷🇺 Русский  
🇯🇵 日本語 · 🇰🇷 한국어 · 🇩🇪 Deutsch · 🇮🇩 Bahasa Indonesia · 🇮🇹 Italiano

### 🚀 Quick Start
1. 📦 **First-time setup:** Double-click **`setup_all.bat`** *(creates Python `.venv`, builds `browser-worker`, launches the UI)*.
2. ▶️ **Daily launch:** Double-click **`run_tool.bat`** *(starts both **`rewards-tray.exe`** and the control panel)*.
3. 🔑 Click **Sign In to Microsoft** *(only once; saved locally in `profiles/default/`)*.
4. 🚀 Click **Start Earning Now** to auto-run until daily search targets are maxed.
5. 🌐 Change language anytime under **Options → Interface Language** — **both app & tray update together**.
6. 🧞 Click the **yellow dot** on the macOS bar to trigger the **diagonal Genie minimize** animation.

> 💻 **CLI shortcuts:** `run_polyglot.bat` · `run_polyglot.bat --debug` · `run_polyglot.bat --once`

---

## 🇻🇳 Tiếng Việt

### ✨ Những điểm nâng cấp nổi bật so với bản gốc

| Tính năng | Mô tả chi tiết |
| --- | :--- |
| 🎨 **Giao diện Cartoon Pastel 3D** | Thiết kế hoàn toàn mới (`#DFF6FF` → `#FFF8E7` → `#E6FFF3`), viền mực đậm `#2B2D42`, thanh trượt lò xo nảy mượt, con trỏ hoạt hình đồng bộ & thanh đèn giao thông macOS (`app_web_server.py`). |
| 🪟 **Khung Windows 11 DWM đồng màu** | Nhuộm thanh tiêu đề xanh pastel `#DFF6FF`, giữ nguyên bóng đổ DWM, bo góc mượt, Aero Snap và animation phóng to/thu nhỏ gốc. |
| 🧞 **Hiệu ứng thu nhỏ macOS Genie chéo** | Chụp ảnh cửa sổ 1 lần bằng `PrintWindow(PW_RENDERFULLCONTENT)`, bẻ cong bằng `StretchBlt` **`HALFTONE`** (`2px`/dải + đường cong quintic smootherstep) hút chéo thẳng vào đúng icon trên Taskbar (`UIAutomationClient`). |
| 🏷️ **Định danh riêng trên Taskbar** | Gán `PKEY_AppUserModel_*` qua `SHGetPropertyStoreForWindow` để chuột phải Taskbar hiện đúng tên & icon app thay vì Microsoft Edge. |
| ⚡ **Khay hệ thống `rewards-tray.exe` ~120fps** | Bo góc viền ngoài khớp sát `DWMWCP_ROUND` (8 DIPs), khung đen đậm `2px` `#2B2D42` + bóng đáy `2px`, vẽ sub-pixel (`drawGlassPillF`), cache nền (`bgCache`), `timeBeginPeriod(1)` *(0% CPU khi nghỉ)*, vật lý lò xo giống app (`stiffness=400, damping=24`). |
| 🌍 **15 ngôn ngữ (Mặc định: Tiếng Anh)** | Đổi tức thì `0ms` trong **Tùy chọn → Ngôn ngữ giao diện**, lưu tại `data/ui_lang.txt` và đồng bộ trực tiếp sang `rewards-tray.exe`. |
| 🔒 **Bảo mật giao diện** | Tách profile Edge riêng, chặn `F12`, `DevTools` và menu chuột phải trình duyệt. |
| 🧠 **Lõi Polyglot Phase 9.0** | Kết hợp **Google Trends RSS VN + `words.js`** (`core/planner.py`), lọc trùng 30 ngày SQLite + Jaccard. |
| 🖥️ **Microsoft Rewards Desktop App** | Tự tìm qua Registry + CDP (`browser-worker/src/rewards_app.ts`), tự bỏ qua mượt nếu máy chưa cài app. |
| 🔁 **Tự lặp tới khi MAX điểm** | Tự chạy lặp cho đến khi đạt **PC `90/90` & Mobile `60/60`** (`run_until_max.ps1`, `run_polyglot.bat`). |

### 🌍 15 ngôn ngữ phổ biến được hỗ trợ
🇬🇧 **English** *(mặc định)* · 🇻🇳 Tiếng Việt · 🇹🇭 ภาษาไทย · 🇨🇳 中文 (简体) · 🇮🇳 हिन्दी  
🇪🇸 Español · 🇫🇷 Français · 🇸🇦 العربية *(RTL)* · 🇧🇷 Português · 🇷🇺 Русский  
🇯🇵 日本語 · 🇰🇷 한국어 · 🇩🇪 Deutsch · 🇮🇩 Bahasa Indonesia · 🇮🇹 Italiano

### 🚀 Hướng dẫn sử dụng nhanh
1. 📦 **Cài đặt lần đầu:** Nhấp đúp **`setup_all.bat`** *(tự tạo `.venv`, build `browser-worker` và mở giao diện)*.
2. ▶️ **Dùng hằng ngày:** Nhấp đúp **`run_tool.bat`** *(mở cùng lúc **`rewards-tray.exe`** và bảng điều khiển)*.
3. 🔑 Bấm **Đăng nhập tài khoản Microsoft** *(chỉ 1 lần đầu; tự lưu trong `profiles/default/`)*.
4. 🚀 Bấm **Bắt đầu kiếm điểm ngay** để tự chạy tới khi đạt MAX điểm hôm nay.
5. 🌐 Đổi ngôn ngữ trong **Tùy chọn → Ngôn ngữ giao diện** — **cả app và tray tự đổi theo ngay lập tức**.
6. 🧞 Bấm **nút tròn vàng** trên thanh macOS để xem hiệu ứng **Genie chéo** thu gọn vào Taskbar.
7. 🧹 Bấm **Dọn rác & nhẹ máy** để xóa cache tạm & log cũ (> 60 ngày) mà vẫn giữ nguyên đăng nhập.
8. 📜 Bấm **Nhật ký hoạt động** để mở rộng/thu gọn log theo thời gian thực.

> 💻 **Chạy dòng lệnh nhanh:** `run_polyglot.bat` · `run_polyglot.bat --debug` · `run_polyglot.bat --once`

---

## 📁 Project Structure / Cấu trúc thư mục

```text
bing_bot/
├── app_web_server.py        # 🎨 Cartoon Pastel 3D UI, macOS Genie, 15 Languages, Taskbar Identity
├── rewards-tray.exe         # ⚡ Native Go System Tray (~120fps sub-pixel spring pill + 15 languages)
├── supervisor/cmd/rewards-tray/
│   ├── glass_anim.go        # 🌀 Damped spring physics (stiffness=400, damping=24, sub-step <= 4ms)
│   ├── glass_render_windows.go # ✨ Sub-pixel SDF pill renderer (bold #2B2D42 border + shadow)
│   ├── popup_menu_windows.go   # 🪟 Corner-matched Win11 popup menu + bgCache + hi-res timer
│   └── i18n_tray.go         # 🌍 Live 15-language loader synced with data/ui_lang.txt
├── core/                    # 🧠 Planner (Google Trends + words.js), SQLite dedupe, API
├── browser-worker/          # 🤖 Playwright worker + Rewards Desktop App CDP sweep
├── docs/screenshots/        # 📸 Clean app-only UI screenshot
├── setup_all.bat            # 📦 One-click installer
├── run_tool.bat             # ▶️ Daily launcher (tray + UI)
└── run_polyglot.bat         # 💻 CLI launcher
```

---

<div align="center">

Made with ❤️ based on [nguyencongbaongoc/bing_bot](https://github.com/nguyencongbaongoc/bing_bot)

</div>
