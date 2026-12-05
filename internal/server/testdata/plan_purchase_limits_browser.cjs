"use strict";
// Synthetic browser check of plan purchase limits; every request is
// intercepted and no live account, balance or key is used.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const assets = path.join(__dirname, "../assets");
const screenshots = process.env.SCREENSHOT_DIR || path.join(__dirname, "../../../docs/screenshots/plan-purchase-limits");
const source = fs.readFileSync(path.join(assets, "app.js"), "utf8");
const app = source.slice(0, source.lastIndexOf("\nstart().catch("));
const owner = {id: "synthetic-owner", username: "lin", display_name: "林同学", role: "owner", status: "active"};
const member = {id: "synthetic-member", username: "chen", display_name: "陈同学", role: "member", status: "active"};
const models = [{id: "gpt-example", group: "GPT"}, {id: "claude-example", group: "Claude"}];
const channel = {id: "default", name: "默认渠道", is_default: true, revision: 1, families: {
  gpt: {enabled: true, multiplier: "1"}, gemini: {enabled: true, multiplier: "1"}, claude: {enabled: true, multiplier: "1"},
}};
const since = "2099-01-01T08:00:00Z";
const basePlans = () => [
  {id: "plan-limited", name: "限量月卡", tier: "month", period_days: 31, price_usd: "20", allowance_usd: "100", model_ids: ["family:gpt"],
    min_period_count: 1, active: true, version: 3, purchase_limit: 10, purchased_count: 10, purchases_remaining: 0, purchases_counted_since: since},
  {id: "plan-open", name: "日常周卡", tier: "week", period_days: 7, price_usd: "5", allowance_usd: "20", model_ids: ["family:claude"],
    min_period_count: 1, active: true, version: 1, purchased_count: 7, purchases_counted_since: since},
  {id: "plan-few", name: "尝鲜日卡", tier: "day", period_days: 1, price_usd: "1", allowance_usd: "4", model_ids: ["gpt-example"],
    min_period_count: 1, active: true, version: 2, purchase_limit: 50, purchased_count: 48, purchases_remaining: 2, purchases_counted_since: since},
].map((plan) => ({...plan, channel_id: channel.id, channel}));

// Members see the limit and what is left, never the count (the server strips it).
const buyerView = (plans) => plans.map(({purchased_count: _, purchases_counted_since: __, ...plan}) => plan);

async function open(browser, user, viewport) {
  const page = await browser.newPage({viewport, locale: "zh-CN", timezoneId: "Asia/Shanghai"});
  const errors = [], writes = [];
  let plans = basePlans();
  const session = {user, recently_verified: true, recent_verification_required: user.role === "owner", login_methods: {password: true},
    devices: [], projects: [], api_keys: [], passkeys: []};
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("dialog", (dialog) => dialog.accept());
  await page.route("**/*", async (route) => {
    const request = route.request(), url = new URL(request.url());
    const send = (value, type = "application/json") => route.fulfill({status: 200, contentType: type, body: typeof value === "string" ? value : JSON.stringify(value)});
    if (url.pathname === "/") return send(fs.readFileSync(path.join(assets, "index.html"), "utf8"), "text/html");
    if (url.pathname.startsWith("/static/")) {
      const name = path.basename(url.pathname);
      return send(name === "app.js" ? app : fs.readFileSync(path.join(assets, name), "utf8"), name.endsWith("css") ? "text/css" : name.endsWith("svg") ? "image/svg+xml" : "application/javascript");
    }
    if (url.pathname === "/favicon.ico") return route.fulfill({status: 204});
    if (request.method() === "GET") {
      if (url.pathname === "/admin/state") return send(session);
      if (url.pathname === "/admin/model-catalog") return send({models});
      if (url.pathname === "/admin/billing/plans") return send({plans: user.role === "owner" ? plans : buyerView(plans)});
      if (url.pathname === "/admin/billing/channels") return send({channels: [channel]});
      if (url.pathname === "/admin/billing/me") return send({user, subscriptions: [], cash_preferences: {priority: 100, charge_enabled: true},
        cash_balance_usd: "200", ledger_entries: [], pagination: {offset: 0, limit: 50, has_more: false}});
      if (url.pathname === "/admin/billing/users") return send({users: [owner, member].map((item) => ({...item, cash_balance_usd: "200"}))});
      return send({});
    }
    const body = request.postDataJSON();
    writes.push({path: url.pathname, method: request.method(), raw: request.postData(), body});
    const reset = url.pathname.match(/^\/admin\/billing\/plans\/([^/]+)\/purchases\/reset$/);
    if (reset) {
      const plan = plans.find((item) => item.id === reset[1]);
      Object.assign(plan, {purchased_count: 0, purchases_counted_since: "2099-01-02T08:00:00Z"});
      if (plan.purchase_limit) plan.purchases_remaining = plan.purchase_limit;
      return send({plan_id: plan.id, purchase_limit: plan.purchase_limit || 0, purchased_count: 0, purchases_counted_since: plan.purchases_counted_since, purchases_remaining: plan.purchases_remaining});
    }
    const edit = url.pathname.match(/^\/admin\/billing\/plans\/([^/]+)$/);
    if (edit && request.method() === "PUT") {
      const plan = plans.find((item) => item.id === edit[1]);
      Object.assign(plan, {purchase_limit: body.purchase_limit, purchases_remaining: Math.max(body.purchase_limit - plan.purchased_count, 0)});
      return send(plan);
    }
    return send({ok: true});
  });
  await page.goto("http://127.0.0.1:8765/#plans");
  await page.evaluate(async (value) => {
    bindUI(); initializeDateFilters(); renderState(value);
    await Promise.all([loadBillingPlans(), loadBillingDetail(), value.user.role === "owner" ? loadBillingUsers() : null]);
    setConnection("已连接", "ok");
  }, session);
  await page.waitForSelector('[data-section="plans"]:visible');
  await page.waitForFunction(() => !billingPlansLoading && !billingDetailLoading);
  return {page, errors, writes};
}

async function snapshot(page, name) {
  await page.evaluate(() => hide("notice"));
  await page.waitForFunction(() => document.getAnimations().every((animation) => animation.playState !== "running" || animation.effect?.getTiming().iterations === Infinity), null, {timeout: 2000}).catch(() => {});
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, "viewport overflow");
  await page.screenshot({path: path.join(screenshots, `${name}.png`), fullPage: false});
}

const card = (page, id) => page.locator(`.billing-plan-card[data-plan-i-d="${id}"]`);

async function main() {
  fs.mkdirSync(screenshots, {recursive: true});
  const browser = await chromium.launch({headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE});
  try {
    // The Owner sees how many were bought, resets the count and edits the limit.
    const ownerView = await open(browser, owner, {width: 1440, height: 1000});
    let {page} = ownerView;
    assert.match(await card(page, "plan-limited").textContent(), /已购 10 \/ 限购 10 份/);
    assert.match(await card(page, "plan-limited").textContent(), /已售罄/);
    assert.equal(await card(page, "plan-limited").locator("[data-billing-buy]").count(), 0);
    assert.match(await card(page, "plan-open").textContent(), /已购 7 份 · 不限购/);
    assert.equal(await card(page, "plan-open").locator("[data-billing-buy]").count(), 1);
    await snapshot(page, "owner-plans-desktop");
    await card(page, "plan-limited").getByRole("button", {name: "重置已购"}).click();
    await page.waitForFunction(() => !billingPlansLoading);
    await page.waitForSelector('.billing-plan-card[data-plan-i-d="plan-limited"] [data-billing-buy]');
    const resetWrite = ownerView.writes.find((write) => write.path.endsWith("/purchases/reset"));
    assert.deepEqual({path: resetWrite.path, method: resetWrite.method, raw: resetWrite.raw}, {path: "/admin/billing/plans/plan-limited/purchases/reset", method: "POST", raw: "{}"});
    assert.match(await card(page, "plan-limited").textContent(), /已购 0 \/ 限购 10 份/);
    assert.match(await page.locator("#billing-plan-message").textContent(), /已购数量重设为 0/);
    await card(page, "plan-limited").getByRole("button", {name: "编辑套餐"}).click();
    await page.waitForSelector("#billing-plan-dialog[open]");
    const limit = page.locator("#billing-plan-dialog").getByLabel("限购数量（份）");
    assert.equal(await limit.inputValue(), "10");
    await limit.fill("25");
    await page.locator('#billing-plan-form [name="reason"]').fill("加量");
    await snapshot(page, "owner-editor-desktop");
    await page.locator("#billing-plan-submit").click();
    await page.waitForFunction(() => !billingPlanOperation && !billingPlansLoading);
    const editWrite = ownerView.writes.find((write) => write.method === "PUT");
    assert.equal(editWrite.body.purchase_limit, 25);
    assert.deepEqual(ownerView.errors, []);
    await page.close();

    // A member sees what is left, cannot buy a sold-out plan, and cannot
    // order more than what is left.
    for (const [name, viewport] of [["desktop", {width: 1440, height: 1000}], ["mobile", {width: 390, height: 844}]]) {
      const memberView = await open(browser, member, viewport);
      page = memberView.page;
      const text = await page.locator("#billing-plans").textContent();
      assert.doesNotMatch(text, /已购/);
      assert.match(await card(page, "plan-limited").textContent(), /限购 10 份 · 已售罄/);
      assert.equal(await card(page, "plan-limited").locator("[data-billing-buy]").count(), 0);
      assert.match(await card(page, "plan-few").textContent(), /限购 50 份 · 剩余 2 份/);
      assert.equal(await card(page, "plan-few").getByRole("button", {name: "重置已购"}).count(), 0);
      await snapshot(page, `member-plans-${name}`);
      await card(page, "plan-few").locator("[data-billing-buy]").click();
      await page.waitForSelector("#billing-purchase-dialog[open]");
      assert.equal(await page.locator('#billing-purchase-form [name="quantity"]').getAttribute("max"), "2");
      assert.match(await page.locator("#billing-purchase-minimum").textContent(), /剩余 2 份/);
      await page.locator('#billing-purchase-form [name="quantity"]').fill("3");
      await page.locator('#billing-purchase-form [name="quantity"]').dispatchEvent("input");
      await page.waitForFunction(() => /剩余可购 2 份/.test(document.getElementById("billing-purchase-summary").textContent));
      await snapshot(page, `member-purchase-${name}`);
      assert.equal(memberView.writes.length, 0);
      assert.deepEqual(memberView.errors, []);
      await page.close();
    }
    console.log("plan purchase limits: Owner count, reset and edit; buyer limit, sold out and quantity cap");
  } finally {
    await browser.close();
  }
}

main().catch((error) => { console.error(error); process.exitCode = 1; });
