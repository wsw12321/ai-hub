"use strict";
// Synthetic browser regressions for the official discount; no live account,
// balance or key is used. Run with PLAYWRIGHT_MODULE pointing at Playwright;
// SCREENSHOT_DIR overrides where the screenshots go.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const assets = path.join(__dirname, "../assets");
const screenshots = process.env.SCREENSHOT_DIR || path.join(__dirname, "../../../docs/screenshots");
const source = fs.readFileSync(path.join(assets, "app.js"), "utf8");
const app = source.slice(0, source.lastIndexOf("\nstart().catch("));
const origin = "http://127.0.0.1:8765";
const owner = {id: "synthetic-owner", username: "lin", display_name: "林同学", role: "owner", status: "active"};
const member = {id: "synthetic-member", username: "chen", display_name: "陈同学", role: "member", status: "active"};
const standard = {id: "standard", name: "默认渠道", is_default: true, revision: 3, families: {
  gpt: {enabled: true, multiplier: "0.800000000000"}, gemini: {enabled: true, multiplier: "1.000000000000"}, claude: {enabled: true, multiplier: "0.900000000000"},
}};
const officialPlans = [
  {id: "plan-month", name: "创作月卡", tier: "month", period_days: 31, price_usd: "20.000000000000", allowance_usd: "100.000000000000", model_ids: ["family:gpt", "family:claude", "gemini-example"], min_period_count: 1, active: true, version: 4},
  {id: "plan-ten", name: "十日体验", tier: "custom", period_days: 10, price_usd: "8.000000000000", allowance_usd: "30.000000000000", model_ids: ["family:gpt"], min_period_count: 1, active: true, version: 2},
  {id: "plan-day", name: "轻量日卡", tier: "day", period_days: 1, price_usd: "0.990000000000", allowance_usd: "3.000000000000", model_ids: ["gpt-example"], min_period_count: 2, active: true, version: 1},
  {id: "plan-custom", name: "自选额度包", tier: "custom", period_days: 10, amount_tiers: [{threshold_usd: "10", multiplier: "1.5"}, {threshold_usd: "50", multiplier: "2"}], model_ids: ["family:gpt"], min_period_count: 1, active: true, version: 1},
].map((plan) => ({...plan, platform: true, channel_id: standard.id, channel: standard, providers: [], third_party_api: false, own: false}));
const sellerPlan = {id: "seller-plan", name: "Alice 的 Claude 包", platform: false, seller_name: "Alice", description: "官方 Claude 账号，晚间高峰也稳定。",
  price_usd: "12.000000000000", tier: "week", period_days: 7, allowance_usd: "40.000000000000", min_period_count: 1, active: true, version: 3,
  model_ids: ["family:claude"], providers: [{provider: "anthropic", official: 2, third_party: 0}], third_party_api: false, own: false};
const billing = (user) => ({user, subscriptions: [], cash_preferences: {priority: 100, charge_enabled: true}, cash_balance_usd: "128.123456789012",
  ledger_entries: [], pagination: {offset: 0, limit: 50, has_more: false}});

// round(price × ratio) to 12 decimals, half up, as the server charges it.
function discountedPrice(price, ratio) {
  const [whole, fraction = ""] = price.split(".");
  const [ratioWhole, ratioFraction = ""] = ratio.split(".");
  const product = BigInt(whole + fraction.padEnd(12, "0")) * BigInt(ratioWhole + ratioFraction.padEnd(6, "0"));
  const digits = ((product + 500000n) / 1000000n).toString().padStart(13, "0");
  return `${digits.slice(0, -12)}.${digits.slice(-12)}`;
}

function decimalTimes(value, count) {
  const [whole, fraction = ""] = value.split(".");
  const digits = (BigInt(whole + fraction) * BigInt(count)).toString().padStart(fraction.length + 1, "0");
  return fraction ? `${digits.slice(0, -fraction.length)}.${digits.slice(-fraction.length)}` : digits;
}

async function main() {
  fs.mkdirSync(screenshots, {recursive: true});
  const browser = await chromium.launch({headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE});
  // The server side of the synthetic gateway: one discount shared by both pages.
  let discount = {enabled: true, ratio: "0.85", revision: 2, updated_at: "2099-01-01T00:00:00Z"};
  const writes = [], events = [];
  let failNextDiscountSave = false;
  try {
    const open = async (user, viewport, marketplace) => {
      const page = await browser.newPage({viewport, locale: "zh-CN", timezoneId: "Asia/Shanghai"});
      const errors = [];
      page.on("pageerror", (error) => errors.push(error.message));
      page.on("dialog", (dialog) => dialog.accept());
      await page.route("**/*", async (route) => {
        const request = route.request(), url = new URL(request.url());
        assert.equal(url.origin, origin);
        const send = (value, status = 200, contentType = "application/json") =>
          route.fulfill({status, contentType, body: typeof value === "string" ? value : JSON.stringify(value)});
        if (url.pathname === "/") return send(fs.readFileSync(path.join(assets, "index.html"), "utf8"), 200, "text/html");
        if (url.pathname.startsWith("/static/")) {
          const name = path.basename(url.pathname);
          return send(name === "app.js" ? app : fs.readFileSync(path.join(assets, name), "utf8"), 200,
            name.endsWith(".css") ? "text/css" : name.endsWith(".svg") ? "image/svg+xml" : "application/javascript");
        }
        if (url.pathname === "/favicon.ico") return route.fulfill({status: 204});
        const method = request.method();
        if (method === "GET") {
          if (url.pathname === "/admin/billing/plans") return send({plans: officialPlans, official_discount: discount});
          if (url.pathname === "/admin/market/plans") return send({plans: [...officialPlans, sellerPlan]});
          if (url.pathname === "/admin/billing/me") return send(billing(user));
          if (url.pathname === "/admin/usage") return send({summary: {requests: 0, tokens: 0, error_rate: 0}, requests: []});
          return send({});
        }
        if (url.pathname === "/auth/password/reauth") {
          events.push("verified");
          return send({ok: true});
        }
        const body = request.postDataJSON();
        writes.push({path: url.pathname, method, body, raw: request.postData()});
        if (url.pathname === "/admin/billing/official-discount") {
          assert.equal(method, "PUT");
          assert.equal(user.role, "owner");
          assert.deepEqual(Object.keys(body).sort(), ["enabled", "operation_id", "ratio", "revision"]);
          assert.match(body.operation_id, /^[a-f0-9-]{36}$/);
          events.push("discount-write");
          if (failNextDiscountSave) { failNextDiscountSave = false; return send({error: {code: "internal_error", message: "模拟网关超时"}}, 503); }
          if (body.revision !== discount.revision) return send({error: {code: "official_discount_conflict", message: "折扣设置已在其他页面修改，请刷新后重试"}}, 409);
          discount = {enabled: body.enabled, ratio: body.ratio, revision: discount.revision + 1, updated_at: "2099-01-02T00:00:00Z"};
          return send({official_discount: discount});
        }
        if (url.pathname === "/admin/billing/me/purchases") {
          const plan = [...officialPlans, sellerPlan].find((item) => item.id === body.plan_id);
          const effective = discount.enabled && discount.ratio !== "1" ? discount.ratio : "1";
          if (plan.platform !== false && (body.discount_ratio ?? "1") !== effective) {
            return send({error: {code: "official_discount_changed", message: "官方折扣已变更，请刷新后重新确认价格"}}, 409);
          }
          const quantity = body.quantity ?? 1, units = body.period_count * quantity;
          const listTotal = decimalTimes(plan.price_usd, units);
          const unit = body.discount_ratio ? discountedPrice(plan.price_usd, body.discount_ratio) : plan.price_usd;
          const subscriptions = Array.from({length: quantity}, (_, index) => ({id: `bought-${index + 1}`, name: plan.name, enabled: true}));
          return send({plan, period_count: body.period_count, quantity, total_usd: decimalTimes(unit, units), balance_usd: "32.123456789012",
            subscription: subscriptions[0], subscriptions,
            ...(body.discount_ratio ? {discount: {ratio: body.discount_ratio, revision: discount.revision, unit_price_usd: unit, list_total_usd: listTotal}} : {})});
        }
        return send({ok: true});
      });
      await page.goto(`${origin}/#plans`);
      const session = {user, recently_verified: true, login_methods: {password: true}, devices: [], projects: [], api_keys: [], passkeys: [],
        marketplace, promotions: {official_discount: discount, default_channel: standard}};
      await page.evaluate(async (value) => {
        bindUI(); initializeDateFilters(); renderState(value);
        await Promise.all([loadBillingPlans(), loadBillingDetail()]);
        setConnection("已连接", "ok");
      }, session);
      await page.waitForFunction(() => !billingPlansLoading && !billingDetailLoading);
      return {page, errors};
    };
    const settled = (page) => page.waitForFunction(() => !billingPlanOperation?.busy && !billingPlansLoading && !billingDetailLoading && !officialDiscountOperation);
    // REVIEW_SCREENSHOTS=1 also writes dark-theme and Owner mobile captures
    // for visual review; the published set is the light desktop, mobile and
    // purchase captures.
    const review = Boolean(process.env.REVIEW_SCREENSHOTS);
    // Dialogs fade in and theme colors transition; capture the settled frame.
    const still = (page) => page.waitForFunction(() => document.getAnimations().every((animation) => animation.playState !== "running" || animation.effect?.getTiming().iterations === Infinity), null, {timeout: 2000}).catch(() => {});
    const capture = async (page, name, fullPage, reviewOnly = false) => {
      await page.evaluate(() => { hide("notice"); document.activeElement?.blur(); window.scrollTo(0, 0); });
      await still(page);
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, `${name}: horizontal overflow`);
      if (reviewOnly && !review) return;
      await page.screenshot({path: path.join(screenshots, `${name}.png`), fullPage});
      if (!review) return;
      await page.evaluate(() => { document.documentElement.dataset.theme = "dark"; });
      await still(page);
      await page.screenshot({path: path.join(screenshots, `${name}-dark.png`), fullPage});
      await page.evaluate(() => { document.documentElement.dataset.theme = "light"; });
      await still(page);
    };
    const card = (page, id) => page.locator(`.billing-plan-card[data-plan-i-d="${id}"]`);

    // The Owner changes the discount from 8.5 to 8 折, after recent verification and one unknown failure.
    const ownerView = await open(owner, {width: 1440, height: 1000}, {enabled: false});
    const ownerPage = ownerView.page;
    const banner = ownerPage.locator("#promotion-banner");
    const form = ownerPage.locator("#official-discount-form");
    await banner.waitFor({state: "visible"});
    assert.match(await banner.textContent(), /购买或续费官方套餐享 8\.5 折/);
    assert.match(await banner.textContent(), /默认渠道降价：GPT 0\.8×（8 折）、Claude 0\.9×（9 折），绑定默认渠道的官方套餐额度消耗更少。/);
    assert.equal(await ownerPage.locator("#official-discount-panel").isVisible(), true);
    assert.equal(await form.locator('[name="enabled"]').isChecked(), true);
    assert.equal(await form.locator('[name="ratio"]').inputValue(), "0.85");
    assert.equal(await ownerPage.locator("#official-discount-status").textContent(), "已开启 · 官方 8.5 折");
    assert.equal(await card(ownerPage, "plan-month").locator(".price-current").textContent(), "US$17.00");
    await form.locator('[name="ratio"]').fill("0");
    await form.locator("#official-discount-save").click();
    assert.match(await form.locator(".form-message").textContent(), /折扣比须大于 0 且不超过 1/);
    assert.equal(writes.length, 0);
    await form.locator('[name="ratio"]').fill("0.80");
    assert.equal(await ownerPage.locator("#official-discount-preview").textContent(), "8 折 · 例：US$10.00 → US$8.00");
    await ownerPage.evaluate(() => { state.recently_verified = false; });
    failNextDiscountSave = true;
    await form.locator("#official-discount-save").click();
    await ownerPage.locator("#reauth-dialog").waitFor({state: "visible"});
    assert.equal(writes.length, 0);
    await ownerPage.locator('#reauth-form input[name="password"]').fill("synthetic-password");
    await ownerPage.locator('#reauth-form button[type="submit"]').click();
    await form.locator(".form-message").getByText(/模拟网关超时/).waitFor();
    assert.deepEqual(events.slice(0, 2), ["verified", "discount-write"]);
    await form.locator("#official-discount-save").click();
    await form.locator(".form-message").getByText(/已保存：官方套餐 8 折/).waitFor();
    await settled(ownerPage);
    assert.equal(writes.length, 2);
    assert.equal(writes[0].raw, writes[1].raw);
    assert.deepEqual({...writes[1].body, operation_id: ""}, {enabled: true, ratio: "0.8", revision: 2, operation_id: ""});
    assert.equal(discount.revision, 3);
    assert.match(await banner.textContent(), /购买或续费官方套餐享 8 折/);
    assert.equal(await ownerPage.locator("#official-discount-status").textContent(), "已开启 · 官方 8 折");
    const month = card(ownerPage, "plan-month");
    assert.equal(await month.getAttribute("data-discount"), "0.8");
    assert.equal(await month.locator(".price-original").textContent(), "US$20.00");
    assert.equal(await month.locator(".price-current").textContent(), "US$16.00");
    assert.equal(await month.locator(".price-saving").textContent(), "每期立省 US$4.00");
    assert.equal(await card(ownerPage, "plan-day").locator(".price-current").textContent(), "US$0.792");
    // A custom-amount plan has no list price to strike through; the buyer's amount is discounted.
    assert.equal(await card(ownerPage, "plan-custom").locator("del").count(), 0);
    assert.equal(await card(ownerPage, "plan-custom").locator(".price-saving").textContent(), "按所填金额的 8 折扣款，额度按所填金额计算");
    await capture(ownerPage, "official-discount-desktop", true);
    await ownerPage.setViewportSize({width: 390, height: 844});
    await capture(ownerPage, "official-discount-owner-mobile", true, true);
    // Dismissing hides the banner until its content changes.
    await banner.locator(".promotion-banner-close").focus();
    await ownerPage.keyboard.press("Enter");
    assert.equal(await banner.isVisible(), false);
    assert.equal(await ownerPage.evaluate(() => document.activeElement?.id), "content");
    await ownerPage.evaluate(() => adoptPromotions({official_discount: officialDiscountView, default_channel: defaultChannelView}));
    assert.equal(await banner.isVisible(), false);
    assert.deepEqual(ownerView.errors, []);
    await ownerPage.close();

    // A member buys an official plan at the discounted price; the seller plan stays at list price.
    const memberView = await open(member, {width: 1440, height: 1000}, {enabled: true, max_accounts_per_user: 2, max_egress_servers_per_user: 1});
    const memberPage = memberView.page;
    assert.equal(await memberPage.locator("#official-discount-panel").isVisible(), false);
    assert.match(await memberPage.locator("#promotion-banner").textContent(), /购买或续费官方套餐享 8 折/);
    assert.equal(await card(memberPage, "seller-plan").locator("del").count(), 0);
    assert.match(await card(memberPage, "seller-plan").textContent(), /US\$12\.00 \/ 期/);
    await memberPage.locator('[data-billing-buy="plan-month"]').click();
    const dialog = memberPage.locator("#billing-purchase-dialog");
    await dialog.waitFor({state: "visible"});
    await dialog.locator('[name="quantity"]').fill("2");
    await dialog.locator('[name="period_count"]').fill("3");
    assert.match(await memberPage.locator("#billing-purchase-plan").textContent(), /创作月卡 · 每期原价US\$20\.00折后价US\$16\.00（官方 8 折）/);
    const summary = await memberPage.locator("#billing-purchase-summary").textContent();
    assert.match(summary, /本次金额：US\$16\.00 × 3 期 × 2 份 = US\$96\.00/);
    assert.match(summary, /原价US\$120\.00· 官方 8 折 · 节省 US\$24\.00/);
    await dialog.locator('[name="confirmed"]').check();
    await capture(memberPage, "official-discount-purchase", false);
    await dialog.locator("#billing-purchase-submit").click();
    await dialog.waitFor({state: "hidden"});
    await settled(memberPage);
    const purchase = writes.at(-1);
    assert.equal(purchase.path, "/admin/billing/me/purchases");
    assert.equal(purchase.body.discount_ratio, "0.8");
    assert.equal(purchase.body.period_count, 3);
    assert.equal(purchase.body.quantity, 2);
    assert.match(await memberPage.locator("#billing-plan-message").textContent(), /已购买 2 个独立订阅，已扣款 US\$96\.00（原价 US\$120\.00，官方 8 折）/);
    await memberPage.setViewportSize({width: 390, height: 844});
    await memberPage.evaluate(() => billingPlanMessage());
    await capture(memberPage, "official-discount-mobile", true);

    // The Owner changes the ratio while the member's dialog is open: the server refuses the old price.
    await memberPage.setViewportSize({width: 1440, height: 1000});
    await memberPage.locator('[data-billing-buy="plan-ten"]').click();
    discount = {...discount, ratio: "0.75", revision: discount.revision + 1};
    await dialog.locator('[name="confirmed"]').check();
    await dialog.locator("#billing-purchase-submit").click();
    await dialog.waitFor({state: "hidden"});
    await settled(memberPage);
    assert.equal(writes.at(-1).body.discount_ratio, "0.8");
    assert.equal(await memberPage.locator("#billing-plan-message").textContent(), "官方折扣已变更，请重新确认价格。");
    assert.equal(await card(memberPage, "plan-ten").locator(".price-current").textContent(), "US$6.00");
    assert.match(await memberPage.locator("#promotion-banner").textContent(), /享 7\.5 折/);
    assert.deepEqual(memberView.errors, []);
    console.log("Official discount: banner, discounted cards, multi-copy purchase quote, Owner reauthentication with stable retry, changed-discount refusal and desktop/mobile screenshots passed.");
  } finally {
    await browser.close();
  }
}

main().catch((error) => { console.error(error); process.exitCode = 1; });
