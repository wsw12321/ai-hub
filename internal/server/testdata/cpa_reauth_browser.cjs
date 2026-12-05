"use strict";

// Synthetic data; every network request is intercepted. The CPA panel opens
// its own identity verification when the Gateway refuses a credential
// operation for want of a recent one, then repeats that operation.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const origin = "http://127.0.0.1:8765";
const assets = path.join(__dirname, "../assets/cpa");
const screenshots = process.env.SCREENSHOT_DIR || path.join(__dirname, "../../../docs/screenshots");
const csp = "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'";

(async () => {
  const browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE });
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 1100 }, locale: "zh-CN" });
    const errors = [], writes = [];
    let verified = false;
    page.on("pageerror", error => errors.push(error.message));
    page.on("console", event => {
      if (event.type() === "error" && !/status of (403|401)/.test(event.text())) errors.push(event.text());
    });
    const account = { id: "0123456789abcdef", alias: "", display_name: "Codex 团队账号", email_masked: "te***@example.test", status: "available", cliproxy_status: "active", gateway_manual_status: "enabled", gateway_quota_status: "available" };
    await page.route("**/*", async route => {
      const request = route.request(), url = new URL(request.url());
      assert.equal(url.origin, origin);
      const send = (body, status = 200) => route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) });
      if (url.pathname === "/static/theme.js") return route.fulfill({ contentType: "application/javascript", body: fs.readFileSync(path.join(assets, "../theme.js")) });
      if (url.pathname === "/static/favicon.svg") return route.fulfill({ contentType: "image/svg+xml", body: fs.readFileSync(path.join(assets, "../favicon.svg")) });
      if (url.pathname === "/admin/cpa/") return route.fulfill({ status: 200, contentType: "text/html", headers: { "Content-Security-Policy": csp }, body: fs.readFileSync(path.join(assets, "index.html")) });
      if (url.pathname.startsWith("/admin/cpa/assets/")) {
        const name = path.basename(url.pathname);
        assert.ok(["panel.js", "panel.css"].includes(name));
        return route.fulfill({ status: 200, contentType: name.endsWith("js") ? "application/javascript" : "text/css", body: fs.readFileSync(path.join(assets, name)) });
      }
      if (url.pathname === "/admin/egress-servers") return send({ servers: [] });
      if (url.pathname === "/admin/cpa/api/codex/accounts") return send({ accounts: [account] });
      if (url.pathname === "/admin/state") return send({ user: { id: "owner", role: "owner" }, login_methods: { passkey: false, password: true, oidc: true }, recently_verified: verified });
      if (request.method() !== "GET") writes.push({ path: url.pathname, method: request.method(), body: request.postDataJSON() });
      if (url.pathname === "/auth/password/reauth") {
        if (request.postDataJSON().password !== "correct horse") return send({ error: { code: "invalid_password", message: "密码不正确" } }, 401);
        verified = true;
        return send({ ok: true });
      }
      if (url.pathname.endsWith("/status") || url.pathname.endsWith("/refresh")) {
        if (!verified) return send({ error: { code: "recent_identity_verification_required", message: "此操作需要在 5 分钟内再次验证身份" } }, 403);
        return send({ status: "ok" });
      }
      throw new Error(`Unexpected request ${request.method()} ${url.pathname}`);
    });

    await page.goto(origin + "/admin/cpa/?verified=water5");
    await page.getByRole("heading", { name: "Codex 团队账号" }).waitFor();
    // The SSO callback's return marker is consumed and leaves no trace in the address.
    await page.getByRole("status").filter({ hasText: "吾水阁账号验证成功" }).waitFor();
    assert.equal(new URL(page.url()).search, "");

    // Cancelling leaves the operation undone.
    await page.getByRole("button", { name: "刷新凭据", exact: true }).click();
    const dialog = page.getByRole("dialog", { name: "再次验证身份" });
    await dialog.waitFor();
    await dialog.getByRole("button", { name: "取消" }).click();
    await page.getByRole("status").filter({ hasText: "身份验证已取消" }).waitFor();
    assert.equal(writes.filter(write => write.path.endsWith("/refresh")).length, 1);

    // A refused write opens verification at once; success repeats the same write.
    await page.getByRole("button", { name: "停用", exact: true }).click();
    await dialog.waitFor();
    assert.equal(await page.getByLabel("验证方式").inputValue(), "password");
    await page.getByLabel("验证方式").selectOption("oidc");
    await dialog.getByText("将前往吾水阁账号完成验证").waitFor();
    await page.getByLabel("验证方式").selectOption("password");
    await page.getByLabel("当前密码").fill("wrong");
    await dialog.getByRole("button", { name: "验证并继续" }).click();
    await dialog.getByRole("alert").filter({ hasText: "密码不正确" }).waitFor();
    await page.getByLabel("当前密码").fill("correct horse");
    fs.mkdirSync(screenshots, { recursive: true });
    await page.screenshot({ path: path.join(screenshots, "cpa-reauth-desktop.png"), animations: "disabled" });
    await page.setViewportSize({ width: 390, height: 844 });
    await page.screenshot({ path: path.join(screenshots, "cpa-reauth-mobile.png"), animations: "disabled" });
    await page.setViewportSize({ width: 1440, height: 1100 });
    await dialog.getByRole("button", { name: "验证并继续" }).click();
    await page.getByRole("status").filter({ hasText: "操作完成" }).waitFor();
    assert.equal(await dialog.count(), 0);
    const status = writes.filter(write => write.path.endsWith("/status"));
    assert.equal(status.length, 2);
    assert.deepEqual(status[0].body, status[1].body);
    assert.deepEqual(status[1].body, { enabled: false });
    assert.equal(await page.evaluate(() => sessionStorage.length), 0);
    assert.ok(!(await page.locator("body").textContent()).includes("correct horse"));
    assert.deepEqual(errors, []);
    console.log("CPA panel: verification opens on refusal, cancel leaves the operation undone, success repeats it");
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exitCode = 1; });
