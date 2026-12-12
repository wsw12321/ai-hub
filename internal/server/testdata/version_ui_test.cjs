"use strict";

const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");
const source = readFileSync(path.join(__dirname, "../assets/app.js"), "utf8");
const target = "a".repeat(40), previous = "b".repeat(40);
const job = {id: "1", action: "upgrade", status: "running", logs: ["下载中"]};

function dashboard() {
  const nodes = new Map();
  const getElementById = id => {
    if (!nodes.has(id)) nodes.set(id, {
      value: "", dataset: {}, classList: {add() {}, remove() {}, toggle() {}},
      replaceChildren() { this.textContent = ""; }, removeAttribute(key) { delete this[key]; },
    });
    return nodes.get(id);
  };
  const timers = new Map(), posts = [], prompts = [];
  let seq = 0;
  const context = vm.createContext({
    document: {getElementById, querySelectorAll: () => []},
    window: {
      setTimeout(fn) { timers.set(++seq, fn); return seq; },
      clearTimeout(id) { timers.delete(id); },
      confirm(message) { prompts.push(message); return true; },
    },
    location: {hash: "#versions"}, URLSearchParams,
    snapshot: {previous, jobs: [], services: [], backups: [], commits: [{revision: target, subject: "test"}]},
    async fetch(url, options) {
      if (options.method === "POST") {
        assert.equal(url, "/admin/versions/jobs");
        posts.push(JSON.parse(options.body));
        return {ok: true, status: 202, json: async () => job};
      }
      assert.equal(url, "/admin/versions");
      return {ok: true, json: async () => context.snapshot};
    },
  });
  const run = code => vm.runInContext(code, context);
  run(source.slice(0, source.lastIndexOf("\nstart().catch(")));
  run(`state = {user: {id: "owner", role: "owner"}, recently_verified: true};
       renderVersions = () => {}; renderVersionJobs = () => {}; notice = () => {};`);
  getElementById("versions-revision").value = target;
  return {context, run, posts, prompts, timers, node: getElementById};
}

test("member cannot open the page, fetch status or submit work", async () => {
  const {run} = dashboard();
  run('state.user.role = "member";');
  assert.equal(run('sectionAllowed("versions")'), false);
  await run("loadVersions()");
  assert.equal(run("versionSnapshot"), null);
  await run('submitVersionJob({versionAction: "backup"})');
  assert.equal(run("versionPending"), null);
});

test("confirmed jobs send only the requested fields, with the selected full SHA or previous deployment", async () => {
  const {run, posts, prompts} = dashboard();
  await run("loadVersions()");
  for (const command of [
    {action: "fetch"}, {action: "select", revision: target}, {action: "pull", revision: target},
    {action: "upgrade", revision: target}, {action: "upgrade", revision: target, service: "gateway"},
    {action: "rollback", revision: previous}, {action: "backup"},
    {action: "drill", backup: "gateway-20261212T040000Z.dump.age"}, {action: "restart", service: "codex-compat"},
  ]) {
    const {action: versionAction, service, backup} = command;
    await run(`submitVersionJob(${JSON.stringify({versionAction, service, backup})})`);
    assert.deepEqual(posts.at(-1), command);
  }
  assert.equal(prompts.length, 4);
  assert.ok(prompts[1].includes("gateway") && prompts[1].includes(target));
  assert.ok(prompts[2].includes(previous));
  run("window.confirm = () => false");
  await run('submitVersionJob({versionAction: "upgrade"})');
  assert.equal(posts.length, 9);
});

test("reauthentication locks the selected operation and rejects stale identities", async () => {
  const {run, posts} = dashboard();
  await run("loadVersions()");
  run("state.recently_verified = false; let done; reauthenticate = () => new Promise(resolve => {done = resolve;})");
  const pending = run('submitVersionJob({versionAction: "upgrade"})');
  await run('submitVersionJob({versionAction: "backup"})');
  assert.equal(run("versionPending.action"), "upgrade");
  run('identityGeneration++; resetVersions(); done();');
  await pending;
  assert.deepEqual(posts, []);
});

test("a gateway outage during an accepted upgrade retries only reads and blocks concurrent writes", async () => {
  const {run, context, posts, timers, node} = dashboard();
  await run("loadVersions()");
  const fetch = context.fetch;
  context.fetch = (url, options) => options.method === "POST" ? fetch(url, options) : Promise.reject(new Error("offline"));
  await run('submitVersionJob({versionAction: "upgrade"})');
  assert.match(node("versions-message").textContent, /重连/);
  await run('submitVersionJob({versionAction: "backup"})');
  assert.equal(timers.size, 1);
  context.fetch = fetch;
  context.snapshot.jobs = [job];
  await [...timers.values()][0]();
  assert.equal(run("versionBusy()"), true);
  context.snapshot.jobs = [{...job, status: "succeeded"}];
  await [...timers.values()][0]();
  assert.equal(run("versionBusy()"), false);
  assert.equal(timers.size, 0);
  assert.equal(posts.length, 1);
});

test("late status after a user change cannot render private history or restart polling", async () => {
  const {run, context, timers, node} = dashboard();
  let resolve;
  context.fetch = () => new Promise(done => { resolve = done; });
  const pending = run("loadVersions()");
  node("versions-current").title = target;
  run('identityGeneration++; resetVersions(); state.user.role = "member";');
  resolve({ok: true, json: async () => ({...context.snapshot, jobs: [job]})});
  await pending;
  assert.equal(run("versionSnapshot"), null);
  assert.equal(node("versions-current").title, undefined);
  assert.equal(timers.size, 0);
});
