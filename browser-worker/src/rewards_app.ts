import { execFile, execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { promisify } from "node:util";
import { chromium, type Browser, type BrowserContext, type Page } from "patchright";
import { extractCurrentPoints, sanitizeScrapedPoints } from "./activities.js";
import type { BatchPlan } from "./types.js";
import { log, normalizeOfferTitle, randInt, sleep } from "./utils.js";

const execFileAsync = promisify(execFile);

const DEFAULT_CDP_URL = "http://127.0.0.1:9229";
const DEFAULT_REWARDS_APP_AUMID = "Microsoft.24183918CCDA_8wekyb3d8bbwe!MicrosoftRewards";
const DASHBOARD_URL = "https://rewards.bing.com/dashboard?pc=R010";
const EARN_URL = "https://rewards.bing.com/earn";

const EXCLUDED_TEXT_KEYWORDS = [
  "shopping",
  "purchase",
  "redeem",
  "gift card",
  "donate",
  "sweepstakes",
  "top-up",
  "mua sắm",
  "đổi thưởng",
  "nạp tiền",
];

const EXCLUDED_HREF_FRAGMENTS = [
  "/redeem",
  "/refer",
  "?modal=",
  "orderhistory",
  "microsoft-edge:",
];

const QUEST_IGNORE_KEYWORDS = [
  "more activities",
  "feedback",
  "redeem",
  "terms",
  "privacy",
  "wait 24 hours",
  "chờ 24 giờ",
  "completed",
  "hoàn thành",
  ...EXCLUDED_TEXT_KEYWORDS,
];

export interface RewardsAppSweepResult {
  ran: boolean;
  done: boolean;
  attemptedOffersAdded: string[];
  points: number;
  errors: string[];
}

interface CdpTarget {
  type?: string;
  url?: string;
}

function isProtectedAppUrl(url: string): boolean {
  const lower = (url || "").toLowerCase();
  return (
    lower.includes("rewardsnav.localhost") ||
    lower.includes("rewardsrecovery.localhost")
  );
}

function isRewardsBingUrl(url: string): boolean {
  const lower = (url || "").toLowerCase();
  return lower.includes("rewards.bing.com") && !isProtectedAppUrl(lower);
}

async function probeCdpVersion(cdpUrl: string): Promise<boolean> {
  try {
    const resp = await fetch(`${cdpUrl}/json/version`, {
      signal: AbortSignal.timeout(2000),
    });
    return resp.status === 200;
  } catch {
    return false;
  }
}

async function hasRewardsPageTarget(cdpUrl: string): Promise<boolean> {
  try {
    const resp = await fetch(`${cdpUrl}/json/list`, {
      signal: AbortSignal.timeout(2000),
    });
    if (!resp.ok) return false;
    const targets = (await resp.json()) as CdpTarget[];
    return (
      Array.isArray(targets) &&
      targets.some(
        (t) =>
          t?.type === "page" &&
          typeof t.url === "string" &&
          isRewardsBingUrl(t.url)
      )
    );
  } catch {
    return false;
  }
}

async function pollCdpForRewardsPage(cdpUrl: string, maxWaitMs = 20000): Promise<boolean> {
  const deadline = Date.now() + maxWaitMs;
  while (Date.now() < deadline) {
    if (await hasRewardsPageTarget(cdpUrl)) {
      return true;
    }
    await sleep(1000);
  }
  return false;
}

async function killRewardsDesktopApp(): Promise<void> {
  try {
    await execFileAsync(
      "taskkill",
      ["/IM", "microsoft-rewards-desktop.exe", "/F"],
      { windowsHide: true, timeout: 10000 }
    );
  } catch {
    // Ignore if process does not exist or already exited
  }
}

function findRewardsDesktopExe(): string | null {
  // 1. Primary: query HKCU AppModel registry (works without Admin even when WindowsApps blocks directory listing)
  try {
    const out = execFileSync(
      "reg",
      [
        "query",
        "HKCU\\Software\\Classes\\Local Settings\\Software\\Microsoft\\Windows\\CurrentVersion\\AppModel\\Repository\\Packages",
        "/s",
        "/f",
        "24183918CCDA",
      ],
      { encoding: "utf-8", windowsHide: true, timeout: 5000 }
    );
    const match = out.match(/PackageRootFolder\s+REG_SZ\s+(.+)/i);
    if (match && match[1]) {
      const candidate = path.join(match[1].trim(), "microsoft-rewards-desktop.exe");
      if (fs.existsSync(candidate)) {
        return candidate;
      }
    }
  } catch {
    // Fall through to directory scan fallback
  }

  // 2. Fallback: scan WindowsApps directly (works when running elevated)
  const windowsAppsDir = "C:\\Program Files\\WindowsApps";
  try {
    const entries = fs.readdirSync(windowsAppsDir);
    const matching = entries
      .filter((name) => name.startsWith("Microsoft.24183918CCDA_") && !name.includes("neutral"))
      .sort()
      .reverse();
    for (const dir of matching) {
      const candidate = path.join(windowsAppsDir, dir, "microsoft-rewards-desktop.exe");
      if (fs.existsSync(candidate)) {
        return candidate;
      }
    }
  } catch {
    // WindowsApps may not be listable under standard user permissions
  }
  return null;
}

function getCdpPort(cdpUrl: string): string {
  try {
    const u = new URL(cdpUrl);
    if (u.port) return u.port;
  } catch {
    // ignore
  }
  return "9229";
}

function ensureWebView2CdpPolicy(port: string): void {
  try {
    execFileSync(
      "reg",
      [
        "add",
        "HKCU\\Software\\Policies\\Microsoft\\Edge\\WebView2\\AdditionalBrowserArguments",
        "/v",
        "microsoft-rewards-desktop.exe",
        "/t",
        "REG_SZ",
        "/d",
        `--remote-debugging-port=${port}`,
        "/f",
      ],
      { windowsHide: true, timeout: 5000 }
    );
  } catch (err) {
    log(
      `[RewardsApp] Warning: failed to set per-app WebView2 CDP policy: ${
        err instanceof Error ? err.message : String(err)
      }`
    );
  }
}

function launchRewardsDesktopApp(aumid: string, cdpUrl: string = DEFAULT_CDP_URL): void {
  const port = getCdpPort(cdpUrl);
  // Set per-app WebView2 policy so launching via AUMID keeps Windows Package Identity / SSO (no login prompt)
  ensureWebView2CdpPolicy(port);
  log(`[RewardsApp] Launching via AUMID=${aumid} (WebView2 per-app CDP port=${port})`);
  const child = spawn("explorer.exe", [`shell:AppsFolder\\${aumid}`], {
    windowsHide: true,
    detached: true,
    stdio: "ignore",
  });
  child.unref();
}

function collectAllPages(browser: Browser): Page[] {
  const pages: Page[] = [];
  for (const ctx of browser.contexts()) {
    for (const p of ctx.pages()) {
      pages.push(p);
    }
  }
  return pages;
}

function findRewardsAppPage(browser: Browser): { context: BrowserContext; page: Page } | null {
  for (const ctx of browser.contexts()) {
    for (const p of ctx.pages()) {
      const url = p.url();
      if (isRewardsBingUrl(url)) {
        return { context: ctx, page: p };
      }
    }
  }
  return null;
}

async function closeNewSpawnedPages(
  browser: Browser,
  knownPages: Set<Page>,
  mainPage: Page
): Promise<void> {
  for (const p of collectAllPages(browser)) {
    if (knownPages.has(p)) continue;
    if (p === mainPage) continue;
    const url = p.url();
    if (isProtectedAppUrl(url)) continue;
    try {
      if (!p.isClosed()) {
        await p.close();
      }
    } catch {
      // ignore close errors on transient WebView2 child pages
    }
  }
}

async function clickReadyToClaimIfPositive(page: Page): Promise<boolean> {
  const readyBtn = page
    .locator('button:has-text("Ready to claim"), button:has-text("Sẵn sàng nhận")')
    .first();

  try {
    if ((await readyBtn.count()) === 0) return false;
    if (!(await readyBtn.isVisible({ timeout: 1000 }).catch(() => false))) return false;

    const btnText = ((await readyBtn.innerText().catch(() => "")) || "").trim();
    const match = btnText.match(/(\d[\d,.]*)/);
    const claimableCount = match ? parseInt(match[1].replace(/[,.]/g, ""), 10) : 0;
    if (!Number.isFinite(claimableCount) || claimableCount <= 0) {
      return false;
    }

    log(`[RewardsApp] Ready to claim (${claimableCount}) -> clicking...`);
    await readyBtn.scrollIntoViewIfNeeded({ timeout: 1500 }).catch(() => {});
    await readyBtn.click({ timeout: 3000 });
    await sleep(1200);

    const confirmSelectors = [
      '[role="dialog"] button:has-text("Claim points")',
      'div.fixed.inset-0 button:has-text("Claim points")',
      '[role="dialog"] button:has-text("Claim")',
      'div.fixed.inset-0 button:has-text("Claim")',
      '[role="dialog"] button:has-text("Nhận điểm")',
      'div.fixed.inset-0 button:has-text("Nhận điểm")',
      '[role="dialog"] button:has-text("Nhận")',
      'div.fixed.inset-0 button:has-text("Nhận")',
    ];

    for (const sel of confirmSelectors) {
      const confirmBtn = page.locator(sel).first();
      if (
        (await confirmBtn.count()) > 0 &&
        (await confirmBtn.isVisible({ timeout: 1200 }).catch(() => false)) &&
        (await confirmBtn.isEnabled().catch(() => false))
      ) {
        await confirmBtn.click({ timeout: 3000 });
        log(`[RewardsApp] Confirmed claim via ${sel}`);
        await sleep(1500);
        await page.keyboard.press("Escape").catch(() => {});
        return true;
      }
    }

    await page.keyboard.press("Escape").catch(() => {});
  } catch (err) {
    log(`[RewardsApp] Ready to claim check warning: ${err instanceof Error ? err.message : String(err)}`);
  }
  return false;
}

async function readAppAvailablePoints(
  page: Page,
  lastKnownPoints?: number | null
): Promise<number | null> {
  try {
    const redeemLinks = await page.locator('a[href="/redeem"], a[href*="/redeem"]').all();
    for (const link of redeemLinks) {
      const txt = ((await link.innerText().catch(() => "")) || "").trim();
      if (!txt) continue;
      const matches = txt.match(/\d[\d,.]*/g);
      if (matches) {
        for (const tok of matches) {
          const parsed = parseInt(tok.replace(/[,.]/g, ""), 10);
          const accepted = sanitizeScrapedPoints(parsed, lastKnownPoints);
          if (accepted !== null) return accepted;
        }
      }
    }
  } catch {
    // fallback below
  }

  return await extractCurrentPoints(page, lastKnownPoints);
}

const INTERCEPT_CONSOLE_PREFIX = "__BOT_REWARDS_INTERCEPT__:";
const interceptorAttachedPages = new WeakSet<Page>();

const EXTERNAL_URL_INTERCEPTOR_SCRIPT = `(() => {
  if (window.__botExtUrlGuardInstalled) return;
  window.__botExtUrlGuardInstalled = true;
  const PREFIX = "${INTERCEPT_CONSOLE_PREFIX}";
  const resolveUrl = (raw) => {
    try {
      return new URL(String(raw || ""), location.href).href;
    } catch {
      return String(raw || "");
    }
  };
  const isInternalHost = (urlStr) => {
    try {
      const h = new URL(urlStr).hostname.toLowerCase();
      return (
        h === "rewards.bing.com" ||
        h.endsWith(".rewards.bing.com") ||
        h.includes("rewardsnav.localhost") ||
        h.includes("rewardsrecovery.localhost")
      );
    } catch {
      return false;
    }
  };
  const stripBlankTargets = (root) => {
    try {
      const scope = root && root.querySelectorAll ? root : document;
      scope.querySelectorAll('a[target="_blank"], a[target="_new"]').forEach((a) => {
        a.removeAttribute("target");
      });
    } catch {}
  };
  const reportAndBeacon = (resolved) => {
    if (!resolved) return;
    try { console.info(PREFIX + resolved); } catch {}
    if (/^https?:\\/\\//i.test(resolved)) {
      try { fetch(resolved, { mode: "no-cors", credentials: "include" }).catch(() => {}); } catch {}
    }
  };

  stripBlankTargets(document);
  try {
    const observer = new MutationObserver((mutations) => {
      for (const m of mutations) {
        for (const node of m.addedNodes) {
          if (node && node.nodeType === 1) {
            if (node.matches && node.matches('a[target="_blank"], a[target="_new"]')) {
              node.removeAttribute("target");
            }
            stripBlankTargets(node);
          }
        }
      }
    });
    if (document.documentElement) {
      observer.observe(document.documentElement, { childList: true, subtree: true });
    }
  } catch {}

  try {
    window.open = function(url) {
      const resolved = resolveUrl(url);
      reportAndBeacon(resolved);
      return null;
    };
  } catch {}

  document.addEventListener("click", (event) => {
    try {
      const el = event.target && event.target.closest ? event.target.closest("a[href]") : null;
      if (!el) return;
      const targetAttr = (el.getAttribute("target") || "").toLowerCase();
      if (targetAttr === "_blank" || targetAttr === "_new") {
        el.removeAttribute("target");
      }
      const rawHref = el.getAttribute("href") || el.href || "";
      if (!rawHref || rawHref.startsWith("#") || rawHref.toLowerCase().startsWith("javascript:")) return;
      const resolved = resolveUrl(rawHref);
      if (/^https?:\\/\\//i.test(resolved) && !isInternalHost(resolved)) {
        event.preventDefault();
        reportAndBeacon(resolved);
      }
    } catch {}
  }, true);
})();`;

async function installExternalUrlInterceptor(page: Page): Promise<void> {
  if (!interceptorAttachedPages.has(page)) {
    interceptorAttachedPages.add(page);
    page.on("console", (msg) => {
      const text = msg.text();
      if (text.startsWith(INTERCEPT_CONSOLE_PREFIX)) {
        const interceptedUrl = text.slice(INTERCEPT_CONSOLE_PREFIX.length).trim();
        log(`[RewardsApp] Intercepted external URL: ${interceptedUrl}`);
      }
    });
    try {
      await page.context().addInitScript(EXTERNAL_URL_INTERCEPTOR_SCRIPT);
    } catch {
      // ignore if CDP context rejects addInitScript
    }
  }
  await page.evaluate(EXTERNAL_URL_INTERCEPTOR_SCRIPT).catch(() => {});
}

async function ensureDashboardPage(page: Page): Promise<void> {
  if (!page.url().includes("rewards.bing.com/dashboard")) {
    await page.goto(DASHBOARD_URL, { waitUntil: "domcontentloaded", timeout: 20000 }).catch(() => {});
  }
  await installExternalUrlInterceptor(page);
  await sleep(randInt(3000, 5000));
}

async function sweepBingCardSection(
  browser: Browser,
  page: Page,
  returnUrl: string,
  sectionLabel: string,
  rootSelector: string | null,
  attemptedSet: Set<string>,
  addedOffers: string[]
): Promise<void> {
  const skipList = Array.from(attemptedSet);
  const maxAttempts = 15;

  for (let i = 0; i < maxAttempts; i++) {
    const candidate = await page
      .evaluate(
        ({
          rootSel,
          skipArr,
          excludedText,
          excludedHrefs,
        }: {
          rootSel: string | null;
          skipArr: string[];
          excludedText: string[];
          excludedHrefs: string[];
        }) => {
          document
            .querySelectorAll("[data-bot-app-card]")
            .forEach((el) => el.removeAttribute("data-bot-app-card"));

          let root: ParentNode = document;
          if (rootSel) {
            const foundRoot =
              document.querySelector(rootSel) ||
              Array.from(document.querySelectorAll("section, [role='region'], main > div")).find((s) => {
                const t = ((s as HTMLElement).innerText || "").toLowerCase();
                return t.includes("keep earning") || t.includes("more activities");
              });
            root = foundRoot || document.querySelector("main") || document;
          }

          const skipSet = new Set(skipArr.map((x) => x.toLowerCase()));
          const elements = Array.from(
            root.querySelectorAll('a[href*="bing.com"], [role="link"][href*="bing.com"]')
          );

          for (const el of elements) {
            if (el.closest("header, nav, footer")) continue;
            const rect = el.getBoundingClientRect();
            if (rect.width < 10 || rect.height < 10) continue;

            const href = (el.getAttribute("href") || (el as HTMLAnchorElement).href || "").trim();
            const lowerHref = href.toLowerCase();
            if (!lowerHref.includes("bing.com")) continue;
            if (lowerHref.includes("/earn/quest/")) continue;
            if (excludedHrefs.some((frag) => lowerHref.includes(frag))) continue;

            const text = ((el as HTMLElement).innerText || el.getAttribute("aria-label") || "").trim();
            const lowerText = text.toLowerCase();
            if (!text) continue;
            if (excludedText.some((kw) => lowerText.includes(kw))) continue;

            const isCompleted =
              /\bcompleted\b/i.test(lowerText) ||
              lowerText.includes("hoàn thành") ||
              !!el.querySelector('svg[aria-label*="completed" i], svg[aria-label*="complete" i], [data-testid*="completed" i]');
            if (isCompleted) continue;

            const rawTitle = (text.split("\n")[0] || text).trim();
            const norm = rawTitle
              .replace(/\(\+\d+\s*pts?\)/gi, "")
              .replace(/\+\d+\s*pts?\b/gi, "")
              .replace(/\s+/g, " ")
              .trim()
              .toLowerCase();
            if (!norm) continue;
            if (skipSet.has(norm) || skipSet.has(rawTitle.toLowerCase())) continue;

            el.setAttribute("data-bot-app-card", "active");
            return { title: rawTitle, norm, href };
          }
          return null;
        },
        {
          rootSel: rootSelector,
          skipArr: [...skipList, ...addedOffers],
          excludedText: EXCLUDED_TEXT_KEYWORDS,
          excludedHrefs: EXCLUDED_HREF_FRAGMENTS,
        }
      )
      .catch(() => null);

    if (!candidate) break;

    attemptedSet.add(candidate.norm);
    addedOffers.push(candidate.norm);
    log(`[RewardsApp] [${sectionLabel}] Clicking offer: ${candidate.title}`);

    const knownPages = new Set<Page>(collectAllPages(browser));
    const target = page.locator('[data-bot-app-card="active"]').first();
    try {
      await target.scrollIntoViewIfNeeded({ timeout: 1500 }).catch(() => {});
      await target.click({ timeout: 3000 }).catch(async () => {
        await target.evaluate((el) => (el as HTMLElement).click());
      });
      await sleep(randInt(1500, 2200));

      // Also visit external Bing offer URL directly so RewardsDO/offer JS executes and awards points
      if (candidate.href && /^https?:\/\/(www\.)?bing\.com\//i.test(candidate.href)) {
        await page.goto(candidate.href, { waitUntil: "domcontentloaded", timeout: 20000 }).catch(() => {});
        await sleep(randInt(3500, 5000));
        await page.goto(returnUrl, { waitUntil: "domcontentloaded", timeout: 20000 }).catch(() => {});
        await installExternalUrlInterceptor(page);
        await sleep(randInt(1800, 2600));
      }
      await sleep(randInt(2000, 4000));
    } catch (err) {
      log(
        `[RewardsApp] [${sectionLabel}] Click error for '${candidate.title}': ${
          err instanceof Error ? err.message : String(err)
        }`
      );
    } finally {
      await closeNewSpawnedPages(browser, knownPages, page);
    }

    const expectedPath = returnUrl.includes("/dashboard") ? "/dashboard" : "/earn";
    if (!page.url().includes(expectedPath)) {
      await page.goto(returnUrl, { waitUntil: "domcontentloaded", timeout: 20000 }).catch(() => {});
      await installExternalUrlInterceptor(page);
      await sleep(randInt(1800, 2600));
    }
  }
}

async function navigateToEarnTab(page: Page): Promise<void> {
  try {
    const earnTab = page.locator('a[id$="-tab-/earn"], a[href="/earn"]').first();
    if ((await earnTab.count()) > 0 && (await earnTab.isVisible({ timeout: 1500 }).catch(() => false))) {
      await earnTab.click({ timeout: 3000 }).catch(() => {});
      await sleep(2000);
    }
  } catch {
    // fallback to goto below
  }

  if (!page.url().includes("/earn")) {
    await page.goto(EARN_URL, { waitUntil: "domcontentloaded", timeout: 20000 }).catch(() => {});
  }
  await installExternalUrlInterceptor(page);
  await sleep(randInt(2000, 3500));
}

async function sweepQuestsAndPunchcards(
  browser: Browser,
  page: Page,
  attemptedSet: Set<string>,
  addedOffers: string[]
): Promise<void> {
  const questLinks = await page
    .evaluate(() => {
      const links = Array.from(document.querySelectorAll('a[href*="/earn/quest/"]'));
      const seen = new Set<string>();
      const out: Array<{ url: string; priority: boolean }> = [];

      for (const el of links) {
        const href = (el.getAttribute("href") || (el as HTMLAnchorElement).href || "").trim();
        if (!href.includes("/earn/quest/")) continue;

        let canon = "";
        try {
          const u = new URL(href, "https://rewards.bing.com");
          canon = `${u.origin}${u.pathname.replace(/\/+$/, "")}`;
        } catch {
          continue;
        }
        if (seen.has(canon)) continue;
        seen.add(canon);

        const text = ((el as HTMLElement).innerText || "").trim();
        const lower = text.toLowerCase();
        const ratio = text.match(/(\d+)\s*\/\s*(\d+)/);
        if (ratio) {
          const done = parseInt(ratio[1], 10);
          const total = parseInt(ratio[2], 10);
          if (total > 0 && done >= total) continue;
        }

        const hasCompletedSvg = Array.from(el.querySelectorAll("svg")).some(
          (svg) =>
            svg.classList.contains("text-fgCtrlOnImage") &&
            (svg.classList.contains("size-2") || svg.classList.contains("size-2.5"))
        );
        if (
          lower.includes("completed") ||
          lower.includes("hoàn thành") ||
          hasCompletedSvg ||
          !!el.querySelector('[class*="check" i]')
        ) {
          continue;
        }

        const priority =
          canon.toLowerCase().includes("rewardsapp") ||
          canon.toLowerCase().includes("exclusive") ||
          lower.includes("rewardsapp") ||
          lower.includes("exclusive");

        out.push({ url: canon, priority });
      }

      out.sort((a, b) => Number(b.priority) - Number(a.priority));
      return out;
    })
    .catch(() => []);

  log(`[RewardsApp] Found ${questLinks.length} incomplete quest/punchcard(s).`);

  for (const quest of questLinks) {
    let slug = "quest";
    try {
      slug = new URL(quest.url).pathname.split("/").filter(Boolean).pop() || "quest";
    } catch {
      slug = "quest";
    }

    await page.goto(quest.url, { waitUntil: "domcontentloaded", timeout: 20000 }).catch(() => {});
    await installExternalUrlInterceptor(page);
    await sleep(randInt(2000, 3000));

    for (let step = 0; step < 10; step++) {
      const skipList = Array.from(attemptedSet);
      const task = await page
        .evaluate(
          ({
            questSlug,
            skipArr,
            ignoreKeywords,
            excludedHrefs,
          }: {
            questSlug: string;
            skipArr: string[];
            ignoreKeywords: string[];
            excludedHrefs: string[];
          }) => {
            document
              .querySelectorAll("[data-bot-app-quest-target]")
              .forEach((el) => el.removeAttribute("data-bot-app-quest-target"));

            const mainEl = document.querySelector("main") || document.body;
            if (!mainEl) return null;

            const skipSet = new Set(skipArr.map((x) => x.toLowerCase()));
            const candidates = Array.from(
              mainEl.querySelectorAll('[role="link"][href], a[href*="bing.com"], button')
            );

            for (const el of candidates) {
              if (el.closest("header, nav, footer")) continue;
              const rect = el.getBoundingClientRect();
              if (rect.width < 10 || rect.height < 10) continue;
              if (
                (el as HTMLButtonElement).disabled ||
                el.getAttribute("aria-disabled") === "true" ||
                el.closest('[aria-disabled="true"]')
              ) {
                continue;
              }

              const href = (el.getAttribute("href") || (el as HTMLAnchorElement).href || "").trim();
              const lowerHref = href.toLowerCase();
              if (excludedHrefs.some((frag) => lowerHref.includes(frag))) continue;

              const elText = ((el as HTMLElement).innerText || el.getAttribute("aria-label") || "").trim();
              const elLower = elText.toLowerCase();
              if (!elLower) continue;
              if (ignoreKeywords.some((kw) => elLower.includes(kw))) continue;

              let row: Element | null = el.parentElement;
              while (row && row !== mainEl && !row.querySelector("h3")) {
                row = row.parentElement;
              }

              let rowText = elText;
              let titleText = elText;
              if (row && row !== mainEl && row.querySelectorAll("h3").length === 1) {
                rowText = ((row as HTMLElement).innerText || "").trim();
                const h3 = row.querySelector("h3");
                if (h3) {
                  titleText = ((h3 as HTMLElement).innerText || "").trim();
                }

                const hasRowCompletedSvg = Array.from(row.querySelectorAll("svg")).some(
                  (svg) =>
                    svg.classList.contains("text-fgCtrlOnImage") &&
                    (svg.classList.contains("size-2.5") || svg.classList.contains("size-2"))
                );
                const rowLower = rowText.toLowerCase();
                if (
                  hasRowCompletedSvg ||
                  rowLower.includes("completed") ||
                  rowLower.includes("hoàn thành") ||
                  rowLower.includes("wait 24 hours") ||
                  rowLower.includes("chờ 24 giờ") ||
                  rowLower.includes("locked")
                ) {
                  continue;
                }
              }

              const rowLower = rowText.toLowerCase();
              if (ignoreKeywords.some((kw) => rowLower.includes(kw))) continue;

              const norm = (titleText.split("\n")[0] || titleText)
                .replace(/\(\+\d+\s*pts?\)/gi, "")
                .replace(/\+\d+\s*pts?\b/gi, "")
                .replace(/\s+/g, " ")
                .trim()
                .toLowerCase();
              if (!norm) continue;

              const key = `quest::${questSlug}::${norm}`;
              if (skipSet.has(key.toLowerCase()) || skipSet.has(norm)) continue;

              el.setAttribute("data-bot-app-quest-target", "active");
              return { key, title: titleText };
            }
            return null;
          },
          {
            questSlug: slug,
            skipArr: [...skipList, ...addedOffers],
            ignoreKeywords: QUEST_IGNORE_KEYWORDS,
            excludedHrefs: EXCLUDED_HREF_FRAGMENTS,
          }
        )
        .catch(() => null);

      if (!task) break;

      attemptedSet.add(task.key.toLowerCase());
      addedOffers.push(task.key);
      log(`[RewardsApp] [Quest:${slug}] Clicking task: ${task.title}`);

      const knownPages = new Set<Page>(collectAllPages(browser));
      const target = page.locator('[data-bot-app-quest-target="active"]').first();
      try {
        await target.scrollIntoViewIfNeeded({ timeout: 1500 }).catch(() => {});
        await target.click({ timeout: 3000 }).catch(async () => {
          await target.evaluate((el) => (el as HTMLElement).click());
        });
        await sleep(randInt(2000, 4000));
      } catch (err) {
        log(
          `[RewardsApp] [Quest:${slug}] Click error for '${task.title}': ${
            err instanceof Error ? err.message : String(err)
          }`
        );
      } finally {
        await closeNewSpawnedPages(browser, knownPages, page);
      }

      if (!page.url().includes(`/earn/quest/${slug}`)) {
        await page.goto(quest.url, { waitUntil: "domcontentloaded", timeout: 20000 }).catch(() => {});
        await installExternalUrlInterceptor(page);
        await sleep(randInt(1500, 2500));
      }
    }
  }
}

export async function runRewardsAppSweep(plan: BatchPlan): Promise<RewardsAppSweepResult> {
  const result: RewardsAppSweepResult = {
    ran: false,
    done: false,
    attemptedOffersAdded: [],
    points: 0,
    errors: [],
  };

  const cdpUrl = (plan.rewards_app_cdp_url || DEFAULT_CDP_URL).trim().replace(/\/+$/, "");
  const aumid = (plan.rewards_app_aumid || DEFAULT_REWARDS_APP_AUMID).trim();
  const attemptedSet = new Set<string>(
    (plan.attempted_app_offers || []).flatMap((item) => {
      const raw = String(item || "").trim().toLowerCase();
      const norm = normalizeOfferTitle(item);
      return [raw, norm].filter(Boolean);
    })
  );

  result.ran = true;
  let launchedByBot = false;
  let browser: Browser | null = null;

  try {
    const alreadyRunning = await probeCdpVersion(cdpUrl);
    const hasTarget = alreadyRunning ? await hasRewardsPageTarget(cdpUrl) : false;

    if (alreadyRunning && hasTarget) {
      launchedByBot = false;
      log(`[RewardsApp] Existing CDP endpoint detected with rewards.bing.com target at ${cdpUrl} (launchedByBot=false).`);
    } else {
      if (alreadyRunning && !hasTarget) {
        log(
          `[RewardsApp] Stale CDP endpoint at ${cdpUrl} has no rewards.bing.com page target -> killing hung microsoft-rewards-desktop.exe and relaunching...`
        );
        await killRewardsDesktopApp();
        await sleep(2000);
      }

      if (!aumid) {
        log(`[RewardsApp] rewards_app_aumid is empty -> skipping gracefully.`);
        result.done = true;
        return result;
      }

      const installedExe = findRewardsDesktopExe();
      if (!installedExe) {
        log(`[RewardsApp] Microsoft Rewards Desktop app not installed on this machine -> skipping gracefully.`);
        result.done = true;
        return result;
      }

      log(`[RewardsApp] Launching Rewards App via AUMID=${aumid} (launchedByBot=true)...`);
      launchRewardsDesktopApp(aumid, cdpUrl);
      launchedByBot = true;

      const ready = await pollCdpForRewardsPage(cdpUrl, 45000);
      if (!ready) {
        throw new Error(`Timed out waiting 45000ms for rewards.bing.com page target on ${cdpUrl}/json/list`);
      }
    }

    browser = await chromium.connectOverCDP(cdpUrl);
    let found = findRewardsAppPage(browser);
    if (!found) {
      await sleep(1500);
      found = findRewardsAppPage(browser);
    }
    if (!found) {
      throw new Error(`No page matching rewards.bing.com found over CDP at ${cdpUrl}`);
    }

    const { page } = found;
    await installExternalUrlInterceptor(page);

    // 1. Dashboard sweep
    await ensureDashboardPage(page);
    await clickReadyToClaimIfPositive(page);

    const initialPts = await readAppAvailablePoints(page, plan.known_points_before);
    if (initialPts && initialPts > 0) {
      result.points = initialPts;
    }

    await sweepBingCardSection(
      browser,
      page,
      DASHBOARD_URL,
      "Dashboard",
      null,
      attemptedSet,
      result.attemptedOffersAdded
    );

    // 2. Earn tab -> Quests / Punchcards + Keep earning / More activities
    await navigateToEarnTab(page);
    await sweepQuestsAndPunchcards(browser, page, attemptedSet, result.attemptedOffersAdded);

    if (!page.url().includes("/earn") || page.url().includes("/earn/quest/")) {
      await page.goto(EARN_URL, { waitUntil: "domcontentloaded", timeout: 20000 }).catch(() => {});
      await installExternalUrlInterceptor(page);
      await sleep(randInt(2200, 3000));
    }

    const expandBtn = page
      .locator(
        'section#moreactivities button[aria-expanded="false"], section[id*="moreactivities"] button[aria-expanded="false"], section:has-text("Keep earning") button[aria-expanded="false"]'
      )
      .first();
    if ((await expandBtn.count()) > 0 && (await expandBtn.isVisible({ timeout: 800 }).catch(() => false))) {
      await expandBtn.click({ timeout: 2000 }).catch(() => {});
      await sleep(1000);
    }

    await sweepBingCardSection(
      browser,
      page,
      EARN_URL,
      "Earn",
      'section#moreactivities, section[id*="moreactivities"]',
      attemptedSet,
      result.attemptedOffersAdded
    );

    // 3. Return to Dashboard, re-check Ready to claim, and read latest points
    await page.goto(DASHBOARD_URL, { waitUntil: "domcontentloaded", timeout: 20000 }).catch(() => {});
    await sleep(randInt(2500, 3500));
    await clickReadyToClaimIfPositive(page);

    const latestPts = await readAppAvailablePoints(page, result.points || plan.known_points_before);
    if (latestPts && latestPts > 0) {
      result.points = latestPts;
    }

    result.done = true;
    log(
      `[RewardsApp] Sweep complete (offers_added=${result.attemptedOffersAdded.length}, points=${result.points}, launchedByBot=${launchedByBot}).`
    );
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    log(`[RewardsApp] Error: ${msg}`);
    result.errors.push(msg);
  } finally {
    if (browser) {
      await browser.close().catch(() => {});
    }
    if (launchedByBot) {
      await sleep(2000);
      await killRewardsDesktopApp();
      log("[RewardsApp] Closed microsoft-rewards-desktop.exe launched by bot.");
    }
  }

  return result;
}
