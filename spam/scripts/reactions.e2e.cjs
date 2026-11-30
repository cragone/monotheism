// Like/dislike UI check on phone emulation. Needs a node on :8080 serving the build.
//   node scripts/reactions.e2e.cjs     (needs Playwright's Chromium)
const { chromium, devices } = require("playwright");
const assert = require("node:assert/strict");
const BASE = process.env.BASE || "http://localhost:8080";

async function signUp(browser, device, name) {
  const ctx = await browser.newContext({ ...device });
  const p = await ctx.newPage();
  await p.goto(BASE + "/account"); await p.click("text=Create account");
  await p.goto(BASE + "/");
  await p.fill("input[placeholder=username]", name); await p.tap("text=Claim");
  await p.waitForSelector("textarea");
  return { ctx, p };
}
const btn = (p, kind) => p.locator(`article button[aria-label^="${kind}"], article button[aria-label^="Remove ${kind.toLowerCase()}"]`).first();

(async () => {
  const browser = await chromium.launch();
  for (const [label, device] of [["iPhone 13", devices["iPhone 13"]], ["Pixel 7", devices["Pixel 7"]]]) {
    const tag = label.replace(/\W/g, "").toLowerCase();
    const a = await signUp(browser, device, `a${tag}`);
    await a.p.fill("textarea", `post by ${label}`); await a.p.tap('button:has-text("Post")');
    await a.p.waitForSelector(`text=post by ${label}`);

    // 1. tap targets are at least 44x44 CSS px
    for (const sel of ['article button[aria-label^="Like"]', 'article button[aria-label^="Dislike"]', 'article a[aria-label^="Replies"]']) {
      const box = await a.p.locator(sel).first().boundingBox();
      assert.ok(box.width >= 44 && box.height >= 44, `${label}: ${sel} is ${box.width}x${box.height}, want >= 44x44`);
    }
    console.log(`ok  ${label}: like, dislike and reply buttons are >= 44x44px`);

    // 2. a second person likes; the first dislikes -> separate counts
    const b = await signUp(browser, device, `b${tag}`);
    await b.p.waitForSelector(`text=post by ${label}`);
    await btn(b.p, "Like").tap();
    await b.p.waitForSelector('button[aria-label^="Remove like, 1 like"]');
    await btn(a.p, "Dislike").tap();
    await a.p.waitForSelector('button[aria-label^="Remove dislike, 1 dislike"]');
    await a.p.reload(); await a.p.waitForSelector(`text=post by ${label}`);
    const lbl = async (p, k) => (await btn(p, k).getAttribute("aria-label"));
    assert.match(await lbl(a.p, "Like"), /^Like, 1 like$/, "a sees the like");
    assert.match(await lbl(a.p, "Dislike"), /^Remove dislike, 1 dislike$/, "a's dislike");
    console.log(`ok  ${label}: one like and one dislike shown separately (not combined), persisted after reload`);

    // 3. switching: the person who liked now dislikes -> counts move, never double count
    await btn(b.p, "Dislike").tap();
    await b.p.waitForSelector('button[aria-label^="Remove dislike, 2 dislikes"]');
    assert.match(await lbl(b.p, "Like"), /^Like, 0 likes$/);
    // pressing again removes it
    await btn(b.p, "Dislike").tap();
    await b.p.waitForSelector('button[aria-label^="Dislike, 1 dislike"]');
    console.log(`ok  ${label}: switching like -> dislike and undoing both work`);

    // 4. counts visible as numbers next to icons
    await btn(a.p, "Like").tap(); await a.p.waitForSelector('button[aria-label^="Remove like, 1 like"]');
    assert.match(await lbl(a.p, "Dislike"), /^Dislike, 0 dislikes$/, "liking replaces a's own dislike");
    const txt = await a.p.locator("article").first().innerText();
    assert.ok(/\b1\b/.test(txt), "count number is rendered");

    // 5. logged out: tapping goes to the account page instead of silently doing nothing
    const anon = await (await browser.newContext({ ...device })).newPage();
    await anon.goto(BASE + "/"); await anon.waitForSelector(`text=post by ${label}`);
    await btn(anon, "Like").tap(); await anon.waitForURL("**/account");
    console.log(`ok  ${label}: logged-out tap sends you to create an account`);
    await a.p.screenshot({ path: `/tmp/reactions-${tag}.png` });
  }
  console.log("\nREACTION UI CHECKS PASSED");
  await browser.close();
})().catch((e) => { console.error("FAIL:", e.message); process.exit(1); });
