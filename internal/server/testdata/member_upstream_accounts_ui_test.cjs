"use strict";

// A member's "上游账号" page: the Owner's manager, scoped to the member's own
// accounts while the marketplace is enabled.
const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

class TestElement {
  constructor(tag = "div") {
    this.tagName = tag;
    this.children = [];
    this.dataset = {};
    this.attributes = {};
    this.listeners = {};
    this.className = "";
    this.text = "";
    this.value = "";
    this.title = "";
    this.disabled = false;
    this.isConnected = true;
    this.classList = {
      contains: (name) => this.className.split(/\s+/).includes(name),
      add: (name) => this.classList.toggle(name, true),
      remove: (name) => this.classList.toggle(name, false),
      toggle: (name, enabled) => {
        const values = new Set(this.className.split(/\s+/).filter(Boolean));
        if (enabled === undefined) enabled = !values.has(name);
        if (enabled) values.add(name); else values.delete(name);
        this.className = [...values].join(" ");
      },
    };
  }
  get textContent() { return this.text + this.children.map((child) => child.textContent).join(""); }
  set textContent(value) { this.text = String(value); this.children = []; }
  get childNodes() { return this.children; }
  cloneNode() { const copy = new TestElement(this.tagName); copy.text = this.textContent; return copy; }
  append(...children) {
    for (let child of children) {
      if (child === null || child === undefined) continue;
      if (typeof child === "string") { const text = new TestElement("#text"); text.text = child; child = text; }
      child.parent = this;
      this.children.push(child);
    }
  }
  replaceChildren(...children) { this.text = ""; this.children = []; this.append(...children); }
  setAttribute(name, value) { this.attributes[name] = value; }
  getAttribute(name) { return this.attributes[name]; }
  addEventListener(name, listener) { this.listeners[name] = listener; }
  matches(selector) {
    if (selector === ".upstream-account-card[data-account-id]") return this.classList.contains("upstream-account-card") && "accountId" in this.dataset;
    if (selector === "[data-upstream-provider]") return "upstreamProvider" in this.dataset;
    if (selector === "button[type=submit]") return this.tagName === "button" && this.type === "submit";
    if (selector.startsWith(".")) return this.classList.contains(selector.slice(1));
    return this.tagName === selector;
  }
  querySelectorAll(selector) {
    return this.children.flatMap((child) => [...(child.matches(selector) ? [child] : []), ...child.querySelectorAll(selector)]);
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  close() { this.open = false; }
  reset() {}
}

function account(id = "a000000000000001", extra = {}) {
  return {id, status: "available", can_manage: true, cliproxy_status: "active", gateway_manual_status: "enabled", gateway_quota_status: "available",
    email_masked: `${id}@example.test`, plan: "Plus", allocation_weight: 1, concurrent_limit: 1, admin_suspended: false,
    rolling_cost_usd: "1.00", rolling_cost_share: "0.25", target_share: "0.25", quota_guard: {status: "available"}, ...extra};
}

const tenant = {account_count: 2, max_accounts_per_user: 5, member_suppliers: false};

function dashboard({role = "member", marketplace = {enabled: true, providers: ["codex", "anthropic"]}, provider = "codex"} = {}) {
  const root = new TestElement();
  const nodes = new Map();
  const node = (id) => {
    if (!nodes.has(id)) { const value = new TestElement(); nodes.set(id, value); root.append(value); }
    return nodes.get(id);
  };
  const filter = node("upstream-account-filter");
  filter.elements = {range: {value: "all"}, from: {value: ""}, until: {value: ""}};
  const submit = new TestElement("button");
  submit.type = "submit";
  filter.append(submit);
  const guardForm = node("upstream-quota-guard-form");
  guardForm.elements = {safety_percent: new TestElement("input")};
  node("provider-add-form").elements = {egress_server_id: {value: ""}};
  const tabs = ["codex", "antigravity", "anthropic"].map((name) => {
    const link = new TestElement("a");
    link.dataset.upstreamProvider = name;
    root.append(link);
    return link;
  });
  const codexSection = new TestElement("section");
  const context = vm.createContext({
    document: {getElementById: node, createElement: (tag) => new TestElement(tag), querySelectorAll: (selector) => root.querySelectorAll(selector),
      querySelector: (selector) => selector === '[data-section="upstream-accounts"]' ? codexSection : null, visibilityState: "visible"},
    window: {clearTimeout: () => {}, setTimeout: () => 0, performance: {now: () => 0}}, location: {hash: `#${provider === "codex" ? "upstream-accounts" : `${provider}-accounts`}`},
    AbortController, URLSearchParams, URL, TextEncoder, DOMException,
  });
  const source = readFileSync(path.join(__dirname, "../assets/app.js"), "utf8");
  vm.runInContext(source.slice(0, source.lastIndexOf("\nstart().catch")), context);
  const run = (code) => vm.runInContext(code, context);
  context.initialState = {user: {id: role === "owner" ? "owner-1" : "member-1", role}, recently_verified: false, marketplace};
  context.provider = provider;
  run("state = initialState; upstreamAccountProvider = provider; reauthCalls = 0; reauthenticate = async () => { reauthCalls++; state.recently_verified = true; };");
  const calls = [];
  context.respond = async (url, options = {}) => {
    calls.push({url, method: options.method || "GET", body: options.body ? JSON.parse(options.body) : null});
    return context.reply(url, options);
  };
  context.reply = async () => { throw new Error("unexpected request"); };
  run("api = respond;");
  return {run, node, root, calls, tabs, context, reply: (handler) => { context.reply = handler; },
    cards: () => root.querySelectorAll(".upstream-account-card[data-account-id]"),
    render: (accounts, extra = {}) => { context.listing = {accounts, tenant, quota_guard_safety_percent: 5, ...extra}; run('renderUpstreamAccounts(listing, new URLSearchParams("all=true"))'); }};
}

test("a member's manager maps every Owner path to the member's own routes and refuses the rest", () => {
  const ui = dashboard();
  const map = (owner) => ui.run(`upstreamAccountAPI(${JSON.stringify(owner)})`);
  assert.equal(map("/admin/upstream-accounts"), "/admin/me/providers/codex/accounts");
  assert.equal(map("/admin/upstream-accounts?all=true"), "/admin/me/providers/codex/accounts?all=true");
  assert.equal(map("/admin/upstream-accounts/concurrency"), "/admin/me/providers/codex/concurrency");
  for (const action of ["status", "alias", "concurrent-limit", "allocation-weight", "quota-guard", "egress"]) {
    assert.equal(map(`/admin/upstream-accounts/a1/${action}`), `/admin/me/providers/codex/accounts/a1/${action}`);
  }
  assert.equal(map("/admin/upstream-accounts/a1/quota"), "/admin/me/providers/codex/accounts/a1/rate-limits");
  for (const refused of ["/admin/upstream-accounts/a1/access", "/admin/upstream-accounts/a1/owner", "/admin/upstream-accounts/a1/delete",
    "/admin/upstream-accounts/a1/status?x=1", "/admin/upstream-quota-guard", "/admin/upstream-accounts/a1"]) {
    assert.throws(() => map(refused), /不适用于你的账号/, refused);
  }
  assert.equal(ui.run('upstreamQuotaPath({id: "a1"}, "codex")'), "/admin/me/providers/codex/accounts/a1/rate-limits");
  ui.run('upstreamAccountProvider = "anthropic"');
  assert.equal(map("/admin/upstream-accounts"), "/admin/me/providers/anthropic/accounts");
  assert.equal(ui.run('upstreamQuotaPath({id: "a1"}, "anthropic")'), "/admin/me/providers/anthropic/accounts/a1/quota");
  // A member without the marketplace reaches nothing; the Owner keeps the platform routes.
  ui.run("state.marketplace = {enabled: false}");
  assert.throws(() => map("/admin/upstream-accounts"), /不适用于你的账号/);
  const owner = dashboard({role: "owner", provider: "anthropic"});
  assert.equal(owner.run('upstreamAccountAPI("/admin/upstream-accounts/a1/access")'), "/admin/anthropic-accounts/a1/access");
  assert.equal(owner.run('upstreamQuotaPath({id: "a1"}, "anthropic")'), "/admin/cpa/api/anthropic/accounts/a1/quota");
  assert.equal(dashboard({role: "owner"}).run('upstreamQuotaPath({id: "a1"}, "codex")'), "/admin/upstream-accounts/a1/quota");
});

test("members reach the upstream pages of the providers the deployment runs, and only while the marketplace is enabled", () => {
  const member = dashboard({marketplace: {enabled: true, providers: ["codex", "anthropic"]}});
  assert.equal(member.run('sectionAllowed("upstream-accounts")'), true);
  assert.equal(member.run('sectionAllowed("anthropic-accounts")'), true);
  assert.equal(member.run('sectionAllowed("antigravity-accounts")'), false);
  assert.deepEqual(member.run('JSON.stringify(sectionAliases.providers)'), JSON.stringify({section: "upstream-accounts", anchor: "upstream-account-manager"}));
  member.run("syncUpstreamProviderTabs()");
  assert.deepEqual(member.tabs.map((tab) => tab.classList.contains("hidden")), [false, true, false]);
  assert.equal(member.node("nav-member-upstream").getAttribute("href"), "#upstream-accounts");
  const claudeOnly = dashboard({marketplace: {enabled: true, providers: ["anthropic", "unknown"]}});
  claudeOnly.run("syncUpstreamProviderTabs()");
  assert.deepEqual(claudeOnly.tabs.map((tab) => tab.classList.contains("hidden")), [true, true, false]);
  assert.equal(claudeOnly.node("nav-member-upstream").getAttribute("href"), "#anthropic-accounts");
  assert.equal(claudeOnly.node("nav-member-upstream").dataset.view, "anthropic-accounts");
  assert.equal(claudeOnly.run('sectionAllowed("upstream-accounts")'), false);
  const closed = dashboard({marketplace: {enabled: false, providers: ["codex"]}});
  for (const section of ["upstream-accounts", "anthropic-accounts", "antigravity-accounts"]) assert.equal(closed.run(`sectionAllowed(${JSON.stringify(section)})`), false);
  assert.equal(closed.run("upstreamManagerAllowed()"), false);
  closed.run("syncUpstreamProviderTabs()");
  assert.equal(closed.node("nav-member-upstream").classList.contains("hidden"), true);
  const owner = dashboard({role: "owner", marketplace: {enabled: true}});
  for (const section of ["upstream-accounts", "anthropic-accounts", "antigravity-accounts", "tenant-providers"]) assert.equal(owner.run(`sectionAllowed(${JSON.stringify(section)})`), true);
  assert.equal(owner.run('sectionAllowed("my-plans")'), false);
  owner.run("syncUpstreamProviderTabs()");
  assert.deepEqual(owner.tabs.map((tab) => tab.classList.contains("hidden")), [false, false, false]);
});

test("a member's cards carry no platform controls and offer refresh and delete", () => {
  const ui = dashboard();
  ui.render([account(), account("b000000000000002", {credential_kind: "supplier", supplier_models: ["gpt-5"]})], {unattributed: {request_count: 9}});
  const [oauth, supplier] = ui.cards();
  for (const card of [oauth, supplier]) {
    assert.equal(card.querySelector(".upstream-access-button"), null);
    assert.equal(card.querySelector(".upstream-access"), null);
    assert.equal(card.querySelector(".upstream-owner-transfer"), null);
    assert.ok(card.querySelector(".upstream-member-delete"));
  }
  assert.ok(oauth.querySelector(".upstream-member-refresh"));
  assert.equal(supplier.querySelector(".upstream-member-refresh"), null);
  assert.ok(oauth.querySelector(".upstream-quota-bars"));
  assert.match(oauth.textContent, /仅你和管理员可见/);
  assert.match(oauth.textContent, /你在该协议下的全部账号/);
  assert.equal(ui.node("upstream-account-unattributed").children.length, 0);
  assert.match(ui.node("providers-summary").textContent, /已添加 2 \/ 5 个账号/);
  assert.equal(ui.node("provider-supplier-open").classList.contains("hidden"), true);
  assert.equal(ui.node("provider-import-open").disabled, false);
  assert.match(ui.node("upstream-allocation-period").textContent, /你在该协议下全部账号的费用/);
  // The safety percent is the administrator's: a read-only note replaces the form.
  assert.equal(ui.node("upstream-quota-guard-form").classList.contains("hidden"), true);
  assert.match(ui.node("upstream-quota-guard-member-note").textContent, /管理员统一设置，当前 5%/);
  assert.equal(ui.node("upstream-quota-guard-member-note").classList.contains("hidden"), false);
  const empty = dashboard({provider: "anthropic"});
  empty.render([], {tenant: {...tenant, member_suppliers: true, account_count: 5}});
  assert.match(empty.node("upstream-account-list").textContent, /你还没有 Claude 账号/);
  assert.equal(empty.node("provider-supplier-open").classList.contains("hidden"), false);
  assert.equal(empty.node("provider-supplier-open").disabled, true);
  // The Owner keeps the unattributed card and the global form.
  const owner = dashboard({role: "owner"});
  owner.render([account()], {unattributed: {request_count: 9}});
  assert.equal(owner.node("upstream-account-unattributed").children.length, 1);
  assert.equal(owner.cards()[0].querySelector(".upstream-member-delete"), null);
  assert.equal(owner.node("upstream-quota-guard-form").classList.contains("hidden"), false);
  assert.equal(owner.node("upstream-quota-guard-member-note").classList.contains("hidden"), true);
});

test("an account the administrator suspended cannot be re-enabled by its member", () => {
  const ui = dashboard();
  ui.render([account("a000000000000001", {admin_suspended: true, status: "unavailable", gateway_manual_status: "manual_disabled"}),
    account("b000000000000002", {admin_suspended: true, status: "unavailable"})]);
  const [blocked, running] = ui.cards();
  assert.match(blocked.textContent, /管理员已停用这个账号，你不能自行启用/);
  assert.equal(blocked.querySelector(".upstream-account-status").dataset.status, "unavailable");
  const enable = blocked.querySelector(".upstream-account-status-button");
  assert.equal(enable.textContent, "重新启用");
  assert.equal(enable.disabled, true);
  assert.equal(blocked.querySelector(".upstream-allocation-input").disabled, false);
  // The member may still disable it.
  const disable = running.querySelector(".upstream-account-status-button");
  assert.equal(disable.textContent, "禁用");
  assert.equal(disable.disabled, false);
});

test("a member's account settings need no reauthentication; egress and delete do", async () => {
  const ui = dashboard();
  ui.render([account()]);
  ui.reply(async (url, options) => {
    if (url.endsWith("/status")) return {...account(), status: "unavailable", gateway_manual_status: "manual_disabled"};
    if (url.endsWith("/allocation-weight")) return {...account(), allocation_weight: 3};
    if (url.endsWith("/quota-guard")) return {...account(), quota_guard: {status: "limited"}};
    if (options?.method === "DELETE") return {deleted: true};
    if (url.endsWith("/egress")) return {};
    return {accounts: [account()], tenant};
  });
  await ui.run("changeUpstreamAccountStatus(upstreamAccounts[0])");
  assert.deepEqual(ui.calls[0], {url: "/admin/me/providers/codex/accounts/a000000000000001/status", method: "PUT", body: {enabled: false}});
  ui.cards()[0].querySelector(".upstream-allocation-input").value = "3";
  await ui.run('saveUpstreamAllocationWeight(upstreamAccounts[0], all(".upstream-allocation-form")[0])');
  assert.ok(ui.calls.some((call) => call.url === "/admin/me/providers/codex/accounts/a000000000000001/allocation-weight" && call.body.weight === 3));
  await ui.run("changeUpstreamQuotaGuard(upstreamAccounts[0])");
  assert.ok(ui.calls.some((call) => call.url === "/admin/me/providers/codex/accounts/a000000000000001/quota-guard"));
  assert.equal(ui.run("reauthCalls"), 0);
  ui.run("egressLoaded = true;");
  await ui.run('saveUpstreamEgress(upstreamAccounts[0], all(".upstream-egress-form")[0], "")');
  assert.ok(ui.calls.some((call) => call.url === "/admin/me/providers/codex/accounts/a000000000000001/egress"));
  assert.equal(ui.run("reauthCalls"), 1);
  ui.run("state.recently_verified = false;");
  const remove = ui.cards()[0].querySelector(".upstream-member-delete");
  remove.listeners.click();
  assert.equal(remove.textContent, "确认删除");
  assert.equal(ui.calls.filter((call) => call.method === "DELETE").length, 0);
  await ui.run("runMemberUpstreamAction(upstreamAccounts[0], 'delete')");
  assert.ok(ui.calls.some((call) => call.method === "DELETE" && call.url === "/admin/me/providers/codex/accounts/a000000000000001"));
  assert.equal(ui.run("reauthCalls"), 2);
  assert.match(ui.node("upstream-account-action-message").textContent, /已删除/);
  await ui.run("runMemberUpstreamAction(upstreamAccounts[0], 'refresh')");
  assert.deepEqual(ui.calls.filter((call) => call.url.endsWith("/refresh")).map((call) => call.method), ["POST"]);
  assert.equal(ui.run("reauthCalls"), 2);
  // The Owner's account settings keep the reauthentication.
  const owner = dashboard({role: "owner"});
  owner.render([account()]);
  owner.reply(async (url) => url.endsWith("/status") ? {...account(), status: "unavailable", gateway_manual_status: "manual_disabled"} : {accounts: [account()]});
  await owner.run("changeUpstreamAccountStatus(upstreamAccounts[0])");
  assert.equal(owner.calls[0].url, "/admin/upstream-accounts/a000000000000001/status");
  assert.equal(owner.run("reauthCalls"), 1);
});

test("a member's Codex quota reads the official rate limits and fills the bars; Claude reads the member's snapshot", async () => {
  const ui = dashboard();
  ui.render([account()]);
  const resetsAt = Math.floor(Date.parse("2026-12-05T00:00:00Z") / 1000);
  ui.reply(async () => ({id: 6, result: {rateLimits: {primary: {usedPercent: 40, windowDurationMins: 300, resetsAt}, secondary: {usedPercent: 10, windowDurationMins: 10080, resetsAt}}}}));
  await ui.cards()[0].querySelector(".upstream-quota-bars").queryQuota();
  assert.deepEqual(ui.calls.map((call) => [call.url, call.method]), [["/admin/me/providers/codex/accounts/a000000000000001/rate-limits", "POST"]]);
  assert.deepEqual(ui.calls[0].body, {method: "account/rateLimits/read", id: 6});
  assert.equal(ui.run("upstreamAccounts[0].quota_guard.five_hour.used_percent"), 40);
  assert.equal(ui.run("upstreamAccounts[0].quota_guard.seven_day.used_percent"), 10);
  const claude = dashboard({provider: "anthropic"});
  claude.render([account()]);
  claude.reply(async () => ({windows: []}));
  await claude.cards()[0].querySelector(".upstream-quota-bars").queryQuota();
  assert.deepEqual(claude.calls.map((call) => [call.url, call.method]), [["/admin/me/providers/anthropic/accounts/a000000000000001/quota", "POST"]]);
  assert.equal(claude.run("reauthCalls"), 0);
});

test("switching the marketplace off drops the member's accounts and pending reads", async () => {
  const ui = dashboard();
  let release;
  ui.reply(() => new Promise((resolve) => { release = resolve; }));
  const pending = ui.run('loadUpstreamAccounts(new URLSearchParams("all=true"))');
  assert.equal(ui.calls[0].url, "/admin/me/providers/codex/accounts?all=true");
  assert.equal(ui.run("upstreamManagerMode()"), "member:member-1");
  // renderState clears the page when the mode changes without a new identity.
  ui.run("state = {...state, marketplace: {enabled: false}}; clearUpstreamAccountUIState(); stopUpstreamConcurrency();");
  assert.equal(ui.run("upstreamManagerMode()"), "");
  release({accounts: [account()], tenant});
  await pending;
  assert.equal(ui.run("upstreamAccounts.length"), 0);
  assert.equal(ui.cards().length, 0);
  assert.match(ui.node("upstream-account-list").textContent, /登录后加载上游账号/);
  assert.equal(ui.node("upstream-member-add").classList.contains("hidden"), true);
  // Nothing more is requested in the old mode.
  await ui.run('loadUpstreamAccounts(new URLSearchParams("all=true"))');
  assert.equal(ui.calls.length, 1);
  assert.equal(ui.run('upstreamSectionVisible("upstream-accounts")'), false);
});

test("member wording replaces the Owner's in the manager's help", () => {
  const ui = dashboard({provider: "antigravity", marketplace: {enabled: true, providers: ["codex", "antigravity"]}});
  ui.run("syncUpstreamAccountRange = () => {};");
  for (const id of ["upstream-account-control-help", "upstream-allocation-help", "upstream-concurrency-limit-help", "upstream-quota-warning"]) ui.node(id).replaceChildren("直到 Owner 重新启用。");
  ui.node("upstream-access-dialog").open = false;
  assert.equal(ui.run('selectUpstreamAccountProvider("upstream-accounts")'), true);
  assert.match(ui.node("upstream-account-control-help").textContent, /直到你重新启用。管理员停用的账号只能由管理员恢复/);
  assert.doesNotMatch(ui.node("upstream-account-control-help").textContent, /Owner/);
  assert.match(ui.node("upstream-allocation-help").textContent, /只为你自用和你的套餐服务/);
  assert.equal(ui.node("upstream-member-add").classList.contains("hidden"), false);
  assert.equal(ui.node("upstream-quota-guard-form").classList.contains("hidden"), true);
  assert.equal(ui.node("provider-add-title").textContent, "添加 Codex 账号");
  // The same tab and mode keep the page; a mode change sets it up again.
  assert.equal(ui.run('selectUpstreamAccountProvider("upstream-accounts")'), false);
  ui.run("clearUpstreamAccountUIState()");
  assert.equal(ui.run('selectUpstreamAccountProvider("upstream-accounts")'), true);
});
