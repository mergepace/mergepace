// Opens pages whose parts answer slowly, at a phone's width and a desktop's,
// and checks that from the first paint on no button or link on screen moves
// by more than 8 px while the answers come in (#841). internal/web's
// TestSlowAnswersStayPutBrowser starts the site and runs this; see README.md.
//
// Input (environment): E2E_BASE, the site's address; E2E_PAGES, a JSON list
// of paths (default Setup and Merging of acme/app); E2E_DELAY, how long each
// page part answers late, in ms (2500); E2E_RELEASE, an address to ask once
// the first paint is in, for a site whose code host is held until then;
// E2E_WIDTH, one width instead of both (390 and 1280); E2E_COOKIE, E2E_BROWSER and E2E_CHANNEL as in README.md.
import * as playwright from "playwright";

const base = process.env.E2E_BASE;
const pages = JSON.parse(process.env.E2E_PAGES || '["/settings?repo=acme/app&open=setup","/r/acme/app/merging"]');
const release = process.env.E2E_RELEASE;
const delay = Number(process.env.E2E_DELAY || 2500);
const most = 8; // px
const failures = new Set();
let looked = 0;

const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
for (const width of process.env.E2E_WIDTH ? [Number(process.env.E2E_WIDTH)] : [390, 1280]) {
  const context = await browser.newContext({ viewport: { width, height: 1600 }, hasTouch: width < 600, isMobile: width < 600 });
  if (process.env.E2E_COOKIE) {
    await context.addCookies(process.env.E2E_COOKIE.split("; ").map((c) => {
      const i = c.indexOf("=");
      return { name: c.slice(0, i), value: c.slice(i + 1), url: base };
    }));
  }
  // Every part the page asks for after its first paint answers late.
  await context.route("**/*", async (route) => {
    const r = route.request();
    if (r.isNavigationRequest() || r.resourceType() !== "fetch" && r.resourceType() !== "xhr") return route.continue();
    await new Promise((done) => setTimeout(done, delay));
    return route.continue().catch(() => {});
  });
  for (const path of pages) {
    const page = await context.newPage();
    await page.addInitScript(() => {
      // Each button and link on screen, named by its words and its place
      // among those with the same words, with where it stands on the page.
      window.where = () => {
        const n = {}, out = {};
        for (const el of document.querySelectorAll("main a[href], main button, main summary, header a, header button")) {
          if (el.closest(".sr-only") || !el.checkVisibility({ visibilityProperty: true })) continue;
          const r = el.getBoundingClientRect();
          if (r.width < 2 || r.height < 2) continue;
          const words = (el.getAttribute("aria-label") || el.innerText || "").trim().replace(/\s+/g, " ").slice(0, 50);
          n[words] = (n[words] || 0) + 1;
          out[words + "#" + n[words]] = [Math.round(r.left + scrollX), Math.round(r.top + scrollY), r.top < innerHeight];
        }
        return out;
      };
    });
    // The first paint has its styles; what the page asks for afterwards is late.
    await page.goto(base + path, { waitUntil: "load" });
    if (release) await fetch(release);
    const first = {};
    const worst = {};
    const end = Date.now() + delay + 5000;
    while (Date.now() < end) {
      const now = await page.evaluate(() => where()).catch(() => null);
      if (now) {
        looked++;
        for (const [key, [x, y, onScreen]] of Object.entries(now)) {
          if (!first[key]) { first[key] = [x, y]; continue; }
          // What was there at the first paint, and still is, stays put. A
          // part that comes in below what is on screen is no move.
          const d = Math.max(Math.abs(x - first[key][0]), Math.abs(y - first[key][1]));
          if (onScreen && d > most && d > (worst[key] || 0)) worst[key] = d;
        }
      }
      await page.waitForTimeout(100);
    }
    for (const [key, d] of Object.entries(worst)) {
      failures.add(`${path} at ${width} px: “${key.replace(/#\d+$/, "")}” moved ${d} px while the page loaded`);
    }
    await page.close();
  }
  await context.close();
}
await browser.close();
for (const f of failures) console.log(f);
console.log(`${looked} looks, ${failures.size} problems.`);
process.exit(failures.size ? 1 : 0);
