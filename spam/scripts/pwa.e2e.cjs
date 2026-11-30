// PWA check against a running node on :8080 (serving the production build).
//   node scripts/pwa.e2e.cjs     (needs Playwright's Chromium)
const { chromium, devices } = require("playwright");
const assert = require("node:assert/strict");
const URL0 = process.env.BASE || "http://localhost:8080";
(async () => {
  const browser = await chromium.launch();
  const ctx = await browser.newContext();
  const page = await ctx.newPage();
  const bad = [];
  page.on("console", (m) => { if (/content security policy|refused to/i.test(m.text())) bad.push(m.text()); });
  const r = await page.goto(URL0 + "/");
  assert.match(r.headers()["content-security-policy"], /worker-src 'self'/);

  // 1. manifest is served correctly and complete
  const mres = await page.request.get(URL0 + "/manifest.webmanifest");
  assert.equal(mres.headers()["content-type"], "application/manifest+json");
  assert.equal(mres.headers()["cache-control"], "no-cache");
  const m = await mres.json();
  assert.equal(m.display, "standalone"); assert.equal(m.start_url, "/");
  for (const ic of m.icons) {
    const buf = await (await page.request.get(URL0 + ic.src)).body();
    const w = buf.readUInt32BE(16), h = buf.readUInt32BE(20);
    assert.equal(`${w}x${h}`, ic.sizes, ic.src);
  }
  assert.ok(m.icons.some((i) => i.purpose === "maskable") && m.icons.some((i) => i.sizes === "192x192") && m.icons.some((i) => i.sizes === "512x512"));
  console.log("ok  manifest + icons (192, 512, maskable) valid");

  // 2. Chrome's own installability check
  const cdp = await ctx.newCDPSession(page);
  await page.reload(); await page.waitForTimeout(500);
  const { installabilityErrors } = await cdp.send("Page.getInstallabilityErrors");
  assert.deepEqual(installabilityErrors, [], "installability errors: " + JSON.stringify(installabilityErrors));
  console.log("ok  Chrome reports no installability errors");

  // 3. service worker active + controlling, served no-cache
  const sw = await page.request.get(URL0 + "/sw.js");
  assert.equal(sw.headers()["cache-control"], "no-cache");
  await page.evaluate(() => navigator.serviceWorker.ready);
  await page.reload();
  await page.waitForFunction(() => !!navigator.serviceWorker.controller);
  console.log("ok  service worker active and controlling the page");

  // 4. use the app online so the shell + assets are cached, create an account, load data
  await page.goto(URL0 + "/account");
  await page.click("text=Create account");
  await page.goto(URL0 + "/");
  await page.fill("input[placeholder=username]", "pwauser"); await page.click("text=Claim");
  await page.waitForSelector("textarea"); await page.fill("textarea", "private post"); await page.click('button:has-text("Post")');
  await page.waitForSelector("text=private post");

  // 5. API responses are never cached
  const cached = await page.evaluate(async () => {
    const out = [];
    for (const k of await caches.keys()) for (const req of await (await caches.open(k)).keys()) out.push(new URL(req.url).pathname);
    return out;
  });
  assert.ok(cached.length > 3, "shell should be cached: " + cached);
  assert.ok(!cached.some((p) => /^\/(api|fed|\.well-known)\//.test(p)), "API/federation responses must not be cached: " + cached);
  console.log("ok  cached:", [...new Set(cached.map((p) => p.startsWith("/assets/") ? "/assets/*" : p))].join(", "));

  // 6. offline: the app shell still opens (any route), API calls fail, banner shows
  await ctx.setOffline(true);
  for (const path of ["/", "/account", "/find"]) {
    await page.goto(URL0 + path);
    await page.waitForSelector("text=@spam", { timeout: 8000 });
  }
  await page.waitForSelector("text=You're offline");
  const apiOffline = await page.evaluate(() => fetch("/api/node").then(() => "reachable", () => "failed"));
  assert.equal(apiOffline, "failed");
  console.log("ok  offline: shell opens on every route, API not served from cache, offline banner shown");
  await ctx.setOffline(false);

  // 7. mobile: install guidance on iPhone, safe-area layout on both platforms
  for (const [name, dev] of [["iPhone 13", devices["iPhone 13"]], ["Pixel 7", devices["Pixel 7"]]]) {
    const c = await browser.newContext({ ...dev });
    const p = await c.newPage();
    p.on("console", (m) => { if (/content security policy|refused to/i.test(m.text())) bad.push(name + ": " + m.text()); });
    await p.goto(URL0 + "/account");
    await p.waitForSelector("text=Welcome to spam");
    const ios = await p.locator("text=Add spam to your Home Screen").count();
    assert.equal(ios, name === "iPhone 13" ? 1 : 0, name + " install guidance");
    const overflow = await p.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
    assert.equal(overflow, false, name + " has horizontal scroll");
    await p.screenshot({ path: `/tmp/pwa-${name.replace(" ", "-")}.png` });
    await c.close();
  }
  console.log("ok  iPhone shows Add-to-Home-Screen steps (+ storage warning), Android doesn't; no horizontal overflow");
  assert.deepEqual(bad, [], "CSP violations: " + bad);
  console.log("\nPWA CHECKS PASSED");
  await browser.close();
})().catch((e) => { console.error("FAIL:", e.message); process.exit(1); });
