// Phone and browser pass (docs/design/app/README.md, "Accessibility" and
// "Keeping later work on this design" point 3): open each app page in light
// and dark at 390 and 1280 px, and in light at 1360 px, and check it. internal/web's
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

// E2E_COOKIE, the person's cookies, for the sites that need a sign-in.
const cookies = (process.env.E2E_COOKIE || "").split("; ").filter(Boolean).map((c) => {
  const i = c.indexOf("=");
  return { name: c.slice(0, i), value: c.slice(i + 1), url: base };
});
// A small laptop (1360) sits under the app bar's own breakpoint, 1399 px. One
// theme is enough there: only the layout differs from 1280.
const passes = [
  { width: 390, scheme: "light" }, { width: 390, scheme: "dark" },
  { width: 1280, scheme: "light" }, { width: 1280, scheme: "dark" },
  { width: 1360, scheme: "light" },
  // The app bar alone (#1827): every page fits these widths, from the smallest phone to a half window.
  ...[320, 360, 600, 768, 1024, 1099].map((width) => ({ width, scheme: "light", widthOnly: true })),
];
const phone = 390;
const target = 44; // px, docs/design/app "Accessibility"
const focusStops = 12; // Tab presses checked on each page

// Helpers the page-side functions below use; added to every page before it loads.
// (Playwright's evaluate can't close over Node functions.)
const pageHelpers = `
  window.visible = (el) => {
    if (!el.checkVisibility()) return false; // in a closed fold
    const r = el.getBoundingClientRect();
    if (!r.width || !r.height) return false;
    for (let e = el; e; e = e.parentElement) {
      const cs = getComputedStyle(e);
      if (cs.visibility === "hidden" || cs.display === "none") return false;
    }
    return true;
  };
  window.inScroller = (el) => {
    for (let e = el.parentElement; e && e !== document.body && !e.matches(".mp-panel-box"); e = e.parentElement) {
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
  for (const { width, scheme, widthOnly } of passes) {
    const context = await browser.newContext({
      viewport: { width, height: width === phone ? 844 : 900 },
      colorScheme: scheme,
      reducedMotion: "reduce",
      bypassCSP: true, // to add the accessibility scanner to the page
      hasTouch: width === phone,
      isMobile: width === phone,
    });
    if (cookies.length) await context.addCookies(cookies);
    await context.addInitScript(pageHelpers);
    const page = await context.newPage();
    for (const p of pages) {
      if (widthOnly) await checkWidth(page, p, width);
      else await checkPage(page, p, width, scheme);
    }
    await context.close();
  }
} finally {
  await browser.close();
}

for (const f of failures) console.log(f);
console.log(`${failures.length} problem(s) on ${pages.length} pages in ${passes.length} passes (width and theme)`);
process.exit(failures.length ? 1 : 0);

// checkWidth only opens the page and checks that nothing is wider than the window.
async function checkWidth(page, p, width) {
  const where = `${p.name} (${p.path}) ${width}px`;
  const res = await page.goto(base + p.path, { waitUntil: "load" });
  if (!res || res.status() !== 200) return fail(where, `answered ${res ? res.status() : "nothing"}, want 200`);
  await page.waitForLoadState("networkidle", { timeout: 5000 }).catch(() => {});
  await look(page, where, width);
}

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

  await look(page, where, width);

  if (width === phone && p.tabs) {
    const bar = await page.evaluate(() => {
      const nav = document.querySelector('nav:is([aria-label="Repository"], [aria-label="Workspace"])');
      if (!nav || !visible(nav)) return "no tabs";
      const r = nav.getBoundingClientRect();
      if (getComputedStyle(nav).position !== "fixed" || Math.abs(r.bottom - window.innerHeight) > 1) return "the tabs are not a bar at the bottom";
      return null;
    });
    if (bar) fail(where, bar);
  }

  // Each width once and each theme once: every row in all four takes minutes.
  if ((width === phone) === (scheme === "light")) await rowsByKeyboard(page, p, width, scheme);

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
}

// look checks what is on screen: the page, or the panel over it.
async function look(page, where, width) {
  // No sideways scroll: wide boards scroll inside their own box.
  const wide = await page.evaluate(() => {
    const doc = document.querySelector("#panel:not([hidden]) .mp-panel-box") || document.documentElement;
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

  // The header (#1621): the workspace's name stays on one line, the
  // repository's name shows in full up to 20 characters, and Find shows its
  // word or only its icon, never a cut letter. A merge's age on Today stays on one line.
  const header = await page.evaluate(() => {
    const out = [];
    // Lines of text, counted from the text's own boxes: a box's height also holds its padding and minimum height.
    const lines = (el) => {
      const tops = new Set(), w = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
      for (let n = w.nextNode(); n; n = w.nextNode()) {
        if (!n.textContent.trim() || n.parentElement.closest(".sr-only")) continue;
        const r = document.createRange(); r.selectNodeContents(n);
        for (const b of r.getClientRects()) if (b.width > 0) tops.add(Math.round(b.top / 4));
      }
      return tops.size;
    };
    for (const a of document.querySelectorAll(".top .crumbs a")) if (visible(a) && lines(a) > 1) out.push(`the workspace's name ${JSON.stringify(a.textContent)} breaks over ${lines(a)} lines`);
    const name = document.querySelector(".top .repo-name");
    if (name && visible(name) && name.textContent.trim().length <= 20 && name.scrollWidth > name.clientWidth + 1) out.push(`the repository's name ${JSON.stringify(name.textContent.trim())} is cut`);
    const words = document.querySelector(".top .find-words");
    if (words && visible(words) && words.scrollWidth > words.clientWidth + 1) out.push("Find is cut: it should show its word or only its icon");
    for (const age of document.querySelectorAll(".mp-main li > span")) if (visible(age) && lines(age) > 1) out.push(`a merge's age ${JSON.stringify(age.textContent.trim())} breaks over ${lines(age)} lines`);
    return out;
  });
  for (const h of header) fail(where, h);

  // No text runs out of its box: a line that can't wrap ends up under the
  // button or card beside it.
  const spills = await page.evaluate(() => {
    const out = [];
    for (const el of document.querySelectorAll(":is(main, #panel) :is(p, h1, h2, h3, strong, span, a, button, summary)")) {
      if (!visible(el) || inScroller(el) || el.closest("svg, .sr-only")) continue;
      let box = el.parentElement.closest("section, details, li, p, div, a");
      // A display: contents parent has no box of its own (Team's hours): the next one up holds the text.
      while (box && getComputedStyle(box).display === "contents") box = box.parentElement;
      if (!box) continue;
      const r = el.getBoundingClientRect(), b = box.getBoundingClientRect();
      const over = Math.max(r.right - b.right, el.scrollWidth - el.clientWidth > 1 && el.clientWidth && !el.querySelector(".sr-only") ? el.scrollWidth - el.clientWidth : 0);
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
        if (!visible(el) || inSentence(el) || el.matches(".sr-only")) continue;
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
  }

  // The app bar with long names and a full pill: the test site's short ones
  // always fit, a real workspace's don't.
  await page.evaluate(() => {
    const say = (sel, words) => document.querySelectorAll(sel).forEach((el) => { el.textContent = words; });
    say(".appbar .crumbs a", "long-workspace-name-with-forty-letters-ab");
    say(".appbar .repo-name", "long-repository-name-with-forty-letters-a");
    document.querySelector(".appbar .repo-button")?.setAttribute("aria-label", "long-repository-name-with-forty-letters-a. Change repository");
    const pill = document.querySelector(".appbar .needs-pill");
    if (pill) { pill.hidden = false; pill.textContent = "14 need you"; const said = pill.getAttribute("aria-label"); if (said) pill.setAttribute("aria-label", said.replace(/^\d+ needs?/, "14 need")); }
  });

  // No words on top of other words: two labels side by side that don't fit
  // draw over each other without widening the page or their own box.
  const covered = await page.evaluate(() => {
    const lines = [], out = [];
    // The app bar's words count too: its workspace link once lay under the picker.
    const words = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    while (words.nextNode()) {
      const t = words.currentNode, el = t.parentElement;
      if (!el.closest(document.querySelector("#panel:not([hidden])") ? "#panel" : "main, .appbar")) continue; // a panel lies over its page
      if (!t.data.trim() || !visible(el) || el.closest("svg, script, style, .sr-only, .skip, select, textarea, dialog")) continue;
      let fixed = false;
      for (let e = el; e && !e.matches(".mp-panel-box"); e = e.parentElement) if (["fixed", "sticky", "absolute"].includes(getComputedStyle(e).position)) fixed = true;
      if (fixed) continue;
      range.selectNodeContents(t);
      // Words a box cuts off aren't drawn: a title kept to two lines hides the rest.
      const cuts = [];
      for (let e = el; e && e !== document.body; e = e.parentElement) if (getComputedStyle(e).overflowY !== "visible") {
        const b = e.getBoundingClientRect(), left = b.left + e.clientLeft, top = b.top + e.clientTop; // cut inside its border
        cuts.push({ left, top, right: left + e.clientWidth, bottom: top + e.clientHeight });
      }
      for (const full of range.getClientRects()) {
        const r = cuts.reduce((q, c) => {
          const left = Math.max(q.left, c.left), right = Math.min(q.right, c.right), top = Math.max(q.top, c.top), bottom = Math.min(q.bottom, c.bottom);
          return { left, right, top, bottom, width: right - left, height: bottom - top };
        }, full);
        if (r.width > 2 && r.height > 2) lines.push({ r, t, el });
      }
    }
    lines.sort((a, b) => a.r.top - b.r.top);
    for (let i = 0; i < lines.length && out.length < 5; i++) {
      for (let j = i + 1; j < lines.length && lines[j].r.top < lines[i].r.bottom; j++) {
        const a = lines[i], b = lines[j];
        if (a.t === b.t) continue;
        const x = Math.min(a.r.right, b.r.right) - Math.max(a.r.left, b.r.left);
        const y = Math.min(a.r.bottom, b.r.bottom) - Math.max(a.r.top, b.r.top);
        if (x > 2 && y > Math.min(a.r.height, b.r.height) / 2) {
          out.push(`${describe(a.el)} and ${describe(b.el)} by ${Math.round(x)}px`);
          break;
        }
      }
    }
    return out;
  });
  if (covered.length) fail(where, `words on top of each other: ${covered.join("; ")}`);

  // A card's words keep clear of its edge: a card is a box with a border all
  // around it, so words against the border mean its padding was lost.
  const tight = await page.evaluate(() => {
    const out = [];
    for (const el of document.querySelectorAll("main label, main section, main article, main details, main li, main a, main div")) {
      const cs = getComputedStyle(el);
      if (!visible(el) || !["Top", "Right", "Bottom", "Left"].every((s) => parseFloat(cs[`border${s}Width`]) > 0) || !el.textContent.trim()) continue;
      const b = el.getBoundingClientRect();
      for (const c of el.children) {
        const r = c.getBoundingClientRect();
        if (!r.width || !visible(c) || !c.matches("input, span, strong, p, h1, h2, h3") || getComputedStyle(c).position === "absolute") continue;
        if (r.left - b.left < 6) {
          out.push(`${describe(c)} is ${Math.round(r.left - b.left)}px from the edge`);
          break;
        }
      }
      if (out.length >= 5) break;
    }
    return out;
  });
  if (tight.length) fail(where, `a card lost its padding: ${tight.join("; ")}`);

  // Accessibility scan: no serious or critical findings (WCAG 2.2 A and AA).
  if (!(await page.evaluate(() => !!window.axe))) await page.addScriptTag({ content: axeSource });
  const found = await page.evaluate(async () => {
    const r = await window.axe.run(document, { runOnly: { type: "tag", values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"] } });
    return r.violations
      .filter((v) => v.impact === "serious" || v.impact === "critical")
      .map((v) => `${v.id} (${v.impact}): ${v.nodes.slice(0, 3).map((n) => n.target.join(" ") + (n.any[0] ? " — " + n.any[0].message : "")).join("; ")}${v.nodes.length > 3 ? ` and ${v.nodes.length - 3} more` : ""}`);
  });
  for (const v of found) fail(where, `accessibility: ${v}`);
}

// rowsByKeyboard opens each row of the page with Enter alone and looks at its
// panel: the keyboard goes in, Tab stays in, Escape closes it onto the row.
async function rowsByKeyboard(page, p, width, scheme) {
  if (await page.evaluate(() => !!document.querySelector("#panel:not([hidden])"))) return; // it opened with a panel, whose rows are behind it
  const ids = await page.evaluate(() => [...document.querySelectorAll("main a.mp-feature[id][hx-get]")].filter(visible).map((el) => el.id));
  const before = page.url();
  for (const id of ids) {
    const where = `${p.name} › ${id} ${width}px ${scheme}`;
    const row = page.locator(`[id="${id}"]`);
    await row.focus();
    await page.keyboard.press("Enter");
    if (!(await page.waitForSelector("#panel:not([hidden])", { timeout: 15000 }).catch(() => null))) {
      fail(where, "Enter doesn't open its panel");
      continue;
    }
    await page.waitForLoadState("networkidle", { timeout: 5000 }).catch(() => {});
    const inside = () => page.evaluate(() => document.getElementById("panel").contains(document.activeElement));
    if (!(await inside())) fail(where, "the keyboard doesn't go into the panel");
    await look(page, where, width);
    for (const key of ["Tab", "Tab", "Shift+Tab", "Shift+Tab", "Shift+Tab"]) {
      await page.keyboard.press(key);
      if (!(await inside())) fail(where, `${key} leaves the panel`);
    }
    await page.keyboard.press("Escape");
    await page.waitForTimeout(50);
    const left = await page.evaluate((want) => (document.querySelector("#panel:not([hidden])") ? "it is still open" : document.activeElement?.id !== want ? "the keyboard isn't back on the row" : ""), id);
    if (left) fail(where, `after Escape ${left}`);
    if (page.url() !== before) fail(where, `after Escape the address is ${page.url()}`);
    if (left.includes("open")) await page.goto(before, { waitUntil: "load" });
  }
}
