// Phone and browser pass (docs/design/app/README.md, "Accessibility" and
// "Keeping later work on this design" point 3): open each app page in light
// and dark at 390 and 1280 px and check it. internal/web's
// TestPhonePassBrowser starts a test site and runs this file; see README.md.
//
// Input (environment): E2E_BASE, the test site's address (no sign-in); E2E_PAGES, a JSON list of {name, path, tabs},
// tabs true when the page has the repository tabs (the bottom tab bar on a
// phone). E2E_SHOTS, a folder, keeps a screenshot of each page there, to
// compare with the mockups in docs/design/app/mockups/. E2E_CHANNEL picks an installed browser (chrome) instead of
// Playwright's own Chromium.
//
// Each check that fails prints one line; the exit code is 1 when any did.

import * as playwright from "playwright";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const axeSource = readFileSync(require.resolve("axe-core/axe.min.js"), "utf8");

const base = process.env.E2E_BASE;
const pages = JSON.parse(process.env.E2E_PAGES || "[]");
if (!base || pages.length === 0) {
  console.error("E2E_BASE and E2E_PAGES are needed: run it through TestPhonePassBrowser (e2e/README.md).");
  process.exit(2);
}

const widths = [390, 1280];
const schemes = ["light", "dark"];
const phone = 390;
const target = 44; // px, docs/design/app "Accessibility"
const focusStops = 12; // Tab presses checked on each page

// Helpers the page-side functions below use; added to every page before it loads.
// (Playwright's evaluate can't close over Node functions.)
const pageHelpers = `
  window.visible = (el) => {
    const r = el.getBoundingClientRect();
    if (!r.width || !r.height) return false;
    for (let e = el; e; e = e.parentElement) {
      const cs = getComputedStyle(e);
      if (cs.visibility === "hidden" || cs.display === "none") return false;
    }
    return true;
  };
  window.inScroller = (el) => {
    for (let e = el.parentElement; e && e !== document.body; e = e.parentElement) {
      const ox = getComputedStyle(e).overflowX;
      if (ox === "auto" || ox === "scroll" || ox === "hidden" || ox === "clip") return true;
    }
    return false;
  };
  window.inSentence = (el) => {
    if (el.tagName !== "A" || getComputedStyle(el).display !== "inline") return false;
    const parent = el.parentElement;
    if (!parent) return false;
    for (const n of parent.childNodes) {
      if (n !== el && n.nodeType === Node.TEXT_NODE && n.textContent.trim()) return true;
    }
    return false;
  };
  window.describe = (el) => {
    let s = el.tagName.toLowerCase();
    if (el.id) s += "#" + el.id;
    else if (el.classList.length) s += "." + [...el.classList].join(".");
    const t = (el.getAttribute("aria-label") || el.textContent || el.value || "").trim().replace(/\\s+/g, " ").slice(0, 40);
    s = t ? s + ' "' + t + '"' : s;
    const up = el.parentElement;
    if (up) s += " in " + up.tagName.toLowerCase() + (up.classList.length ? "." + [...up.classList].join(".") : "");
    return s;
  };
`;

const failures = [];
const fail = (where, what) => failures.push(`${where}: ${what}`);

const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
try {
  for (const width of widths) {
    for (const scheme of schemes) {
      const context = await browser.newContext({
        viewport: { width, height: width === phone ? 844 : 900 },
        colorScheme: scheme,
        reducedMotion: "reduce",
        bypassCSP: true, // to add the accessibility scanner to the page
        hasTouch: width === phone,
        isMobile: width === phone,
      });
      await context.addInitScript(pageHelpers);
      const page = await context.newPage();
      for (const p of pages) {
        await checkPage(page, p, width, scheme);
      }
      await context.close();
    }
  }
} finally {
  await browser.close();
}

for (const f of failures) console.log(f);
console.log(`${failures.length} problem(s) on ${pages.length} pages × ${widths.length} widths × ${schemes.length} themes`);
process.exit(failures.length ? 1 : 0);

async function checkPage(page, p, width, scheme) {
  const where = `${p.name} (${p.path}) ${width}px ${scheme}`;
  const res = await page.goto(base + p.path, { waitUntil: "load" });
  if (!res || res.status() !== 200) {
    fail(where, `answered ${res ? res.status() : "nothing"}, want 200`);
    return;
  }
  // Let htmx's first loads settle; the checks read the page as a person sees it.
  await page.waitForLoadState("networkidle", { timeout: 5000 }).catch(() => {});
  if (process.env.E2E_SHOTS) {
    const file = `${p.name.toLowerCase().replace(/[^a-z0-9]+/g, "-")}-${width}-${scheme}.png`;
    await page.screenshot({ path: `${process.env.E2E_SHOTS}/${file}`, fullPage: true });
  }

  // No sideways scroll: wide boards scroll inside their own box.
  const wide = await page.evaluate(() => {
    const doc = document.documentElement;
    if (doc.scrollWidth <= doc.clientWidth + 1) return null;
    const out = [];
    for (const el of document.body.querySelectorAll("*")) {
      const r = el.getBoundingClientRect();
      if (r.width && r.right > doc.clientWidth + 1 && !inScroller(el)) {
        out.push(describe(el) + ` (right edge ${Math.round(r.right)})`);
        if (out.length >= 3) break;
      }
    }
    return { scroll: doc.scrollWidth, width: doc.clientWidth, culprits: out };
  });
  if (wide) fail(where, `scrolls sideways: ${wide.scroll}px wide in ${wide.width}px; ${wide.culprits.join("; ")}`);

  // No text runs out of its box: a line that can't wrap ends up under the
  // button or card beside it.
  const spills = await page.evaluate(() => {
    const out = [];
    for (const el of document.querySelectorAll("main p, main h1, main h2, main h3, main strong, main span, main a, main button, main summary")) {
      if (!visible(el) || inScroller(el) || el.closest("svg, .sr-only")) continue;
      const box = el.parentElement.closest("section, details, li, p, div, a");
      if (!box) continue;
      const r = el.getBoundingClientRect(), b = box.getBoundingClientRect();
      const over = Math.max(r.right - b.right, el.scrollWidth - el.clientWidth > 1 && el.clientWidth ? el.scrollWidth - el.clientWidth : 0);
      if (over > 2 && getComputedStyle(el).position !== "absolute") {
        out.push(`${describe(el)} by ${Math.round(over)}px`);
        if (out.length >= 5) break;
      }
    }
    return out;
  });
  for (const s of spills) fail(where, `text runs out of its box: ${s}`);

  if (width === phone) {
    // 44 px targets on phones: buttons, fields, folds and links that stand on
    // their own (a link inside a sentence is exempt, as in WCAG 2.5.8).
    const small = await page.evaluate((min) => {
      const out = [];
      const sel = "a[href], button, summary, select, textarea, input:not([type=hidden]), [role=button], [role=tab], [role=menuitem]";
      for (const el of document.querySelectorAll(sel)) {
        if (!visible(el) || inSentence(el)) continue;
        let box = el;
        if (el.matches("input[type=checkbox], input[type=radio]")) box = el.closest("label") || el;
        const r = box.getBoundingClientRect();
        if (r.height < min - 0.5 || r.width < min - 0.5) {
          out.push(`${describe(el)} is ${Math.round(r.width)}×${Math.round(r.height)}`);
        }
      }
      return out;
    }, target);
    for (const s of small) fail(where, `target under ${target}px: ${s}`);

    if (p.tabs) {
      const bar = await page.evaluate(() => {
        const nav = document.querySelector('nav[aria-label="Repository"]');
        if (!nav || !visible(nav)) return "no repository tabs";
        const r = nav.getBoundingClientRect();
        if (getComputedStyle(nav).position !== "fixed" || Math.abs(r.bottom - window.innerHeight) > 1) return "the repository tabs are not a bar at the bottom";
        return null;
      });
      if (bar) fail(where, bar);
    }
  }

  // Focus visible: each of the first Tab stops shows an outline or a ring.
  await page.evaluate(() => { document.activeElement && document.activeElement.blur(); window.scrollTo(0, 0); });
  for (let i = 0; i < focusStops; i++) {
    await page.keyboard.press("Tab");
    const f = await page.evaluate(() => {
      const el = document.activeElement;
      if (!el || el === document.body) return { done: true };
      const cs = getComputedStyle(el);
      const ring = (cs.outlineStyle !== "none" && parseFloat(cs.outlineWidth) > 0) || (cs.boxShadow && cs.boxShadow !== "none");
      return { ring, what: describe(el) };
    });
    if (f.done) break;
    if (!f.ring) fail(where, `no visible focus on ${f.what}`);
  }

  // Accessibility scan: no serious or critical findings (WCAG 2.2 A and AA).
  await page.addScriptTag({ content: axeSource });
  const found = await page.evaluate(async () => {
    const r = await window.axe.run(document, { runOnly: { type: "tag", values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"] } });
    return r.violations
      .filter((v) => v.impact === "serious" || v.impact === "critical")
      .map((v) => `${v.id} (${v.impact}): ${v.nodes.slice(0, 3).map((n) => n.target.join(" ") + (n.any[0] ? " — " + n.any[0].message : "")).join("; ")}${v.nodes.length > 3 ? ` and ${v.nodes.length - 3} more` : ""}`);
  });
  for (const v of found) fail(where, `accessibility: ${v}`);
}
