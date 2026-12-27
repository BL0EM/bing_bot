import fs from "node:fs";
import path from "node:path";
import type { BrowserContext, Page } from "patchright";
import {
  readDailyProgress,
  readEdgeBrowsingMinutes,
  runActivitiesFlow,
  runEdgeBrowsingSlice,
  runVisualSearch,
} from "./activities.js";
import { launchDesktopContext, launchMobileContext } from "./browser.js";
import { runDesktopSearch, runMobileSearch } from "./search.js";
import { runRewardsAppSweep } from "./rewards_app.js";
import type { BatchPlan, WorkerResult } from "./types.js";
import { atomicWriteJson, log, safeCloseContext, sleep } from "./utils.js";

function parseCliArgs(argv: string[]): { planPath: string; outPath: string } {
  let planPath = path.resolve("data", "batch_plan.json");
  let outPath = path.resolve("data", "worker_result.json");
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === "--plan" && argv[i + 1]) planPath = path.resolve(argv[++i]);
    else if (argv[i] === "--out" && argv[i + 1]) outPath = path.resolve(argv[++i]);
  }
  return { planPath, outPath };
}

async function main(): Promise<void> {
  const { planPath, outPath } = parseCliArgs(process.argv.slice(2));
  if (!fs.existsSync(planPath)) {
    log(`Missing batch plan file: ${planPath}`);
    process.exit(1);
  }

  const plan = JSON.parse(fs.readFileSync(planPath, "utf-8")) as BatchPlan;
  const result: WorkerResult = {
    schema_version: "1.0",
    finished_at: new Date().toISOString(),
    account: plan.account || "default",
    status: "ok",
    activities_done: !plan.run_activities,
    daily_set_done: !plan.run_activities,
    keep_earning_done: !plan.run_activities,
    edge_browsing_done: false,
    edge_browsing_minutes: -1,
    visual_search_done: false,
    visual_search_attempted: false,
    vs_ran: false,
    vs_done: false,
    pc_completed: 0,
    mobile_completed: 0,
    pc_queries_used: [],
    mobile_queries_used: [],
    pc_cur: -1,
    pc_max: 90,
    mobile_cur: -1,
    mobile_max: 60,
    points_before: plan.known_points_before || 0,
    points_after: plan.known_points_before || 0,
    bing_star_points: plan.known_bing_star_before || 0,
    cooldown_detected: false,
    attempted_offers_added: [],
    attempted_quest_tasks_added: [],
    rewards_app_ran: false,
    rewards_app_done: false,
    attempted_app_offers_added: [],
    rewards_app_points: 0,
    errors: [],
  };

  let desktopCtx: BrowserContext | null = null;
  let desktopPage: Page | null = null;
  let mobileCtx: BrowserContext | null = null;
  let exitCode = 0;

  try {
    const shouldRunVisualSearch = plan.visual_search === true || plan.run_visual_search === true;

    // 1. Activities (headless Desktop)
    if (plan.run_activities) {
      const launched = await launchDesktopContext(plan.desktop_profile_dir, plan.headless, plan.account);
      desktopCtx = launched.context;
      desktopPage = launched.page;
      await runActivitiesFlow(desktopCtx, desktopPage, plan, result);
      if (shouldRunVisualSearch && !result.visual_search_done) {
        // Close existing desktop context before Visual Search launches its isolated session
        await safeCloseContext(desktopCtx, 5000);
        desktopCtx = null;
        desktopPage = null;
      }
    }

    // 2. Visual Search (offscreen headless=false without focus theft, independent of edge_browsing)
    if (shouldRunVisualSearch && !result.visual_search_done) {
      try {
        const vsRes = await runVisualSearch(plan);
        result.vs_ran = vsRes.vs_ran;
        result.visual_search_attempted = result.visual_search_attempted || vsRes.vs_ran;
        result.vs_done = vsRes.vs_done;
        result.visual_search_done = result.visual_search_done || vsRes.vs_done;
        if (vsRes.error) {
          result.errors.push(vsRes.error);
        }
      } catch (vsErr) {
        const msg = vsErr instanceof Error ? vsErr.message : String(vsErr);
        log(`[Visual Search] Unhandled error: ${msg}`);
        result.errors.push(msg);
        result.vs_ran = true;
        result.visual_search_attempted = true;
      }
    }

    // 3. Desktop Search
    if ((plan.pc_queries || []).length > 0) {
      if (!desktopCtx || !desktopPage || desktopPage.isClosed()) {
        const launched = await launchDesktopContext(plan.desktop_profile_dir, plan.headless, plan.account);
        desktopCtx = launched.context;
        desktopPage = launched.page;
      }
      await runDesktopSearch(desktopCtx, desktopPage, plan, result);
    }

    // Read updated dashboard counters if desktop context is open and searches ran
    if (desktopCtx && desktopPage && !desktopPage.isClosed() && (plan.pc_queries || []).length > 0) {
      const snap = await readDailyProgress(desktopPage, result.points_before);
      if (snap.found_pc) {
        result.pc_cur = snap.pc_cur;
        result.pc_max = snap.pc_max;
      } else {
        result.pc_cur = -1;
      }
      if (snap.found_mobile) {
        result.mobile_cur = snap.mobile_cur;
        result.mobile_max = snap.mobile_max;
      }
      if (snap.balance && snap.balance > 0) {
        result.points_after = snap.balance;
      }
      result.bing_star_points = Math.max(result.bing_star_points, snap.bing_star_points);
      result.edge_browsing_done = result.edge_browsing_done || snap.edge_browsing_done;
      result.visual_search_done = result.visual_search_done || snap.visual_search_done;
      result.vs_done = result.visual_search_done;
    }

    let preloadedEdgeMinutes: number | undefined = undefined;
    if (plan.run_edge_browsing && desktopCtx && desktopPage && !desktopPage.isClosed()) {
      preloadedEdgeMinutes = await readEdgeBrowsingMinutes(desktopPage);
    }

    await safeCloseContext(desktopCtx, 5000);
    desktopCtx = null;
    desktopPage = null;

    // 4. Edge Browsing Streak (6-minute visible Desktop Edge slice)
    if (plan.run_edge_browsing) {
      await runEdgeBrowsingSlice(plan, result, preloadedEdgeMinutes);
    }

    // 5. Mobile Search (separate profile & mobile emulation, Autocomplete disabled)
    if ((plan.mobile_queries || []).length > 0) {
      if ((plan.pc_queries || []).length > 0) {
        await sleep(3000);
      }
      const mLaunched = await launchMobileContext(plan.mobile_profile_dir, plan.headless, plan.account);
      mobileCtx = mLaunched.context;
      await runMobileSearch(mobileCtx, mLaunched.page, plan, result);
      // Read updated PC + Mobile search progress right after Mobile Search finishes
      if (!mLaunched.page.isClosed()) {
        const mSnap = await readDailyProgress(mLaunched.page, result.points_after || result.points_before).catch(() => null);
        if (mSnap) {
          if (mSnap.found_pc) {
            result.pc_cur = Math.max(result.pc_cur, mSnap.pc_cur);
            result.pc_max = mSnap.pc_max;
          }
          if (mSnap.found_mobile) {
            result.mobile_cur = Math.max(result.mobile_cur, mSnap.mobile_cur);
            result.mobile_max = mSnap.mobile_max;
          }
          if (mSnap.balance && mSnap.balance > 0) {
            result.points_after = Math.max(result.points_after, mSnap.balance);
          }
        }
      }
      await safeCloseContext(mobileCtx, 5000);
      mobileCtx = null;
    }

    // 6. Microsoft Rewards Desktop App (isolated CDP sweep)
    if (plan.run_rewards_app) {
      result.rewards_app_ran = true;
      try {
        const appRes = await runRewardsAppSweep(plan);
        result.rewards_app_ran = true;
        result.rewards_app_done = appRes.done;
        if (appRes.attemptedOffersAdded.length > 0) {
          result.attempted_app_offers_added.push(...appRes.attemptedOffersAdded);
        }
        if (appRes.points > 0) {
          result.rewards_app_points = appRes.points;
          result.points_after = Math.max(result.points_after, appRes.points);
        }
        if (appRes.errors.length > 0) {
          result.errors.push(...appRes.errors);
        }
      } catch (appErr) {
        const msg = appErr instanceof Error ? appErr.message : String(appErr);
        log(`[RewardsApp] Unhandled sweep error: ${msg}`);
        result.errors.push(msg);
      }
    }

    const isEmergency = process.env.MS_REWARDS_EMERGENCY === "1";
    const totalCompleted = result.pc_completed + result.mobile_completed;
    const totalPlanned = (plan.pc_queries || []).length + (plan.mobile_queries || []).length;
    if (totalPlanned > 0 && totalCompleted < totalPlanned && result.status === "ok") {
      result.status = totalCompleted > 0 ? "partial" : "error";
    }
    if (!isEmergency && totalCompleted > 0 && result.points_after <= result.points_before) {
      result.cooldown_detected = true;
    }
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    log(`Fatal worker error: ${msg}`);
    result.errors.push(msg);
    result.status = result.pc_completed + result.mobile_completed > 0 ? "partial" : "error";
    exitCode = result.status === "error" ? 1 : 0;
  } finally {
    await safeCloseContext(desktopCtx, 5000);
    await safeCloseContext(mobileCtx, 5000);
    result.finished_at = new Date().toISOString();
    atomicWriteJson(outPath, result);
    log(
      `Saved worker_result.json (status=${result.status}, pc=${result.pc_completed}, mobile=${result.mobile_completed}, edge_min=${result.edge_browsing_minutes}, rewards_app=${result.rewards_app_done})`
    );
    process.exit(exitCode);
  }
}

void main();
