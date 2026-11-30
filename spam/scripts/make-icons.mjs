// Regenerates the PWA icons from public/favicon.svg (needs Playwright's Chromium).
//   node scripts/make-icons.mjs
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
const { chromium } = createRequire(import.meta.url)("playwright");

const svg = readFileSync(new URL("../public/favicon.svg", import.meta.url), "utf8");
const art = svg.replace(/^[\s\S]*?<svg[^>]*>/, "").replace(/<\/svg>\s*$/, "").replace(/<rect width="64" height="64"[^>]*\/>/, "");
// the mascot isn't centred in its 64x64 box; its visual centre is ~(25.5, 33)
const full = (scale) => `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" fill="#111"/>` +
  `<g transform="translate(32 32) scale(${scale}) translate(-25.5 -33)">${art}</g></svg>`;

const jobs = [
  // "any" icons keep the rounded tile from the favicon
  { file: "icon-192.png", size: 192, svg },
  { file: "icon-512.png", size: 512, svg },
  // maskable: full-bleed background, art inside the 80% safe zone so Android can crop to any shape
  { file: "maskable-512.png", size: 512, svg: full(0.88) },
  // iOS masks the corners itself and wants an opaque square
  { file: "apple-touch-icon.png", size: 180, svg: full(1.1) },
];

const browser = await chromium.launch();
for (const j of jobs) {
  const page = await browser.newPage({ viewport: { width: j.size, height: j.size }, deviceScaleFactor: 1 });
  await page.setContent(`<style>html,body{margin:0;background:transparent}svg{display:block;width:${j.size}px;height:${j.size}px}</style>${j.svg}`);
  await page.screenshot({ path: new URL(`../public/icons/${j.file}`, import.meta.url).pathname, omitBackground: true });
  await page.close();
  console.log("wrote", j.file);
}
await browser.close();
