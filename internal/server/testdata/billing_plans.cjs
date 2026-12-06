"use strict";

const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");
const source = readFileSync(path.join(__dirname, "../assets/app.js"), "utf8");
const application = source.slice(0, source.lastIndexOf("\nstart().catch("));

class Element {
  constructor(tag = "div") {
    this.tagName = tag; this.children = []; this.dataset = {}; this.attributes = {};
    this.className = ""; this.listeners = {}; this.value = ""; this.disabled = false; this.checked = false;
    this.classList = {
      contains: (name) => this.className.split(/\s+/).includes(name),
      toggle: (name, on) => {
        const names = new Set(this.className.split(/\s+/).filter(Boolean));
        if (on === undefined) on = !names.has(name);
        if (on) names.add(name); else names.delete(name);
        this.className = [...names].join(" ");
      },
      add: (name) => this.classList.toggle(name, true), remove: (name) => this.classList.toggle(name, false),
    };
  }
  set textContent(value) { this.text = String(value); this.children = []; }
  get textContent() { return (this.text || "") + this.children.map((child) => child.textContent).join(" "); }
  append(...children) { for (const child of children) { child.parentElement = this; this.children.push(child); } }
  replaceChildren(...children) { this.text = ""; this.children = []; this.append(...children); }
  setAttribute(name, value) { this.attributes[name] = String(value); if (name === "name") this.name = value; }
  getAttribute(name) { return this.attributes[name] ?? null; }
  addEventListener(name, callback) { this.listeners[name] = callback; }
  showModal() { this.open = true; }
  close() { this.open = false; this.listeners.close?.(); }
  reset() { for (const control of Object.values(this.elements || {})) { control.value = ""; control.checked = false; } }
  matches(selector) {
    if (selector.includes(",")) return selector.split(",").some((item) => this.matches(item.trim()));
    if (selector.startsWith(".")) return this.classList.contains(selector.slice(1));
    if (selector.startsWith("#")) return this.id === selector.slice(1);
    const data = selector.match(/^\[data-([a-z-]+)\]$/);
    if (data) return data[1].replace(/-([a-z])/g, (_, letter) => letter.toUpperCase()) in this.dataset;
    if (selector === "button[type=submit]") return this.tagName === "button" && this.type === "submit";
    return this.tagName === selector;
  }
  querySelectorAll(selector) { return this.children.flatMap((child) => [...(child.matches(selector) ? [child] : []), ...child.querySelectorAll(selector)]); }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  closest(selector) { return this.matches(selector) ? this : this.parentElement?.closest(selector) || null; }
}

const channel = {id: "standard", name: "默认渠道", is_default: true, revision: 1, families: {
  gpt: {enabled: true, multiplier: "1"}, gemini: {enabled: true, multiplier: "1"}, claude: {enabled: true, multiplier: "1"},
}};
const customChannel = {...channel, id: "custom", name: "文本渠道", is_default: false, families: {
  ...channel.families, gpt: {enabled: true, multiplier: "0.75"}, gemini: {enabled: false, multiplier: "1"},
}};
const plan = {id: "plan-one", name: "日常套餐", tier: "day", price_usd: "0.100000000001", allowance_usd: "20",
  min_period_count: 2, active: true, version: 4, channel_id: customChannel.id, channel: customChannel,
  model_ids: ["family:gpt", "gemini-example"]};
const subscription = {id: "sub-one", name: "日常订阅", tier: "day", period_days: 1, model_ids: ["gpt-a"], enabled: true, quota_usd: "20", remaining_usd: "7.25", period_count: 99,
  current_period_number: 4, config_version: 8, can_renew: true, plan,
  period_started_at: "2099-01-04T00:00:00Z", period_ends_at: "2099-01-05T00:00:00Z", expires_at: "2099-04-10T00:00:00Z"};

function dashboard(role = "member", sub = subscription) {
  const root = new Element(), nodes = new Map(), writes = [], reads = [], confirmations = [];
  const node = (id, tag = "div") => {
    if (!nodes.has(id)) { const value = new Element(tag); value.id = id; nodes.set(id, value); root.append(value); }
    return nodes.get(id);
  };
  const createForm = (id, names, dialogID) => {
    const form = node(id, "form"); form.elements = {};
    for (const name of names) {
      const input = new Element(["active", "tier", "channel_id", "pricing_mode"].includes(name) ? "select" : "input");
      input.name = name; form.elements[name] = input; form.append(input);
    }
    const message = new Element("p"); message.className = "form-message"; form.append(message);
    if (dialogID) node(dialogID, "dialog").append(form);
    return form;
  };
  const purchase = createForm("billing-purchase-form", ["quantity", "period_count", "amount_usd", "confirmed"], "billing-purchase-dialog");
  const refund = createForm("billing-refund-form", ["confirmed"], "billing-refund-dialog");
  const editor = createForm("billing-plan-form", ["name", "pricing_mode", "price_usd", "tier", "period_days", "allowance_usd", "min_period_count", "purchase_limit", "active", "reason", "channel_id"], "billing-plan-dialog");
  for (const tier of ["day", "week", "month"]) {
    const form = createForm(`billing-subscription-${tier}`, ["quota_usd", "period_count", "reason"]);
    form.className = "billing-subscription-form";
    const disable = new Element("button"); disable.dataset.disableSubscription = tier; form.append(disable);
  }
  const discountForm = createForm("official-discount-form", ["enabled", "ratio"]);
  discountForm.elements.enabled.type = "checkbox";
  const context = vm.createContext({
    initialPlan: structuredClone(plan), initialSub: sub ? structuredClone(sub) : null, role,
    document: {getElementById: node, createElement: (tag) => new Element(tag), querySelectorAll: (selector) => root.querySelectorAll(selector)},
    crypto: {randomUUID: (() => { let counter = 0; return () => `operation-${++counter}`; })()}, URLSearchParams,
    window: {confirm: (message) => { confirmations.push(message); return true; }},
    FormData: class { constructor(form) { this.form = form; } get(name) { return this.form.elements[name]?.value ?? null; } },
    request: async (url, options) => {
      if (!options?.method) {
        reads.push(url);
        if (url.endsWith("/refunds") && context.refundQuote) return context.refundQuote();
        if (url === "/admin/billing/channels") return {channels: [channel, customChannel]};
        // The catalog carries the official discount only when a test sets one.
        const catalog = {plans: [structuredClone(plan)]};
        if (context.catalogDiscount) catalog.official_discount = structuredClone(context.catalogDiscount);
        return catalog;
      }
      writes.push({url, method: options.method, body: options.body});
      if (context.response) return context.response(url, options);
      return url.includes("/plans") ? structuredClone(plan) : {plan: structuredClone(plan), subscription: structuredClone(subscription), total_usd: "0.200000000002", balance_usd: "12.5", ledger: {}};
    },
  });
  vm.runInContext(application, context, {filename: "assets/app.js"});
  const run = (code) => vm.runInContext(code, context);
  run(`state = {user: {id: "self", role}, recently_verified: true}; billingUserID = "self";
    billingDetail = {user: state.user, cash_balance_usd: "100", subscriptions: initialSub ? [initialSub] : []};
    billingPlans = [initialPlan]; const productionAPI = api; api = request; let refreshes = 0;
    refreshBillingPlanData = async () => { refreshes++; return true; }; notice = () => {}; loadFormModelPicker = () => {}; selectedPickerModels = () => ["gpt-a"];`);
  return {run, context, writes, reads, confirmations, node, purchase, refund, editor, discountForm,
    controls: (selector) => root.querySelectorAll(selector),
    open: (kind = "purchase") => run(`openBillingPurchase(initialPlan, "${kind}", "${kind}" === "renewal" ? initialSub : null)`),
    confirm: () => { purchase.elements.confirmed.checked = true; },
    message: (form = purchase) => form.querySelector(".form-message").textContent,
    snapshot: (expression) => JSON.parse(run(`JSON.stringify(${expression})`)),
  };
}

test("decimal totals and single transaction counts are exact", () => {
  const page = dashboard();
  assert.equal(page.run('billingPlanTotal("0.100000000001", 99)'), "9.900000000099");
  assert.equal(page.run('billingPlanTotal("999999999999999999.000001", 99)'), "98999999999999999901.000099");
  for (const raw of ["0", "100", "2.5", "1e1", "-1", "01"]) assert.throws(() => page.run(`billingPlanPeriodCount(${JSON.stringify(raw)}, 2)`));
  assert.throws(() => page.run('billingPlanPeriodCount("1", 2)'));
  assert.equal(page.run('billingPlanPeriodCount("99", 2)'), 99);
});

test("only platform plan quotes display channel rates and omit closed model families", () => {
  const page = dashboard();
  page.open();
  assert.match(page.node("billing-purchase-summary").textContent, /适用模型：GPT 全系.*渠道 文本渠道 · GPT 0\.75× · Gemini 关闭 · Claude 1\.0×/);
  page.run('initialPlan.platform = false;');
  page.open();
  assert.match(page.node("billing-purchase-summary").textContent, /Gemini|gemini-example/);
  assert.doesNotMatch(page.node("billing-purchase-summary").textContent, /文本渠道/);
});

test("cumulative purchased periods are preserved without imposing a 99-period total", () => {
  const page = dashboard("owner", {...subscription, period_count: 198});
  assert.equal(page.run('billingPeriodProgress(initialSub)'), "当前第 4/198 个周期");
});

test("manual, same-plan and other-plan purchases create independent subscriptions", async () => {
  for (const existing of [null, plan, {...plan, id: "old-plan", name: "旧套餐"}]) {
    const page = dashboard("member", {...subscription, plan: existing, can_renew: Boolean(existing)});
    page.open();
    assert.match(page.node("billing-purchase-warning").textContent, /新增独立订阅.*重复购买/);
    assert.match(page.node("billing-purchase-summary").textContent, /第 1 期.*补满 US\$20\.00/);
    await assert.rejects(page.run("submitBillingPurchase()"), /先核对/);
    assert.equal(page.writes.length, 0);
    page.confirm(); await page.run("submitBillingPurchase()");
    const body = JSON.parse(page.writes[0].body);
    assert.deepEqual(body, {plan_id: plan.id, plan_version: 4, period_count: 2, quantity: 1, operation_id: "operation-1"});
    assert.equal(page.run("refreshes"), 1);
  }
});

test("two copies of a three-period fixed plan are quoted and submitted separately", async () => {
  const page = dashboard();
  page.open();
  page.purchase.elements.quantity.value = "2";
  page.purchase.elements.period_count.value = "3";
  page.run("updateBillingPurchaseSummary()");
  const summary = page.node("billing-purchase-summary").textContent;
  assert.match(summary, /3 期 × 2 份 = US\$0\.600000000006/);
  assert.match(summary, /2 个独立订阅.*共 3 期/);
  page.confirm();
  page.context.response = async () => ({plan, subscription, subscriptions: [subscription, {...subscription, id: "sub-two"}], total_usd: "0.600000000006", balance_usd: "90"});
  await page.run("submitBillingPurchase()");
  const {quantity, period_count, amount_usd} = JSON.parse(page.writes[0].body);
  assert.equal(quantity, 2); assert.equal(period_count, 3); assert.equal(amount_usd, undefined);
  assert.match(page.node("billing-plan-message").textContent, /已购买 2 个独立订阅/);
});

test("custom plan quota uses the highest strictly exceeded threshold per copy and period", async () => {
  const page = dashboard();
  page.run(`Object.assign(initialPlan, {tier: "custom", period_days: 10, amount_tiers: [
    {threshold_usd: "20", multiplier: "2"}, {threshold_usd: "10", multiplier: "1.5"}]});
    renderBillingPlans();`);
  assert.match(page.node("billing-plans").textContent, /自选每期金额.*大于 US\$10\.00 为 1\.5 倍/);
  page.open();
  page.purchase.elements.quantity.value = "2";
  page.purchase.elements.period_count.value = "3";
  const amount = page.purchase.elements.amount_usd;
  for (const [input, multiplier, allowance] of [
    ["10", "1", "10.000000000000"], ["10.01", "1.5", "15.015000000000"],
    ["20", "1.5", "30.000000000000"], ["20.000000000001", "2", "40.000000000002"],
  ]) {
    amount.value = input;
    const quote = page.snapshot('billingPurchaseQuote(billingPurchaseDraft, byId("billing-purchase-form"))');
    assert.equal(quote.multiplier, multiplier);
    assert.equal(quote.allowance, allowance);
  }
  page.confirm();
  for (const bad of ["", "0", "-1", "1e2", "1.0000000000001", "1000000000000000000", "999999999999999999"]) {
    amount.value = bad;
    await assert.rejects(page.run("submitBillingPurchase()"), /每份每期金额|超出支持范围/);
  }
  amount.value = "15.5";
  page.purchase.elements.quantity.value = "0";
  await assert.rejects(page.run("submitBillingPurchase()"), /购买数量/);
  assert.equal(page.writes.length, 0);
  page.purchase.elements.quantity.value = "2";
  page.run("updateBillingPurchaseSummary()");
  assert.match(page.node("billing-purchase-summary").textContent, /US\$93\.00.*US\$15\.50 × 1\.5 = US\$23\.25/);
  page.context.response = async () => ({plan, subscription, subscriptions: [subscription, {...subscription, id: "sub-two"}], total_usd: "93", balance_usd: "7"});
  await page.run("submitBillingPurchase()");
  assert.deepEqual(JSON.parse(page.writes[0].body), {plan_id: plan.id, plan_version: 4, period_count: 3, quantity: 2, amount_usd: "15.5", operation_id: "operation-1"});
});

test("custom renewal quotes a new amount for the existing subscription", async () => {
  const page = dashboard();
  page.run('initialPlan.amount_tiers = [{threshold_usd: "0", multiplier: "1.5"}]; initialSub.plan = initialPlan;');
  page.open("renewal");
  assert.ok(page.node("billing-purchase-quantity").classList.contains("hidden"));
  assert.ok(page.purchase.elements.amount_usd.required);
  page.purchase.elements.amount_usd.value = "0.000000000001";
  page.run("updateBillingPurchaseSummary()");
  assert.match(page.node("billing-purchase-summary").textContent, /1\.5 = US\$0\.000000000002/);
  page.confirm();
  await page.run("submitBillingPurchase()");
  assert.deepEqual(JSON.parse(page.writes[0].body), {plan_version: 4, period_count: 2, amount_usd: "0.000000000001", subscription_config_version: 8, operation_id: "operation-1"});
});

test("a new subscription omits the old overwrite configuration version", async () => {
  const page = dashboard("member", null);
  page.open(); page.confirm(); await page.run("submitBillingPurchase()");
  assert.equal(JSON.parse(page.writes[0].body).subscription_config_version, undefined);
  assert.match(page.node("billing-purchase-warning").textContent, /立即开始/);
});

test("renewal confirms added periods and extended expiry while preserving current quota", async () => {
  const page = dashboard(); page.open("renewal");
  const summary = page.node("billing-purchase-summary").textContent;
  assert.match(summary, /追加 2 期/); assert.match(summary, /剩余额度 US\$7\.25/);
  assert.match(summary, /保留本周期和剩余额度/);
  assert.equal(page.run('billingRenewalExpiry(initialSub, "day", 2)'), "2099-04-12T00:00:00.000Z");
  assert.equal(page.run('billingRenewalExpiry(initialSub, "month", 2)'), "2099-06-11T00:00:00.000Z");
  page.confirm(); await page.run("submitBillingPurchase()");
  assert.equal(page.writes[0].url, "/admin/billing/me/subscriptions/sub-one/renewals");
  assert.equal(JSON.parse(page.writes[0].body).plan_id, undefined);
  assert.equal(page.snapshot("billingDetail.subscriptions[0]").remaining_usd, "7.25");
});

test("unbound or ineligible subscriptions cannot open renewal", () => {
  for (const sub of [{...subscription, plan: null, can_renew: false}, {...subscription, can_renew: false}]) {
    const page = dashboard("member", sub);
    page.open("renewal");
    assert.equal(page.node("billing-purchase-dialog").open, undefined);
    page.run("renderBillingSubscriptions(billingDetail)");
    assert.equal(page.controls("[data-billing-renew]").length, 0);
    if (!sub.plan) assert.match(page.node("billing-subscriptions").textContent, /未绑定套餐，无法续费/);
  }
});

test("unknown response locks the exact original payload until retry succeeds", async () => {
  const page = dashboard(); page.open(); page.confirm();
  page.context.response = async () => { throw Object.assign(new Error("lost response"), {network: true}); };
  await page.run("submitBillingPurchase()");
  const original = page.writes[0].body;
  assert.equal(page.run("billingPlanOperation.uncertain"), true);
  assert.equal(page.purchase.elements.period_count.disabled, true);
  assert.equal(page.node("billing-purchase-submit").textContent, "重试原操作");
  assert.match(page.message(), /原请求和操作 ID 已保留/);
  page.node("billing-purchase-dialog").close();
  page.run("initialPlan.version = 9; initialPlan.price_usd = '999'; openBillingPurchase(initialPlan)");
  assert.equal(page.node("billing-purchase-dialog").open, false);
  page.run("resumeBillingPlanOperation()");
  assert.equal(page.node("billing-purchase-dialog").open, true);
  page.purchase.elements.period_count.value = "99";
  page.context.response = null;
  await page.run("submitBillingPurchase()");
  assert.equal(page.writes[1].body, original);
  assert.equal(page.run("billingPlanOperation"), null);
});

test("unknown retry retains the operation after later permission failures or malformed success", async () => {
  const page = dashboard(); page.open(); page.confirm();
  page.context.response = async () => ({});
  await page.run("submitBillingPurchase()");
  assert.equal(page.run("billingPlanOperation.uncertain"), true);
  page.context.response = async () => { throw Object.assign(new Error("denied"), {status: 403}); };
  await page.run("submitBillingPurchase()");
  assert.equal(page.writes[0].body, page.writes[1].body);
  assert.equal(page.run("billingPlanOperation.uncertain"), true);
});

test("stale confirmation refreshes, closes the dialog and requires a new confirmation", async () => {
  const page = dashboard(); page.open(); page.confirm();
  // Background refresh must not silently rebase the version already confirmed.
  page.run("billingDetail.subscriptions[0].config_version = 9");
  page.context.response = async () => { throw Object.assign(new Error("changed"), {status: 409}); };
  await page.run("submitBillingPurchase()");
  assert.equal(JSON.parse(page.writes[0].body).subscription_config_version, undefined);
  assert.equal(page.run("billingPlanOperation"), null);
  assert.equal(page.node("billing-purchase-dialog").open, false);
  assert.equal(page.run("refreshes"), 1);
  assert.match(page.node("billing-plan-message").textContent, /重新选择并确认/);
  page.context.response = null; page.open();
  assert.equal(page.purchase.elements.confirmed.checked, false);
  page.confirm(); await page.run("submitBillingPurchase()");
  assert.equal(JSON.parse(page.writes[1].body).subscription_config_version, undefined);
  assert.notEqual(JSON.parse(page.writes[0].body).operation_id, JSON.parse(page.writes[1].body).operation_id);
});

test("insufficient balance is a definitive failure with no success refresh", async () => {
  const page = dashboard(); page.open(); page.confirm();
  page.context.response = async () => { throw Object.assign(new Error("余额不足"), {status: 402}); };
  await page.run("submitBillingPurchase()");
  assert.equal(page.run("billingPlanOperation"), null);
  assert.equal(page.run("refreshes"), 0);
  assert.match(page.message(), /余额不足/);
});

test("owner viewing another user has no purchase or renewal actions", () => {
  const page = dashboard("owner");
  page.run("billingUserID = 'other'; billingDetail.user = {id: 'other'}; renderBillingPlans(); renderBillingSubscriptions(billingDetail)");
  assert.equal(page.controls("[data-billing-buy]").length, 0);
  assert.equal(page.controls("[data-billing-renew]").length, 0);
  assert.equal(page.controls("[data-billing-refund]").length, 0);
  assert.ok(page.controls("[data-billing-plan-edit]").length > 0);
  assert.match(page.node("billing-subscriptions").textContent, /套餐绑定有效，仅本人可续费/);
  assert.doesNotMatch(page.node("billing-subscriptions").textContent, /当前订阅不能续费/);
  page.open(); assert.equal(page.run("billingPurchaseDraft"), null);
});

const refundQuote = {subscription_id: "sub-one", quote_token: "a".repeat(64),
  amount_usd: "28.000000000001", period_count: 3, config_version: 8,
  periods: [
    {first_period_number: 4, period_count: 1, ratio: "0.8", amount_usd: "8.000000000001", starts_at: "2099-01-01", ends_at: "2099-01-02"},
    {first_period_number: 5, period_count: 2, ratio: "1", amount_usd: "20", starts_at: "2099-01-02", ends_at: "2099-01-04"},
  ]};

test("refund confirms the quoted periods and retries the original operation ID", async () => {
  const page = dashboard();
  page.context.refundQuote = async () => refundQuote;
  page.run("renderBillingSubscriptions(billingDetail)");
  assert.equal(page.controls("[data-billing-refund]").length, 1);
  await page.run("openBillingRefund(initialSub)");
  assert.deepEqual(page.reads, ["/admin/billing/me/subscriptions/sub-one/refunds"]);
  assert.match(page.node("billing-refund-summary").textContent, /第 4 期 · 退款 80%.*第 5–6 期 · 退款 100%/s);
  assert.match(page.node("billing-refund-summary").textContent, /US\$28\.000000000001/);
  await assert.rejects(page.run("submitBillingRefund()"), /先核对/);
  page.refund.elements.confirmed.checked = true;
  page.context.response = async () => { throw Object.assign(new Error("lost response"), {network: true}); };
  await page.run("submitBillingRefund()");
  assert.deepEqual(JSON.parse(page.writes[0].body), {quote_token: refundQuote.quote_token, operation_id: "operation-1"});
  assert.equal(page.node("billing-refund-submit").textContent, "重试原操作");
  page.node("billing-refund-dialog").close();
  page.run("resumeBillingPlanOperation()");
  assert.equal(page.node("billing-refund-dialog").open, true);
  page.context.response = async () => ({...refundQuote, balance_usd: "-0.123456789123", subscription: {...subscription, enabled: false}});
  await page.run("submitBillingRefund()");
  assert.deepEqual(page.writes[0], page.writes[1]);
  assert.match(page.node("billing-refund-message").textContent, /退款成功.*-US\$0\.123456789123/);
  assert.equal(page.run("refreshes"), 1);
});

test("a changed refund quote resets confirmation and requires a fresh preview", async () => {
  const page = dashboard();
  page.context.refundQuote = async () => refundQuote;
  await page.run("openBillingRefund(initialSub)");
  page.refund.elements.confirmed.checked = true;
  page.context.response = async () => { throw Object.assign(new Error("金额已变化"), {status: 409, code: "billing_refund_changed"}); };
  await page.run("submitBillingRefund()");
  assert.equal(page.run("billingPlanOperation"), null);
  assert.equal(page.node("billing-refund-dialog").open, false);
  assert.match(page.node("billing-refund-message").textContent, /重新获取报价/);
  await page.run("openBillingRefund(initialSub)");
  assert.equal(page.refund.elements.confirmed.checked, false);
  assert.equal(page.reads.length, 2);
});

test("switching account scope during recent identity verification prevents the write", async () => {
  const page = dashboard("owner"); page.open(); page.confirm();
  page.run("sensitiveAction = async (operation) => { billingUserID = 'other'; return operation(); }");
  await page.run("submitBillingPurchase()");
  assert.equal(page.writes.length, 0);
  assert.equal(page.run("billingPlanOperation"), null);
  assert.match(page.message(), /查看的用户已变化/);
});

test("a late unauthorized purchase response cannot log out a newer identity", async () => {
  const page = dashboard(); page.open(); page.confirm();
  let finishResponse, fetches = 0;
  page.context.fetch = async () => {
    fetches++;
    return new Promise((resolve) => { finishResponse = resolve; });
  };
  page.run("api = productionAPI; let unauthorized = 0; handleUnauthorized = () => { unauthorized++; };");
  const pending = page.run("submitBillingPurchase()");
  assert.equal(fetches, 1);
  page.run("identityGeneration++; resetBillingPlans(); state = {user: {id: 'new-user', role: 'member'}, recently_verified: true};");
  finishResponse({status: 401, ok: false, json: async () => ({error: {code: "invalid_session"}})});
  await pending;
  assert.equal(page.run("unauthorized"), 0);
  assert.equal(page.run("state.user.id"), "new-user");
  assert.equal(page.run("state.recently_verified"), true);
  assert.equal(page.run("billingPlanOperation"), null);
  assert.equal(page.run("refreshes"), 0);
});

test("a late verification response cannot reauthenticate after leaving the account scope", async () => {
  const page = dashboard("owner"); page.open(); page.confirm();
  let finishResponse;
  page.context.fetch = async () => new Promise((resolve) => { finishResponse = resolve; });
  page.run("api = productionAPI; let reauths = 0; reauthenticate = async () => { reauths++; };");
  const pending = page.run("submitBillingPurchase()");
  page.run("billingUserID = 'other';");
  finishResponse({status: 403, ok: false, json: async () => ({error: {code: "recent_identity_verification_required"}})});
  await pending;
  assert.equal(page.run("reauths"), 0);
  assert.equal(page.run("state.recently_verified"), true);
  assert.equal(page.run("refreshes"), 0);
  assert.equal(page.run("billingPlanOperation.uncertain"), true);
});

test("Owner creates inactive plans with default minimum and edits with a version and warning", async () => {
  const page = dashboard("owner");
  await page.run("openBillingPlanEditor()");
  assert.equal(page.editor.elements.min_period_count.value, "1");
  assert.equal(page.editor.elements.purchase_limit.value, "0");
  assert.equal(page.editor.elements.active.value, "false");
  assert.equal(page.editor.elements.channel_id.value, "standard");
  Object.assign(page.editor.elements.name, {value: "新套餐"});
  page.editor.elements.price_usd.value = "1.01"; page.editor.elements.allowance_usd.value = "10";
  page.editor.elements.reason.value = "试运行";
  await page.run("submitBillingPlan()");
  assert.equal(JSON.parse(page.writes[0].body).active, false);
  assert.equal(JSON.parse(page.writes[0].body).min_period_count, 1);
  assert.equal(JSON.parse(page.writes[0].body).purchase_limit, 0);
  assert.equal(JSON.parse(page.writes[0].body).channel_id, "standard");
  assert.equal(page.writes[0].method, "POST");
  await page.run("openBillingPlanEditor(initialPlan)");
  assert.equal(page.editor.elements.channel_id.value, "custom");
  page.editor.elements.active.value = "false"; page.editor.elements.reason.value = "下架";
  await page.run("submitBillingPlan()");
  assert.equal(page.writes[1].method, "PUT");
  assert.equal(JSON.parse(page.writes[1].body).version, 4);
  assert.equal(JSON.parse(page.writes[1].body).channel_id, "custom");
  assert.equal(page.confirmations.length, 0);
  assert.match(page.node("billing-plan-edit-warning").textContent, /保留已有绑定/);
});

test("Owner edits amount tiers and can switch a ten-day plan back to fixed pricing", async () => {
  const page = dashboard("owner");
  const tiers = [{threshold_usd: "10", multiplier: "1.5"}, {threshold_usd: "20", multiplier: "2"}];
  page.context.tiers = tiers;
  await page.run('Object.assign(initialPlan, {tier: "custom", period_days: 10, amount_tiers: tiers}); openBillingPlanEditor(initialPlan)');
  assert.equal(page.editor.elements.pricing_mode.value, "amount");
  assert.equal(page.node("billing-plan-fixed-pricing").disabled, true);
  assert.equal(page.node("billing-plan-amount-pricing").disabled, false);
  assert.deepEqual(page.snapshot("readBillingPlanAmountTiers()"), tiers);
  page.run('addBillingPlanTier({threshold_usd: "0", multiplier: "1.25"})');
  page.editor.elements.reason.value = "调整额度档位";
  await page.run("submitBillingPlan()");
  const body = JSON.parse(page.writes[0].body);
  assert.equal(body.period_days, 10);
  assert.equal(body.channel_id, customChannel.id);
  assert.deepEqual(body.amount_tiers, [{threshold_usd: "0", multiplier: "1.25"}, ...tiers]);
  assert.ok(!("allowance_usd" in body || "price_usd" in body));
  await page.run("openBillingPlanEditor(initialPlan)");
  page.editor.elements.pricing_mode.value = "fixed";
  page.run('syncBillingPlanPricing(byId("billing-plan-form"))');
  assert.equal(page.node("billing-plan-amount-pricing").disabled, true);
  page.editor.elements.price_usd.value = "8";
  page.editor.elements.allowance_usd.value = "18";
  page.editor.elements.reason.value = "固定额度";
  await page.run("submitBillingPlan()");
  const fixed = JSON.parse(page.writes[1].body);
  assert.equal(fixed.price_usd, "8"); assert.equal(fixed.allowance_usd, "18");
  assert.ok(!("amount_tiers" in fixed));
});

test("Owner cannot submit empty, ambiguous or out-of-range amount tiers", async () => {
  const page = dashboard("owner");
  await page.run("openBillingPlanEditor(initialPlan)");
  page.editor.elements.pricing_mode.value = "amount";
  page.editor.elements.reason.value = "设置分档";
  await assert.rejects(page.run("submitBillingPlan()"), /至少添加一个/);
  page.run('addBillingPlanTier({threshold_usd: "10", multiplier: "1.5"}); addBillingPlanTier({threshold_usd: "10.0", multiplier: "2"})');
  await assert.rejects(page.run("submitBillingPlan()"), /门槛不能重复/);
  const threshold = page.controls(".tier-threshold")[1];
  const multiplier = page.controls(".tier-multiplier")[1];
  threshold.value = "0.0000000000001";
  await assert.rejects(page.run("submitBillingPlan()"), /金额门槛/);
  threshold.value = "0.000000000001"; multiplier.value = "0";
  await assert.rejects(page.run("submitBillingPlan()"), /倍率须大于 0/);
  assert.equal(page.writes.length, 0);
});

test("uncertain Owner edits retry the original frozen fields", async () => {
  const page = dashboard("owner"); await page.run("openBillingPlanEditor(initialPlan)");
  page.editor.elements.reason.value = "更新价格";
  page.context.response = async () => { throw Object.assign(new Error("timeout"), {status: 503}); };
  await page.run("submitBillingPlan()");
  assert.equal(page.editor.elements.price_usd.disabled, true);
  page.editor.elements.price_usd.value = "999";
  page.context.response = null; await page.run("submitBillingPlan()");
  assert.equal(page.writes[0].body, page.writes[1].body);
  assert.equal(page.confirmations.length, 0);
});

test("catalog only requests inactive plans for Owner and resets private state on logout", async () => {
  for (const role of ["member", "owner"]) {
    const page = dashboard(role); await page.run("loadBillingPlans()");
    assert.equal(page.reads[0], `/admin/billing/plans${role === "owner" ? "?include_inactive=true" : ""}`);
    page.open(); page.confirm();
    page.context.response = async () => { throw new Error("unknown"); };
    await page.run("submitBillingPurchase()");
    page.run("resetBillingPlans()");
    assert.equal(page.run("billingPlanOperation"), null);
    assert.equal(page.run("billingPurchaseDraft"), null);
    assert.equal(page.node("billing-purchase-dialog").open, false);
  }
});

test("refresh after a completed transaction includes balances, subscriptions, ledger and catalog", async () => {
  const page = dashboard("owner");
  // Restore the production refresher independently of the transaction fixture.
  const start = application.indexOf("async function refreshBillingPlanData()");
  const end = application.indexOf("\nasync function executeBillingPlanOperation", start);
  page.run(application.slice(start, end));
  page.run("let refreshedParts = []; loadBillingPlans = async () => refreshedParts.push('plans'); loadBillingDetail = async (id, offset) => refreshedParts.push(`detail:${id}:${offset}`); loadBillingUsers = async () => refreshedParts.push('users')");
  assert.equal(await page.run("refreshBillingPlanData()"), true);
  assert.deepEqual(page.snapshot("refreshedParts"), ["plans", "detail:self:0", "users"]);
});

// Official discount. Shared with internal/billing: Go asserts the same vectors.
const discountView = (ratio, revision, enabled = true) => JSON.stringify({enabled, ratio, revision, updated_at: "2099-01-01T00:00:00Z"});
const cardFor = (page, id) => page.node("billing-plans").children.find((card) => card.dataset.planID === id);
const sellerPlan = {...plan, id: "seller-plan", name: "成员套餐", platform: false, channel_id: null, channel: null, seller_name: "Alice", version: 2};

test("discounted prices and ratios match the shared server vectors", () => {
  const page = dashboard();
  for (const [price, ratio, want] of [["9.99", "0.85", "8.491500000000"], ["0.100000000001", "0.85", "0.085000000001"],
    ["0.000000000001", "0.5", "0.000000000001"], ["10.000000000000", "0.8", "8.000000000000"]]) {
    assert.equal(page.run(`billingDiscountedPrice(${JSON.stringify(price)}, ${JSON.stringify(ratio)})`), want, `${price} × ${ratio}`);
  }
  assert.throws(() => page.run('billingDiscountedPrice("0.000000000001", "0.4")'), /无法按此折扣购买/);
  for (const raw of ["0", "1.000001", "0.1234567", "-0.5", " 0.5", "abc", "0.000000", "", "1e-1", ".5"]) {
    assert.throws(() => page.run(`parseDiscountRatio(${JSON.stringify(raw)})`), /折扣比须大于 0/, raw);
  }
  for (const [raw, want] of [["1", "1"], ["0.8", "0.8"], ["0.000001", "0.000001"], ["1.000000", "1"], ["0.850", "0.85"]]) {
    assert.equal(page.run(`parseDiscountRatio(${JSON.stringify(raw)})`), want);
  }
  assert.equal(page.run('discountZheText("0.85")'), "8.5 折");
  assert.equal(page.run('discountZheText("0.8")'), "8 折");
  assert.equal(page.run('discountZheText("0.05")'), "0.5 折");
});

test("official plans show the struck list price and discounted price; member plans stay at list price", () => {
  const page = dashboard();
  page.run(`initialPlan.price_usd = "10.000000000000"; billingPlans = [initialPlan, ${JSON.stringify(sellerPlan)}];
    adoptOfficialDiscount(${discountView("0.8", 3)}); renderBillingPlans();`);
  const official = cardFor(page, "plan-one"), member = cardFor(page, "seller-plan");
  assert.equal(official.dataset.discount, "0.8");
  assert.equal(official.querySelector("del").textContent, "US$10.00");
  assert.equal(official.querySelector(".price-current").textContent, "US$8.00");
  assert.equal(official.querySelector(".price-saving").textContent, "每期立省 US$2.00");
  assert.match(official.querySelector("header").textContent, /官方 8 折/);
  assert.equal(member.dataset.discount, undefined);
  assert.equal(member.querySelector("del"), null);
  assert.match(member.textContent, /US\$0\.100000000001 \/ 期/);
  // An older revision never replaces a newer one; a disabled or 1.0 ratio lists at full price.
  assert.equal(page.run(`adoptOfficialDiscount(${discountView("0.5", 2)})`), false);
  assert.equal(page.run("officialDiscountView.ratio"), "0.8");
  for (const view of [discountView("0.8", 4, false), discountView("1.000000", 5)]) {
    page.run(`adoptOfficialDiscount(${view}); renderBillingPlans();`);
    assert.equal(cardFor(page, "plan-one").querySelector("del"), null);
    assert.match(cardFor(page, "plan-one").textContent, /US\$10\.00 \/ 期/);
  }
  // One unusable quote falls back to the list price without hiding the catalog.
  page.run(`initialPlan.price_usd = "0.000000000001"; adoptOfficialDiscount(${discountView("0.4", 6)}); renderBillingPlans();`);
  assert.equal(page.node("billing-plans").children.length, 2);
  assert.equal(cardFor(page, "plan-one").querySelector("del"), null);
});

test("purchase and renewal confirm the frozen discounted quote and send its ratio", async () => {
  for (const kind of ["purchase", "renewal"]) {
    const page = dashboard();
    page.run(`initialPlan.price_usd = "10.000000000000"; adoptOfficialDiscount(${discountView("0.8", 3)});`);
    page.open(kind);
    // Screen readers hear which price is the list price and which is charged.
    assert.match(page.node("billing-purchase-plan").textContent, /日常套餐 · 每期\s+原价\s+US\$10\.00\s+折后价\s+US\$8\.00\s+（官方 8 折）/);
    assert.deepEqual(page.node("billing-purchase-plan").querySelectorAll(".sr-only").map((label) => label.textContent), ["原价", "折后价"]);
    let summary = page.node("billing-purchase-summary").textContent;
    assert.match(summary, /本次金额：US\$8\.00 × 2 期(?: × 1 份)? = US\$16\.00/);
    assert.match(summary, /原价\s+US\$20\.00\s+· 官方 8 折 · 节省 US\$4\.00/);
    if (kind === "renewal") assert.match(summary, /追加 2 期/);
    // A newer discount arriving while the dialog is open does not change the confirmed quote.
    page.run(`adoptOfficialDiscount(${discountView("0.5", 4)})`);
    page.purchase.elements.period_count.value = "3"; page.run("updateBillingPurchaseSummary()");
    summary = page.node("billing-purchase-summary").textContent;
    assert.match(summary, /本次金额：US\$8\.00 × 3 期(?: × 1 份)? = US\$24\.00/);
    assert.match(summary, /原价\s+US\$30\.00\s+· 官方 8 折 · 节省 US\$6\.00/);
    page.context.response = async () => ({plan: structuredClone(plan), subscription: structuredClone(subscription), total_usd: "24.000000000000", balance_usd: "76",
      discount: {ratio: "0.8", revision: 3, unit_price_usd: "8.000000000000", list_total_usd: "30.000000000000"}});
    page.confirm(); await page.run("submitBillingPurchase()");
    const body = JSON.parse(page.writes[0].body);
    assert.equal(body.discount_ratio, "0.8");
    assert.equal(body.period_count, 3);
    assert.equal(page.writes[0].url, kind === "purchase" ? "/admin/billing/me/purchases" : "/admin/billing/me/subscriptions/sub-one/renewals");
    assert.match(page.node("billing-plan-message").textContent, /(?:续费成功|已购买 1 个独立订阅)，已扣款 US\$24\.00（原价 US\$30\.00，官方 8 折），现金余额 US\$76\.00。/);
  }
});

test("the frozen discount applies to every copy and period of a custom amount but never lowers its quota", async () => {
  const page = dashboard();
  page.run(`Object.assign(initialPlan, {tier: "custom", period_days: 10, amount_tiers: [{threshold_usd: "10", multiplier: "1.5"}]});
    adoptOfficialDiscount(${discountView("0.8", 3)}); renderBillingPlans();`);
  // A custom-amount card has no list price to strike through but still names the discount.
  const card = cardFor(page, "plan-one");
  assert.equal(card.dataset.discount, "0.8");
  assert.equal(card.querySelector("del"), null);
  assert.match(card.querySelector("header").textContent, /官方 8 折/);
  assert.match(card.querySelector(".price-saving").textContent, /按所填金额的 8 折扣款/);
  page.open();
  assert.equal(page.node("billing-purchase-plan").textContent, "日常套餐（官方 8 折）");
  page.purchase.elements.quantity.value = "2";
  page.purchase.elements.period_count.value = "3";
  page.purchase.elements.amount_usd.value = "15.5";
  page.run("updateBillingPurchaseSummary()");
  const summary = page.node("billing-purchase-summary").textContent;
  assert.match(summary, /本次金额：US\$12\.40 × 3 期 × 2 份 = US\$74\.40/);
  assert.match(summary, /原价\s+US\$93\.00\s+· 官方 8 折 · 节省 US\$18\.60/);
  assert.match(summary, /US\$15\.50 × 1\.5 = US\$23\.25/);
  // A list amount whose discounted price rounds to zero is refused before sending.
  page.purchase.elements.amount_usd.value = "0.000000000001";
  page.run(`adoptOfficialDiscount(${discountView("0.4", 4)})`);
  page.run(`billingPurchaseDraft.discount = {ratio: "0.4", revision: 4}`);
  page.confirm();
  await assert.rejects(page.run("submitBillingPurchase()"), /无法按此折扣购买/);
  assert.equal(page.writes.length, 0);
  page.run(`billingPurchaseDraft.discount = {ratio: "0.8", revision: 3}`);
  page.purchase.elements.amount_usd.value = "15.5";
  page.context.response = async () => ({plan, subscription, subscriptions: [subscription, {...subscription, id: "sub-two"}], total_usd: "74.4", balance_usd: "25.6",
    discount: {ratio: "0.8", revision: 3, unit_price_usd: "12.400000000000", list_total_usd: "93.000000000000"}});
  await page.run("submitBillingPurchase()");
  assert.deepEqual(JSON.parse(page.writes[0].body), {plan_id: plan.id, plan_version: 4, period_count: 3, quantity: 2, amount_usd: "15.5", discount_ratio: "0.8", operation_id: "operation-1"});
  assert.match(page.node("billing-plan-message").textContent, /已购买 2 个独立订阅，已扣款 US\$74\.40（原价 US\$93\.00，官方 8 折）/);
});

test("member plans and manual drafts never send a discount ratio", async () => {
  const page = dashboard();
  page.run(`adoptOfficialDiscount(${discountView("0.8", 3)}); openBillingPurchase(${JSON.stringify(sellerPlan)})`);
  assert.equal(page.run("billingPurchaseDraft.discount"), null);
  assert.match(page.node("billing-purchase-summary").textContent, /本次金额：US\$0\.100000000001 × 2 期/);
  assert.doesNotMatch(page.node("billing-purchase-summary").textContent, /原价/);
  page.confirm(); await page.run("submitBillingPurchase()");
  assert.equal(Object.hasOwn(JSON.parse(page.writes[0].body), "discount_ratio"), false);
  // A draft built without a discount (older callers) is treated as list price.
  page.run(`billingPurchaseDraft = {kind: "purchase", plan: initialPlan, userID: "self", generation: identityGeneration, thirdParty: false};`);
  page.confirm(); await page.run("submitBillingPurchase()");
  assert.equal(Object.hasOwn(JSON.parse(page.writes[1].body), "discount_ratio"), false);
});

test("a changed official discount closes the dialog, refreshes and asks for a new confirmation", async () => {
  const page = dashboard();
  // The catalog refresh is the real one; only the other refresh parts are skipped.
  page.run(`initialPlan.price_usd = "10"; adoptOfficialDiscount(${discountView("0.8", 3)}); let stateRefreshes = 0; refreshState = async () => { stateRefreshes++; };
    refreshBillingPlanData = async () => { refreshes++; await loadBillingPlans(); return true; };`);
  page.open(); page.confirm();
  // The Owner changed the ratio after the dialog opened.
  page.context.catalogDiscount = JSON.parse(discountView("0.5", 4));
  page.context.response = async () => { throw Object.assign(new Error("官方折扣已变更，请刷新后重新确认价格"), {status: 409, code: "official_discount_changed"}); };
  await page.run("submitBillingPurchase()");
  assert.equal(page.node("billing-purchase-dialog").open, false);
  assert.equal(page.run("billingPlanOperation"), null);
  assert.equal(page.run("refreshes"), 1);
  assert.equal(page.node("billing-plan-message").textContent, "官方折扣已变更，请重新确认价格。");
  // The refreshed catalog brought the new ratio to the cards and the banner.
  assert.equal(page.run("officialDiscountView.ratio"), "0.5");
  assert.equal(cardFor(page, "plan-one").dataset.discount, "0.5");
  assert.match(page.node("promotion-banner").textContent, /购买或续费官方套餐享 5 折/);
  page.context.response = null; page.open();
  assert.equal(page.purchase.elements.confirmed.checked, false);
  assert.match(page.node("billing-purchase-summary").textContent, /本次金额：US\$5\.00 × 2 期 × 1 份 = US\$10\.00/);
  page.confirm(); await page.run("submitBillingPurchase()");
  assert.equal(JSON.parse(page.writes[1].body).discount_ratio, "0.5");
  assert.notEqual(JSON.parse(page.writes[0].body).operation_id, JSON.parse(page.writes[1].body).operation_id);
});

test("state reads and catalog loads bring fresh discount data to the banner and cards", async () => {
  const page = dashboard();
  // Everything renderState draws besides the promotions is out of scope here.
  page.run(`for (const name of ["renderMarketReviewBadge", "stopProviderOAuth", "renderCurrentIdentity", "renderDevices", "renderProjects",
    "renderAPIKeys", "renderPasskeys", "renderLoginMethods", "renderIdentityLink", "renderSelects", "renderBrowserHandoff",
    "renderResourceSummary", "renderOnboarding", "routeFromHash"]) globalThis[name] = () => {};`);
  const banner = page.node("promotion-banner");
  const session = (promotions) => JSON.stringify({user: {id: "self", role: "member"}, recently_verified: true, ...(promotions ? {promotions} : {})});
  const reduced = {...channel, revision: 2, families: {...channel.families, gpt: {enabled: true, multiplier: "0.800000000000"}}};
  page.run(`renderState(${session({official_discount: JSON.parse(discountView("0.8", 3)), default_channel: reduced})})`);
  assert.equal(banner.classList.contains("hidden"), false);
  assert.match(banner.textContent, /购买或续费官方套餐享 8 折/);
  assert.match(banner.textContent, /默认渠道降价：\s*GPT 0\.8×/);
  assert.equal(cardFor(page, "plan-one").dataset.discount, "0.8");
  // A catalog load carrying a newer setting moves the cards and the banner to it.
  page.context.catalogDiscount = JSON.parse(discountView("0.75", 4));
  await page.run("loadBillingPlans()");
  assert.equal(page.reads.at(-1), "/admin/billing/plans");
  assert.equal(page.run("officialDiscountView.ratio"), "0.75");
  assert.equal(cardFor(page, "plan-one").dataset.discount, "0.75");
  assert.match(cardFor(page, "plan-one").querySelector("header").textContent, /官方 7\.5 折/);
  assert.match(banner.textContent, /购买或续费官方套餐享 7\.5 折/);
  // A state read without promotions (the server failed to read them) or with an older revision changes nothing.
  page.run(`renderState(${session(null)}); renderState(${session({official_discount: JSON.parse(discountView("0.9", 3))})})`);
  assert.equal(page.run("officialDiscountView.ratio"), "0.75");
  assert.match(banner.textContent, /享 7\.5 折/);
  // A catalog without the key keeps the shown setting; a newer state read turns the discount off.
  page.context.catalogDiscount = null;
  await page.run("loadBillingPlans()");
  assert.equal(cardFor(page, "plan-one").dataset.discount, "0.75");
  page.run(`renderState(${session({official_discount: JSON.parse(discountView("0.75", 5, false))})})`);
  assert.equal(cardFor(page, "plan-one").dataset.discount, undefined);
  assert.doesNotMatch(banner.textContent, /官方套餐享/);
  assert.match(banner.textContent, /默认渠道降价/);
});

test("the promotion banner shows active offers, stays dismissed for the same content and hides without offers", () => {
  const page = dashboard();
  const banner = page.node("promotion-banner");
  const reducedChannel = (revision, gpt = "0.800000000000") => JSON.stringify({...channel, revision, families: {
    gpt: {enabled: true, multiplier: gpt}, gemini: {enabled: false, multiplier: "0.5"}, claude: {enabled: true, multiplier: "0.900000000000"}}});
  page.run("renderPromotionBanner()");
  assert.equal(banner.classList.contains("hidden"), true);
  page.run(`adoptPromotions({official_discount: ${discountView("0.8", 3)}, default_channel: ${reducedChannel(2)}})`);
  assert.equal(banner.classList.contains("hidden"), false);
  assert.match(banner.textContent, /官方 8 折\s+购买或续费官方套餐享 8 折，结算自动生效。\s+查看套餐 →/);
  assert.match(banner.textContent, /默认渠道降价：\s*GPT 0\.8×（8 折）\s*、\s*Claude 0\.9×（9 折）\s*，绑定默认渠道的官方套餐额度消耗更少。/);
  assert.doesNotMatch(banner.textContent, /Gemini/);
  assert.equal(banner.querySelector("a").attributes.href, "#plans");
  const close = banner.querySelector(".promotion-banner-close");
  assert.equal(close.attributes["aria-label"], "关闭优惠提示");
  const focused = [];
  page.node("content").focus = (options) => focused.push(JSON.stringify(options));
  close.listeners.click();
  assert.equal(banner.classList.contains("hidden"), true);
  // The removed button hands keyboard focus to the page content.
  assert.deepEqual(focused, ['{"preventScroll":true}']);
  // Repeated state reads with the same content keep it dismissed.
  page.run(`adoptPromotions({official_discount: ${discountView("0.8", 3)}, default_channel: ${reducedChannel(2)}})`);
  assert.equal(banner.classList.contains("hidden"), true);
  // New content shows it again.
  page.run(`adoptPromotions({official_discount: ${discountView("0.7", 4)}})`);
  assert.equal(banner.classList.contains("hidden"), false);
  assert.match(banner.textContent, /购买或续费官方套餐享 7 折/);
  assert.match(banner.textContent, /默认渠道降价/);
  // Only the default channel left: no discount item.
  page.run(`adoptPromotions({official_discount: ${discountView("0.7", 5, false)}})`);
  assert.doesNotMatch(banner.textContent, /官方套餐享/);
  assert.match(banner.textContent, /GPT 0\.8×/);
  // No offers at all hides the banner; a stale response cannot bring it back.
  page.run(`adoptPromotions({default_channel: ${reducedChannel(3, "1")}}); adoptPromotions({default_channel: {...${reducedChannel(3, "1")}, families: {gpt: {enabled: true, multiplier: "1"}, gemini: {enabled: true, multiplier: "1"}, claude: {enabled: true, multiplier: "1"}}}})`);
  assert.equal(banner.classList.contains("hidden"), true);
  assert.equal(banner.children.length, 0);
  page.run(`adoptPromotions({official_discount: ${discountView("0.8", 3)}, default_channel: ${reducedChannel(2)}})`);
  assert.equal(banner.classList.contains("hidden"), true);
  // A missing promotions object changes nothing; a reset forgets everything.
  page.run(`adoptPromotions({official_discount: ${discountView("0.6", 6)}}); adoptPromotions(undefined)`);
  assert.equal(banner.classList.contains("hidden"), false);
  page.run("resetPromotions()");
  assert.equal(banner.classList.contains("hidden"), true);
  assert.equal(page.run("officialDiscountView"), null);
  assert.equal(page.run("defaultChannelView"), null);
  page.run("state = null; officialDiscountView = {enabled: true, ratio: '0.5', revision: 9}; renderPromotionBanner()");
  assert.equal(banner.classList.contains("hidden"), true);
});

test("Owner discount form validates, previews, protects edits and retries with a stable operation", async () => {
  const page = dashboard("owner");
  const form = page.discountForm, {enabled, ratio} = form.elements;
  const submit = () => page.run("submitOfficialDiscount()");
  page.run("syncOfficialDiscountControls()");
  assert.equal(page.node("official-discount-save").disabled, true);
  await assert.rejects(submit(), /尚未加载/);
  page.run(`adoptPromotions({official_discount: ${discountView("1", 1, false)}})`);
  assert.equal(enabled.checked, false); assert.equal(ratio.value, "1");
  assert.equal(page.node("official-discount-status").textContent, "未开启");
  assert.equal(page.node("official-discount-save").disabled, false);
  assert.match(page.node("official-discount-preview").textContent, /折扣比 1 即原价/);
  enabled.checked = true;
  for (const raw of ["0", "1.5", "0.1234567", "abc", ""]) {
    ratio.value = raw;
    await assert.rejects(submit(), /折扣比须大于 0 且不超过 1，最多 6 位小数/, raw);
  }
  assert.equal(page.writes.length, 0);
  ratio.value = "0.8"; page.run("updateOfficialDiscountPreview()");
  assert.equal(page.node("official-discount-preview").textContent, "8 折 · 例：US$10.00 → US$8.00");
  ratio.value = "0.85"; page.run("updateOfficialDiscountPreview()");
  assert.equal(page.node("official-discount-preview").textContent, "8.5 折 · 例：US$10.00 → US$8.50");
  // Another page saves while this form holds an edit: the edit stays and a warning shows.
  page.run(`adoptPromotions({official_discount: ${discountView("0.9", 2)}})`);
  assert.equal(enabled.checked, true); assert.equal(ratio.value, "0.85");
  assert.match(page.message(form), /设置已在其他页面更新/);
  // Saving the stale edit conflicts, loads the newest setting and refreshes the catalog.
  page.context.response = async () => { throw Object.assign(new Error("折扣设置已在其他页面修改，请刷新后重试"), {status: 409, code: "official_discount_conflict"}); };
  await submit();
  assert.equal(JSON.parse(page.writes[0].body).revision, 1);
  assert.equal(ratio.value, "0.9"); assert.equal(enabled.checked, true);
  assert.match(page.message(form), /已载入最新设置/);
  assert.ok(page.reads.includes("/admin/billing/plans?include_inactive=true"));
  // An unknown failure keeps the exact payload and operation ID for the retry.
  ratio.value = "0.80";
  page.context.response = async () => { throw Object.assign(new Error("网关超时"), {status: 503}); };
  await submit();
  assert.match(page.message(form), /网关超时/);
  ratio.value = "0.8";
  page.run("let reauths = 0; reauthenticate = async () => { reauths++; state.recently_verified = true; };");
  const saved = {official_discount: JSON.parse(discountView("0.8", 3))};
  let attempts = 0;
  page.context.response = async () => {
    if (++attempts === 1) throw Object.assign(new Error("需要验证"), {status: 403, code: "recent_identity_verification_required"});
    return saved;
  };
  page.run(`billingPlans = [initialPlan]; initialPlan.price_usd = "10";`);
  await submit();
  const bodies = page.writes.slice(1).map((write) => write.body);
  assert.equal(bodies.length, 3);
  assert.equal(new Set(bodies).size, 1);
  assert.deepEqual(JSON.parse(bodies[0]), {enabled: true, ratio: "0.8", revision: 2, operation_id: JSON.parse(bodies[0]).operation_id});
  assert.equal(page.run("reauths"), 1);
  assert.equal(page.writes.every((write) => write.method === "PUT" && write.url === "/admin/billing/official-discount"), true);
  assert.match(page.message(form), /已保存：官方套餐 8 折，从下一笔交易起生效。/);
  assert.equal(page.node("official-discount-status").textContent, "已开启 · 官方 8 折");
  assert.equal(page.run("officialDiscountRetry"), null);
  assert.equal(cardFor(page, "plan-one").dataset.discount, "0.8");
  assert.equal(page.node("promotion-banner").classList.contains("hidden"), false);
  // A changed payload after success gets a fresh operation ID.
  page.context.response = async () => ({official_discount: JSON.parse(discountView("0.7", 4))});
  ratio.value = "0.7"; await submit();
  assert.notEqual(JSON.parse(page.writes.at(-1).body).operation_id, JSON.parse(bodies[0]).operation_id);
  assert.equal(JSON.parse(page.writes.at(-1).body).revision, 3);
  // A member never renders or submits the Owner form.
  page.run("state.user.role = 'member'"); await submit();
  assert.equal(page.writes.length, 5);
});

test("buyers see what a limited plan has left and cannot buy more than that", async () => {
  const page = dashboard("member");
  page.run("Object.assign(initialPlan, {purchase_limit: 5, purchases_remaining: 2}); renderBillingPlans()");
  assert.match(page.node("billing-plans").textContent, /限购 5 份 · 剩余 2 份/);
  assert.doesNotMatch(page.node("billing-plans").textContent, /已购/);
  assert.equal(page.controls("[data-billing-buy]").length, 1);
  page.open();
  assert.equal(page.node("billing-purchase-dialog").open, true);
  assert.equal(page.purchase.elements.quantity.max, "2");
  assert.match(page.node("billing-purchase-minimum").textContent, /剩余 2 份/);
  page.purchase.elements.quantity.value = "3";
  page.purchase.elements.period_count.value = "2";
  page.confirm();
  await assert.rejects(page.run("submitBillingPurchase()"), /剩余可购 2 份/);
  assert.equal(page.writes.length, 0);
  page.purchase.elements.quantity.value = "2";
  await page.run("submitBillingPurchase()");
  assert.equal(JSON.parse(page.writes[0].body).quantity, 2);
});

test("a sold-out plan offers no purchase but its subscriptions still renew", () => {
  const page = dashboard("member");
  page.run("Object.assign(initialPlan, {purchase_limit: 3, purchases_remaining: 0}); renderBillingPlans()");
  assert.match(page.node("billing-plans").textContent, /已售罄/);
  assert.equal(page.controls("[data-billing-buy]").length, 0);
  page.open();
  assert.notEqual(page.node("billing-purchase-dialog").open, true);
  // A limited plan without a usable figure reads as sold out.
  assert.equal(page.run('planSoldOut({purchase_limit: 3})'), true);
  assert.equal(page.run('planSoldOut({purchase_limit: 0})'), false);
  page.open("renewal");
  assert.equal(page.node("billing-purchase-dialog").open, true);
});

test("the Owner sees the purchased count, sets a limit and resets the count", async () => {
  const page = dashboard("owner");
  page.run(`Object.assign(initialPlan, {purchase_limit: 5, purchased_count: 5, purchases_remaining: 0,
    purchases_counted_since: "2099-01-01T00:00:00Z"}); renderBillingPlans()`);
  assert.match(page.node("billing-plans").textContent, /已购 5 \/ 限购 5 份/);
  assert.ok(page.controls("button").some((button) => button.text === "重置已购"));
  await page.run("resetBillingPlanPurchases(initialPlan)");
  assert.equal(page.confirmations.length, 1);
  assert.deepEqual(page.writes[0], {url: "/admin/billing/plans/plan-one/purchases/reset", method: "POST", body: "{}"});
  await page.run("openBillingPlanEditor(initialPlan)");
  assert.equal(page.editor.elements.purchase_limit.value, "5");
  page.editor.elements.reason.value = "调整限购";
  for (const value of ["-1", "1.5", "1000001", ""]) {
    page.editor.elements.purchase_limit.value = value;
    await assert.rejects(page.run("submitBillingPlan()"), /限购数量/);
  }
  page.editor.elements.purchase_limit.value = "20";
  await page.run("submitBillingPlan()");
  const body = JSON.parse(page.writes.at(-1).body);
  assert.equal(page.writes.at(-1).method, "PUT");
  assert.equal(body.purchase_limit, 20);
});
