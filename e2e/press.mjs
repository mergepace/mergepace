// Presses every button, fold and choice on the pages it is given, at phone
// width, as a person would, and checks that each press changes something the
// person can see where they are, that nothing breaks behind it, and that a
// refresh right after leaves it as it is. internal/web's
// TestPressEverythingBrowser starts the sites and runs this; see README.md.
//
// Input (environment): E2E_BASE, the site's address; E2E_COOKIE, the
// person's cookies ("" for nobody); E2E_PAGES, a JSON list of paths;
// E2E_WIDTH (390); E2E_BROWSER and E2E_CHANNEL as in README.md.
import * as playwright from "playwright";

const base = process.env.E2E_BASE;
const pages = JSON.parse(process.env.E2E_PAGES || "[]");
const width = Number(process.env.E2E_WIDTH || 390);
// Presses that end the visit, so nothing after them could be checked.
const last = /^(sign out|delete my account|log out)/i;
const failures = new Set();
let pressed = 0;

const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
const context = await browser.newContext({ viewport: { width, height: 844 }, hasTouch: width < 600, isMobile: width < 600 });
if (process.env.E2E_COOKIE) {
  await context.addCookies(process.env.E2E_COOKIE.split("; ").map((c) => {
    const i = c.indexOf("=");
    return { name: c.slice(0, i), value: c.slice(i + 1), url: base };
  }));
}
await context.addInitScript(() => {
  // The controls a person can press, each named by its words and its place
  // among those with the same words.
  window.controls = () => {
    const n = {}, out = [];
    for (const el of document.querySelectorAll("main button, main summary, main input[type=radio], main input[type=checkbox], main select, #said button, header button")) {
      const r = el.getBoundingClientRect();
      const shown = !el.closest(".sr-only") && el.checkVisibility({ visibilityProperty: true }) && r.width > 2 && r.height > 2;
      const label = el.labels && el.labels[0] ? el.labels[0].innerText : "";
      const words = (el.getAttribute("aria-label") || el.innerText || label || el.name || "").trim().replace(/\s+/g, " ").slice(0, 60);
      const form = el.form || el.closest("form");
      const to = form ? new URL(form.getAttribute("action") || "", location.href).pathname : "";
      const key = el.tagName + "|" + to + "|" + words.replace(/\d+/g, "#");
      n[key] = (n[key] || 0) + 1;
      out.push({ key, words, el, off: !shown || el.matches(":disabled") || el.getAttribute("aria-disabled") === "true" || (el.type === "radio" && el.checked), first: n[key] === 1 });
    }
    return out;
  };
  // What the person sees now: the words on screen, and the state of what
  // can be pressed.
  window.seen = () => {
    const out = [location.href];
    const on = (r) => r.width > 0 && r.height > 0 && r.bottom > 0 && r.top < innerHeight && r.right > 0 && r.left < innerWidth;
    const walk = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    while (walk.nextNode()) {
      const t = walk.currentNode;
      if (!t.data.trim() || !t.parentElement.checkVisibility({ visibilityProperty: true }) || t.parentElement.closest("script, style, .sr-only")) continue;
      range.selectNodeContents(t);
      if (on(range.getBoundingClientRect())) out.push(t.data.trim());
    }
    for (const el of document.querySelectorAll("input, select, textarea, details, [aria-expanded], [aria-busy]")) {
      if (on(el.getBoundingClientRect())) out.push(["field", el.value, el.checked, el.open, el.getAttribute("aria-expanded"), el.getAttribute("aria-busy"), el === document.activeElement && el.matches("input:not([type=radio], [type=checkbox]), textarea"), el.validity ? el.validity.valid || document.activeElement !== el : ""].join());
    }
    return out.join("\n");
  };
});

const page = await context.newPage();
page.on("dialog", (d) => d.dismiss());
let where = "";
page.on("pageerror", (e) => /due to access control checks/.test(e.message) && e.message.includes(new URL(base).host + "/") && !e.message.includes("redirect_uri") ? 0 : failures.add(`${where}: script error: ${e.message.slice(0, 160)}`));
// A request the browser itself refuses: the press goes nowhere.
page.on("console", (m) => {
  if (m.type() === "error" && /Content Security Policy|blocked by CORS/i.test(m.text())) failures.add(`${where}: blocked by the browser: ${m.text().slice(0, 200)}`);
});
page.on("response", (r) => {
  const p = new URL(r.url());
  if (p.origin !== new URL(base).origin) return;
  if (r.request().isNavigationRequest() && pages.includes(p.pathname)) return; // a page this site doesn't have
  if (r.status() === 404 || r.status() === 405 || (r.status() >= 500 && r.status() !== 503)) failures.add(`${where}: ${r.request().method()} ${p.pathname} answered ${r.status()}`);
});

const open = async (path) => {
  await page.goto(base + path, { waitUntil: "load" });
  // A page still being read shows its frame first.
  await page.waitForFunction(() => !document.querySelector("[data-page-soon]"), null, { timeout: 60000 });
  await page.waitForTimeout(350);
  // Folds, and the folds in them once their content is there.
  for (let i = 0; i < 3; i++) {
    const n = await page.evaluate(() => {
      const shut = [...document.querySelectorAll("main details:not([open])")].filter((d) => !d.matches(".ask-first, .mp-card-menu, .add-cond"));
      shut.forEach((d) => { d.open = true; });
      return shut.length;
    });
    if (!n) break;
    await page.waitForTimeout(250);
  }
};

const plain = (l) => l.trim().replace(/\s+/g, " ").replace(/\d+/g, "#");
const done = new Set();
for (const path of pages) {
  where = path;
  await open(path);
  const list = await page.evaluate(() => controls().filter((c) => c.first && !c.off).map(({ key, words }) => ({ key, words })));
  for (const c of list) {
    if (done.has(c.key) || last.test(c.words)) continue;
    done.add(c.key);
    where = `${path} › ${c.key.split("|").slice(1).join(" ")}`;
    try {
      await open(path);
      const h = await page.evaluateHandle((k) => controls().find((x) => x.key === k && !x.off)?.el, c.key);
      const el = h.asElement();
      if (!el) continue; // an earlier press took it away
      await el.evaluate((e) => {
        for (let d = e.parentElement?.closest("details"); d; d = d.parentElement?.closest("details")) d.open = true;
        e.scrollIntoView({ block: "center" });
      });
      await page.waitForTimeout(80);
      const before = await page.evaluate(() => seen());
      if ((await el.evaluate((e) => e.tagName)) === "SELECT") {
        const v = await el.evaluate((e) => [...e.options].find((o) => !o.selected && !o.disabled)?.value);
        if (v === undefined) continue;
        await el.selectOption(v);
      } else {
        // A choice drawn as a card is pressed on its words, as a person does.
        const own = await el.evaluateHandle((e) => (e.matches("input[type=radio], input[type=checkbox]") && e.closest("label")) || e);
        await own.asElement().click({ timeout: 3000, noWaitAfter: true });
      }
      pressed++;
      let after = before;
      for (let i = 0; i < 30 && after === before; i++) {
        await page.waitForTimeout(100);
        after = await page.evaluate(() => seen()).catch(() => "a new page");
      }
      if (after === before) failures.add(`${where}: nothing on screen changes`);
      await page.waitForTimeout(250);
      // What it said is still there once the page's parts have asked again.
      const was = new Set(before.split("\n").map(plain));
      const fresh = (await page.evaluate(() => seen()).catch(() => "")).split("\n").map(plain).filter((l) => l.length > 12 && l.includes(" ") && !was.has(l) && !l.startsWith("field,") && !/Reading|Checking|Loading|Getting/i.test(l));
      const asked = await page.evaluate(() => {
        const parts = document.querySelectorAll("[hx-trigger*='mp:changed']");
        parts.forEach((p) => htmx.trigger(p, "mp:changed"));
        return parts.length;
      }).catch(() => 0);
      if (asked && fresh.length) {
        await page.waitForTimeout(900);
        const now = new Set((await page.evaluate(() => document.body.innerText)).split("\n").map(plain));
        const gone = fresh.filter((l) => ![...now].some((n) => n.includes(l)));
        if (gone.length === fresh.length) failures.add(`${where}: a refresh took away “${gone[0].slice(0, 100)}”`);
      }
    } catch (e) {
      const lines = String(e.message).replace(/\x1b\[\d+m/g, "").split("\n").map((l) => l.trim()).filter(Boolean);
      const why = lines.reverse().find((l) => /intercepts|not visible|not stable|not enabled|outside of the viewport|detached|waiting for/.test(l)) || "";
      failures.add(`${where}: ${lines[lines.length - 1].slice(0, 120)} ${why.slice(0, 200)}`);
    }
  }
}
await browser.close();
for (const f of failures) console.log(f);
console.log(`${pressed} pressed, ${failures.size} problems.`);
process.exit(failures.size ? 1 : 0);
