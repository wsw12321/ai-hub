"use strict";

// Synthetic fixtures only: no real OAuth tokens, keys or egress credentials.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const assets = path.join(__dirname, "../assets");
const source = fs.readFileSync(path.join(assets, "app.js"), "utf8");
const app = source.slice(0, source.lastIndexOf("\nstart().catch("));
const origin = "http://127.0.0.1:8766";
const output = process.env.SCREENSHOT_DIR || "/tmp/gateway-tenant-provider-screenshots";
// The deployment runs Codex and Claude here, so the member has no Antigravity tab.
const marketplace = {enabled: true, member_suppliers: true, max_accounts_per_user: 5, max_egress_servers_per_user: 2, providers: ["codex", "anthropic"]};
const now = "2026-12-04T10:00:00Z";
const quota = (five, week) => ({status: "available", source: "observed", observed_at: "2026-12-04T09:52:00Z", reset_at: null, restore_at: null, changed_at: null,
  next_check_at: null, five_hour: {used_percent: five, reset_at: "2026-12-04T13:00:00Z"}, seven_day: {used_percent: week, reset_at: "2026-12-09T00:00:00Z"}});
const usage = (requests, cost, share, target) => ({request_count: requests, error_count: 0, input_tokens: requests * 2100, cached_input_tokens: requests * 900,
  cache_write_tokens: 0, cache_write_5m_tokens: 0, cache_write_1h_tokens: 0, output_tokens: requests * 340, reasoning_tokens: requests * 60,
  equivalent_cost_usd: cost, rolling_cost_usd: cost, rolling_cost_share: share, target_share: target, last_synced_at: "2026-12-04T09:58:00Z"});
const node = {id: "44444444-4444-4444-8444-444444444444", name: "家里的出口", protocol: "ss", server: "203.0.113.20", port: 8388, cipher: "aes-256-gcm",
  username: "", udp: false, has_password: true, revision: 3, bound_accounts: 1};
const accounts = [
  {id: "a000000000000001", provider: "codex", credential_kind: "oauth", alias: "主力 Plus", display_name: "", email_masked: "a***@example.test", plan: "plus",
    status: "available", cliproxy_status: "active", gateway_manual_status: "enabled", gateway_quota_status: "available", admin_suspended: false, can_manage: true,
    concurrent_limit: 2, allocation_weight: 3, egress_server_id: node.id, egress_server_name: node.name, ...usage(128, "3.42", "0.917", "0.75"), quota_guard: quota(38, 61)},
  {id: "a000000000000002", provider: "anthropic", credential_kind: "oauth", alias: "", display_name: "", email_masked: "c***@example.test", plan: "unknown",
    status: "unavailable", cliproxy_status: "active", gateway_manual_status: "manual_disabled", gateway_quota_status: "available", admin_suspended: true, can_manage: true,
    concurrent_limit: 1, allocation_weight: 1, egress_server_id: "", egress_server_name: "", ...usage(0, "0", "0", "0"), quota_guard: quota(0, 12)},
  {id: "a000000000000004", provider: "anthropic", credential_kind: "oauth", alias: "Claude Max", display_name: "", email_masked: "m***@example.test", plan: "max",
    status: "available", cliproxy_status: "active", gateway_manual_status: "enabled", gateway_quota_status: "available", admin_suspended: false, can_manage: true,
    concurrent_limit: 2, allocation_weight: 1, egress_server_id: node.id, egress_server_name: node.name, ...usage(46, "5.10", "1", "1"), quota_guard: quota(52, 30)},
  {id: "a000000000000003", provider: "codex", credential_kind: "supplier", alias: "备用 API", display_name: "supplier-a000000000000003", email_masked: "",
    plan: "unknown", status: "available", cliproxy_status: "active", gateway_manual_status: "enabled", gateway_quota_status: "available", admin_suspended: false,
    can_manage: true, concurrent_limit: 4, allocation_weight: 1, egress_server_id: "", egress_server_name: "", supplier_models: ["gpt-5.4", "gpt-5.4-mini"],
    ...usage(12, "0.31", "0.083", "0.25"), quota_guard: null},
];
const tenantAccounts = [
  {id: "a000000000000001", provider: "codex", credential_kind: "oauth", owner_user_id: "alice-id", owner_username: "alice", owner_display_name: "Alice",
    display_name: "", alias: "主力 Plus", email_masked: "a***@example.test", plan: "plus", status: "available", admin_suspended: false,
    egress_server_id: node.id, egress_server_name: node.name},
  {id: "b000000000000002", provider: "anthropic", credential_kind: "oauth", owner_user_id: "bob-id", owner_username: "bob", owner_display_name: "Bob",
    display_name: "", alias: "", email_masked: "b***@example.test", plan: "unknown", status: "unavailable", admin_suspended: true,
    egress_server_id: "", egress_server_name: ""},
];

async function dashboard(browser, viewport, user, hash, handler) {
  const page = await browser.newPage({viewport, locale: "zh-CN"});
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.route("**/*", async route => {
    const request = route.request(), url = new URL(request.url());
    assert.equal(url.origin, origin);
    const send = (body, status = 200, contentType = "application/json") => route.fulfill({status, contentType, body: typeof body === "string" ? body : JSON.stringify(body)});
    if (url.pathname === "/") return send(fs.readFileSync(path.join(assets, "index.html"), "utf8"), 200, "text/html");
    if (url.pathname === "/static/app.js") return send(app, 200, "application/javascript");
    for (const [name, contentType] of [["style.css", "text/css"], ["theme.js", "application/javascript"], ["favicon.svg", "image/svg+xml"]]) {
      if (url.pathname === `/static/${name}`) return send(fs.readFileSync(path.join(assets, name), "utf8"), 200, contentType);
    }
    if (url.pathname === "/favicon.ico") return route.fulfill({status: 204});
    const answer = handler(request, url);
    if (answer !== undefined) return send(answer);
    // Other dashboard panels are outside this fixture; the provider routes are not.
    if (url.pathname.startsWith("/admin/me/") || url.pathname.startsWith("/admin/tenant-providers")) {
      throw new Error(`Unexpected fixture request ${request.method()} ${url.pathname}`);
    }
    return send({error: {message: "不在本测试夹具中", code: "fixture_missing"}}, 404);
  });
  await page.goto(`${origin}/#${hash}`);
  await page.evaluate(value => {window.open = () => null; bindUI(); initializeDateFilters(); renderState(value);},
    {user, recently_verified: true, marketplace: user.role === "member" ? marketplace : {enabled: false}, devices: [], projects: [], api_keys: [], passkeys: []});
  return {page, errors};
}

// A member's "上游账号" list: the Owner's shape, the member's accounts only.
function memberListing(provider) {
  return {accounts: accounts.filter((account) => account.provider === provider).map(({provider: _, ...account}) => account),
    tenant: {account_count: accounts.length, max_accounts_per_user: marketplace.max_accounts_per_user, member_suppliers: true},
    quota_guard_safety_percent: 5, allocation_from: "2026-12-03T10:00:00Z", allocation_until: now, from: "2026-12-01T00:00:00Z", until: now, all: false};
}

function memberAPI(writes) {
  return (request, url) => {
    if (request.method() !== "GET") writes.push({path: url.pathname, method: request.method(), body: request.postData() ? request.postDataJSON() : null});
    if (url.pathname === "/admin/me/egress-servers") return {servers: [node], version: 3, runtime: {ready: true, applied_version: 3, node_revisions: {[node.id]: 3}}};
    const list = /^\/admin\/me\/providers\/(codex|anthropic)\/accounts$/.exec(url.pathname);
    if (list && request.method() === "GET") return memberListing(list[1]);
    const concurrency = /^\/admin\/me\/providers\/(codex|anthropic)\/concurrency$/.exec(url.pathname);
    if (concurrency) return {sampled_at: new Date().toISOString(), accounts: accounts.filter((account) => account.provider === concurrency[1])
      .map((account, index) => ({id: account.id, active_requests: account.admin_suspended ? 0 : index + 1}))};
    if (url.pathname === "/admin/me/providers/codex/oauth") return {id: "flow", url: "https://auth.openai.com/oauth/authorize?client_id=app&state=synthetic-state-0123", expires_in: 300};
    if (url.pathname === "/admin/me/providers/oauth/flow/status") return {status: "wait"};
    return undefined;
  };
}

(async () => {
  fs.mkdirSync(output, {recursive: true});
  const browser = await chromium.launch({headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE});
  try {
    const member = {id: "alice-id", role: "member", username: "alice", display_name: "Alice"};
    for (const [name, viewport] of [["desktop", {width: 1440, height: 1080}], ["mobile", {width: 390, height: 844}]]) {
      const writes = [];
      // Old "我的供应商" links land on the member's "上游账号" page.
      const {page, errors} = await dashboard(browser, viewport, member, "providers", memberAPI(writes));
      await page.waitForFunction(() => location.hash === "#upstream-accounts");
      const card = (text) => page.locator(".upstream-account-card", {hasText: text});
      await card("主力 Plus").waitFor();
      assert.equal(await page.locator(".upstream-account-card[data-account-id]").count(), 2);
      assert.equal(await page.locator("#page-title").textContent(), "上游账号");
      // On a phone the sidebar is a closed drawer.
      assert.ok(!(await page.locator("#nav-member-upstream").evaluate((link) => link.classList.contains("hidden"))));
      if (name === "desktop") assert.ok(await page.locator("#nav-member-upstream").isVisible());
      assert.equal(await page.locator("#nav-member-upstream").getAttribute("aria-current"), "page");
      // Tabs follow the deployment; the platform's tools are absent.
      assert.ok(await page.locator('[data-upstream-provider="codex"]').isVisible());
      assert.ok(await page.locator('[data-upstream-provider="anthropic"]').isVisible());
      assert.ok(!(await page.locator('[data-upstream-provider="antigravity"]').isVisible()));
      assert.equal(await page.locator(".upstream-access-button").count(), 0);
      assert.equal(await page.locator(".upstream-owner-transfer").count(), 0);
      assert.equal(await page.locator("#upstream-account-unattributed .upstream-account-card").count(), 0);
      assert.ok(!(await page.locator("#upstream-quota-guard-form").isVisible()));
      await page.locator("#upstream-quota-guard-member-note", {hasText: "当前 5%"}).waitFor();
      assert.equal(await page.locator(".upstream-member-delete").count(), 2);
      assert.ok(await page.locator('[data-section="upstream-accounts"] .page-slogan').isVisible(), "the member's upstream page is a seller page");
      assert.match(await page.locator("#providers-summary").textContent(), /已添加 4 \/ 5 个账号/);
      assert.equal(await page.locator("#provider-add-title").textContent(), "添加 Codex 账号");
      await page.waitForFunction(() => document.querySelector('[data-account-id="a000000000000001"] .upstream-concurrency-count')?.textContent === "1");
      // A login starts for the open tab.
      await page.getByRole("button", {name: "授权登录", exact: true}).click();
      await page.locator("#provider-oauth").waitFor({state: "visible"});
      assert.deepEqual(writes[0], {path: "/admin/me/providers/codex/oauth", method: "POST", body: {}});
      await card("主力 Plus").locator("summary").click();
      await card("主力 Plus").locator(".upstream-member-actions").waitFor({state: "visible"});
      // A full-page capture of a scrolled page repeats the sticky header mid-page.
      await page.evaluate(() => { document.activeElement?.blur(); window.scrollTo(0, 0); });
      await page.screenshot({path: path.join(output, `upstream-accounts-member-${name}.png`), fullPage: true});
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      // The Claude tab lists the member's Claude accounts; a suspended one stays off.
      await page.locator('[data-upstream-provider="anthropic"]').click();
      await card("Claude Max").waitFor();
      assert.equal(await page.locator("#page-title").textContent(), "Claude 账号");
      assert.equal(await page.locator("#provider-add-title").textContent(), "添加 Claude 账号");
      assert.ok(!(await page.locator("#provider-oauth").isVisible()), "switching tabs ends the pending login");
      assert.equal(await page.locator('a[href="/admin/cpa/"]:visible').count(), 0);
      const suspended = card("c***@example.test");
      await suspended.locator(".upstream-admin-suspended").waitFor();
      assert.ok(await suspended.getByRole("button", {name: "重新启用"}).isDisabled());
      if (name === "desktop") await page.screenshot({path: path.join(output, "upstream-accounts-member-claude-desktop.png"), fullPage: true});
      // A provider the deployment does not run stays closed.
      await page.evaluate(() => {location.hash = "antigravity-accounts";});
      await page.waitForFunction(() => location.hash === "#overview");
      await page.evaluate(() => {location.hash = "egress-servers";});
      await page.getByRole("heading", {name: node.name}).waitFor();
      assert.equal(await page.locator("#page-title").textContent(), "我的出口");
      await page.locator("#egress-member-note").waitFor({state: "visible"});
      assert.ok(await page.locator('[data-section="egress-servers"] .page-slogan').isVisible(), "member egress is a seller page");
      assert.equal(await page.title(), "我的出口 · 百川阁");
      if (name === "desktop") await page.screenshot({path: path.join(output, "tenant-providers-member-egress-desktop.png"), fullPage: true});
      // The Owner's sections stay closed to a member.
      await page.evaluate(() => {location.hash = "tenant-providers";});
      await page.waitForFunction(() => location.hash === "#overview");
      assert.deepEqual(errors, []);
      await page.close();
    }

    const owner = {id: "owner-id", role: "owner", username: "owner", display_name: "管理员"};
    for (const [name, viewport] of [["desktop", {width: 1440, height: 1080}], ["mobile", {width: 390, height: 844}]]) {
      const writes = [];
      const {page, errors} = await dashboard(browser, viewport, owner, "tenant-providers", (request, url) => {
        if (request.method() !== "GET") writes.push({path: url.pathname, method: request.method(), body: request.postDataJSON()});
        if (url.pathname === "/admin/tenant-providers") return {accounts: tenantAccounts, egress_servers: [
          {...node, owner_user_id: "alice-id", owner_username: "alice", owner_status: "active", created_at: "2026-11-24T08:00:00Z"},
          {...node, id: "55555555-5555-4555-8555-555555555555", name: "公司出口", server: "203.0.113.31", bound_accounts: 0,
            owner_user_id: "carol-id", owner_username: "carol", owner_status: "disabled", created_at: "2026-11-24T09:00:00Z"}]};
        if (url.pathname === "/admin/tenant-providers/egress-servers/55555555-5555-4555-8555-555555555555") return {deleted: true};
        if (url.pathname === "/admin/billing/users") return {users: [{id: "alice-id", username: "alice", display_name: "Alice", role: "member", status: "active"},
          {id: "bob-id", username: "bob", display_name: "Bob", role: "member", status: "active"}, {id: "owner-id", username: "owner", display_name: "管理员", role: "owner", status: "active"}]};
        return undefined;
      });
      await page.locator("#tenant-providers-body tr", {hasText: "Alice"}).waitFor();
      assert.equal(await page.locator("#tenant-providers-body tr").count(), 2);
      // The Owner shares the egress view for platform nodes; it is not a seller page.
      assert.ok(await page.locator('[data-section="egress-servers"] .page-slogan').evaluate((node) => node.classList.contains("hidden")));
      await page.screenshot({path: path.join(output, `tenant-providers-owner-${name}.png`), fullPage: true});
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      if (name === "desktop") {
        // A disabled member's node: the first click asks for confirmation.
        const remove = page.locator("#tenant-egress-body tr", {hasText: "carol"}).getByRole("button", {name: "删除"});
        assert.match(await page.locator("#tenant-egress-body tr", {hasText: "carol"}).textContent(), /成员已停用/);
        await remove.click();
        await page.locator("#tenant-egress-body tr", {hasText: "carol"}).getByRole("button", {name: "确认删除"}).waitFor();
        await page.locator("#tenant-egress-body").scrollIntoViewIfNeeded();
        await page.screenshot({path: path.join(output, "tenant-providers-owner-egress-delete.png")});
        await page.locator("#tenant-egress-body tr", {hasText: "carol"}).getByRole("button", {name: "确认删除"}).click();
        await page.waitForFunction(() => document.querySelector("#tenant-providers-message")?.textContent.includes("已删除 carol"));
        assert.ok(writes.some((write) => write.method === "DELETE" && write.path.endsWith("/55555555-5555-4555-8555-555555555555")));
        await page.locator("#tenant-providers-body tr", {hasText: "Alice"}).getByRole("button", {name: "转移归属"}).click();
        await page.locator("#owner-transfer-dialog").waitFor({state: "visible"});
        await page.locator("#owner-transfer-user-search").click();
        await page.locator("#owner-transfer-user-search-results [role=option]", {hasText: "Bob"}).waitFor();
        assert.equal(await page.locator("#owner-transfer-user-search-results [role=option]").count(), 1);
        await page.screenshot({path: path.join(output, "tenant-providers-owner-transfer.png")});
      }
      assert.deepEqual(errors, []);
      await page.close();
    }
    console.log("Tenant providers browser: member upstream accounts (providers redirect, tabs, Claude, suspension, OAuth start), member egress page, section gating, Owner moderation table and transfer dialog, desktop/mobile passed");
  } finally { await browser.close(); }
})().catch(error => {console.error(error); process.exitCode = 1;});
