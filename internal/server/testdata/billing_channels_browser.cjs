"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const assets = path.join(__dirname, "../assets");
const screenshots = process.env.SCREENSHOT_DIR || path.join(__dirname, "../../../docs/screenshots");
const source = fs.readFileSync(path.join(assets, "app.js"), "utf8");
const app = source.slice(0, source.lastIndexOf("\nstart().catch("));
const owner = {id: "synthetic-owner", username: "lin", display_name: "林同学", role: "owner", status: "active"};
const session = {user: owner, recently_verified: true, login_methods: {password: true}, devices: [], projects: [], api_keys: [], passkeys: []};
const channelPath = "/admin/billing/channels";
const standard = {id: "standard", name: "默认渠道", is_default: true, revision: 1, families: {
  gpt: {enabled: true, multiplier: "1"}, gemini: {enabled: true, multiplier: "1"}, claude: {enabled: true, multiplier: "1"},
}};
const discount = {id: "discount", name: "轻量创作", is_default: false, revision: 2, families: {
  gpt: {enabled: true, multiplier: "0.8"}, gemini: {enabled: true, multiplier: "0.75"}, claude: {enabled: false, multiplier: "1"},
}};
const premium = {id: "premium", name: "高级推理", is_default: false, revision: 1, families: {
  gpt: {enabled: true, multiplier: "1.2"}, gemini: {enabled: false, multiplier: "1"}, claude: {enabled: true, multiplier: "1.5"},
}};

async function main() {
  const browser = await chromium.launch({headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE});
  try {
    const page = await browser.newPage({viewport: {width: 1440, height: 1000}, locale: "zh-CN", timezoneId: "Asia/Shanghai"});
    const errors = [], writes = [], events = [], channels = [standard, discount, premium];
    let failSave = false;
    let reads = 0;
    page.on("pageerror", (error) => errors.push(error.message));
    page.on("dialog", (dialog) => dialog.accept());
    await page.route("**/*", async (route) => {
      const request = route.request(), url = new URL(request.url());
      assert.equal(url.origin, "http://127.0.0.1:8765");
      const send = (value, status = 200, contentType = "application/json") =>
        route.fulfill({status, contentType, body: typeof value === "string" ? value : JSON.stringify(value)});
      if (url.pathname === "/") return send(fs.readFileSync(path.join(assets, "index.html"), "utf8"), 200, "text/html");
      if (url.pathname.startsWith("/static/")) {
        const name = path.basename(url.pathname);
        return send(name === "app.js" ? app : fs.readFileSync(path.join(assets, name), "utf8"), 200,
          name.endsWith(".css") ? "text/css" : name.endsWith(".svg") ? "image/svg+xml" : "application/javascript");
      }
      if (url.pathname === "/favicon.ico") return route.fulfill({status: 204});
      if (url.pathname === channelPath && request.method() === "GET") {
        reads++;
        return send({channels});
      }
      if (url.pathname === "/auth/password/reauth") {
        events.push("verified");
        return send({ok: true});
      }
      if (url.pathname === channelPath || url.pathname.startsWith(channelPath + "/")) {
        const method = request.method(), body = request.postDataJSON();
        const id = method === "POST" ? "created" : url.pathname.split("/").pop();
        assert.match(body.operation_id, /^[a-f0-9-]{36}$/);
        writes.push({method, id, body, raw: request.postData()});
        events.push("write");
        if (failSave) return send({error: {message: "模拟保存失败"}}, 503);
        const index = channels.findIndex((channel) => channel.id === id);
        if (method === "DELETE") {
          assert.equal(body.revision, channels[index].revision);
          if (id === "discount") return send({error: {message: "渠道仍有套餐引用"}}, 409);
          channels.splice(index, 1);
          return route.fulfill({status: 204});
        }
        if (method === "PUT") assert.equal(body.revision, channels[index].revision);
        const saved = {id, name: body.name, families: body.families, is_default: channels[index]?.is_default || false,
          revision: method === "POST" ? 1 : body.revision + 1};
        if (method === "POST") channels.push(saved);
        else channels[index] = saved;
        return send({channel: saved});
      }
      if (url.pathname === "/admin/billing/me") return send({user: owner, cash_balance_usd: "0", subscriptions: []});
      if (url.pathname === "/admin/usage") return send({summary: {requests: 0, tokens: 0, error_rate: 0}, requests: []});
      return send({});
    });
    await page.goto("http://127.0.0.1:8765/#billing-channels");
    await page.evaluate((value) => { bindUI(); initializeDateFilters(); renderState(value); setConnection("已连接", "ok"); }, session);
    const card = (id) => page.locator('.billing-channel-card[data-channel-id="' + id + '"]');
    const dialog = page.locator("#billing-channel-dialog");
    const field = (name) => dialog.locator('[name="' + name + '"]');
    const save = () => dialog.locator("#billing-channel-save").click();
    const message = page.locator("#billing-channels-message");
    await card("standard").waitFor();
    assert.match(await card("standard").textContent(), /GPT1\.0×Gemini1\.0×Claude1\.0×/);
    assert.equal(await card("standard").getByRole("button", {name: "删除"}).count(), 0);
    await card("standard").getByRole("button", {name: "编辑"}).click();
    assert.equal(await field("name").isDisabled(), true);
    assert.equal(await field("gemini_enabled").isDisabled(), true);
    assert.equal(await field("gemini_enabled").isChecked(), true);
    await field("gpt_multiplier").fill("0");
    await save();
    assert.match(await dialog.locator(".form-message").textContent(), /GPT 倍率必须大于 0/);
    assert.equal(writes.length, 0);
    await page.evaluate(() => { state.recently_verified = false; });
    await field("gpt_multiplier").fill("0.950000000001");
    await save();
    await page.locator("#reauth-dialog").waitFor({state: "visible"});
    assert.equal(writes.length, 0);
    await page.locator('#reauth-form input[name="password"]').fill("synthetic-password");
    await page.locator('#reauth-form button[type="submit"]').click();
    await dialog.waitFor({state: "hidden"});
    assert.deepEqual(events.slice(0, 2), ["verified", "write"]);
    assert.equal(writes[0].body.families.gpt.multiplier, "0.950000000001");
    assert.equal(writes[0].body.families.gemini.enabled, true);
    assert.match(await card("standard").textContent(), /0\.950000000001×/);

    await page.locator("#billing-channel-create").click();
    await field("name").fill("临时渠道");
    await field("claude_enabled").uncheck();
    await field("gemini_multiplier").fill("1.125");
    failSave = true;
    await save();
    await dialog.getByText("模拟保存失败").waitFor();
    failSave = false;
    await save();
    await dialog.waitFor({state: "hidden"});
    assert.equal(writes[1].raw, writes[2].raw);
    assert.deepEqual(writes[2].body.families.claude, {enabled: false, multiplier: "1.0"});
    assert.match(await card("created").textContent(), /Claude关闭/);
    await card("created").getByRole("button", {name: "删除"}).click();
    await card("created").waitFor({state: "detached"});
    assert.match(await message.textContent(), /已删除/);
    await card("discount").getByRole("button", {name: "删除"}).click();
    await message.getByText(/渠道仍有套餐引用/).waitFor();
    assert.equal(await card("discount").count(), 1);
    await page.locator("#billing-channels-refresh").click();
    await page.waitForFunction(() => !billingChannelsLoading);
    await page.evaluate(() => hide("notice"));

    fs.mkdirSync(screenshots, {recursive: true});
    await page.screenshot({path: path.join(screenshots, "billing-channels-desktop.png"), fullPage: true});
    await page.setViewportSize({width: 390, height: 844});
    await page.evaluate(() => window.scrollTo(0, 0));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    await page.screenshot({path: path.join(screenshots, "billing-channels-mobile.png"), fullPage: true});

    const ownerReads = reads;
    await page.evaluate(() => { renderState({...state, user: {...state.user, role: "member"}}); });
    assert.equal(await page.locator('nav [data-view="billing-channels"]').isVisible(), false);
    assert.equal(await page.locator('[data-section="billing-channels"]').isVisible(), false);
    assert.equal(await page.evaluate(() => location.hash), "#overview");
    assert.equal(reads, ownerReads);
    assert.deepEqual(errors, []);
    console.log("Billing channels: default protection, validation, reauthentication, stable retry, deletion, role isolation and responsive screenshots passed.");
  } finally {
    await browser.close();
  }
}

main().catch((error) => { console.error(error); process.exitCode = 1; });
