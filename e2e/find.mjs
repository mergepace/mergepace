// Find, the box in the app bar (internal/web's TestFindBrowser starts
// the site and runs this; see README.md).
//
// Input (environment): E2E_BASE and E2E_COOKIE, a site with two repositories,
// tasks, a pull request and people, and the signed-in person's cookies;
// E2E_CHANNEL and E2E_SHOTS as in phone.mjs.
import * as playwright from "playwright";
import { createRequire } from "node:module";
import { readFileSync } from "node:fs";

const axeSource = readFileSync(createRequire(import.meta.url).resolve("axe-core/axe.min.js"), "utf8");

const failures = [];
const base = process.env.E2E_BASE;
const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
const cookies = process.env.E2E_COOKIE.split("; ").map((c) => ({ name: c.slice(0, c.indexOf("=")), value: c.slice(c.indexOf("=") + 1), url: base }));
for (const colorScheme of ["light", "dark"]) for (const width of [390, 1280]) {
  const check = (ok, what) => { if (!ok) failures.push(`${width} px, ${colorScheme}: ${what}`); };
  const context = await browser.newContext({ viewport: { width, height: 800 }, hasTouch: width === 390, colorScheme, bypassCSP: true });
  await context.addCookies(cookies);
  const page = await context.newPage();
  page.on("pageerror", (e) => check(false, "script error: " + e.message));
  const shot = async (name) => { if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/find-${name}-${colorScheme}-${width}.png` }); };
  const box = page.locator("#find-box");
  const answered = (text) => page.waitForFunction((q) => document.querySelector("#find-results [data-q]")?.getAttribute("data-q") === q, text);
  const open = async () => { await page.goto(base + "/r/acme/app/tasks"); await page.locator(".find-button").click(); await answered(""); };
  const type = async (text) => { await box.fill(text); await answered(text); };
  const shown = () => page.locator("#find-menu li a").evaluateAll((all) => all.filter((a) => a.checkVisibility()).map((a) => a.textContent.trim().replace(/\s+/g, " ")));
  const inside = async (what) => {
    check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), what + ": the page scrolls sideways");
    const small = await page.locator("#find-menu :is(li a, input[type=search])").evaluateAll((all) => all.filter((a) => a.checkVisibility() && a.getBoundingClientRect().height < 44).map((a) => a.textContent));
    check(!small.length, `${what}: under 44 px: ${small}`);
    const menu = await page.locator("#find-menu").boundingBox();
    check(menu.x >= 0 && menu.x + menu.width <= width && menu.y + menu.height <= 800, `${what}: the menu leaves the screen: ${JSON.stringify(menu)}`);
    await page.addScriptTag({ content: axeSource });
    const found = await page.evaluate(async () => {
      const r = await window.axe.run("#find-menu", { runOnly: { type: "tag", values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"] } });
      return r.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(", ")}`);
    });
    for (const v of found) check(false, `${what}: ${v}`);
  };

  // Empty: where one can go, with the keyboard in the box.
  await open();
  check(await box.evaluate((el) => el === document.activeElement), "the box hasn't the keyboard");
  const places = await shown();
  for (const want of ["app", "vault", "Report"]) check(places.some((t) => t.includes(want)), `empty, ${want} isn't listed: ${places}`);
  await inside("empty");
  await shot("empty");

  // Typed: features, tasks and people, and the arrows go through all of them.
  await type("teapot");
  check((await shown()).length >= 2, `teapot lists ${await shown()}`);
  check(/\d+ results?/.test(await page.locator("#find-said").textContent()), "a screen reader isn't told how many there are");
  await inside("teapot");
  await shot("tasks");
  await type("budget");
  await inside("budget");
  await shot("feature");
  await page.keyboard.press("ArrowDown");
  const active = await box.getAttribute("aria-activedescendant");
  check(active && await page.locator("#" + active).evaluate((a) => a.classList.contains("active")), "Down marks nothing");
  // The picked answer shows against its background: at least 3 to 1, and a border in the accent colour.
  const picked = active ? await page.locator("#" + active).evaluate((a) => {
    const rgb = (c) => { const m = c.match(/[\d.]+/g).map(Number); return { c: m.slice(0, 3).map((v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }), a: m.length > 3 ? m[3] : 1 }; };
    const lum = (x) => 0.2126 * x.c[0] + 0.7152 * x.c[1] + 0.0722 * x.c[2];
    const s = getComputedStyle(a), row = rgb(s.backgroundColor), menu = rgb(getComputedStyle(a.closest("#find-menu")).backgroundColor);
    const hi = Math.max(lum(row), lum(menu)) + 0.05, lo = Math.min(lum(row), lum(menu)) + 0.05;
    return { border: s.borderLeftWidth !== "0px" || s.outlineStyle !== "none" || s.boxShadow !== "none", ratio: hi / lo };
  }) : null;
  check(picked && picked.border, "the picked answer has no border");
  check(picked && picked.ratio >= 3, `the picked answer is ${picked && picked.ratio.toFixed(2)} to 1 against its background, want 3 to 1`);
  check(await box.evaluate((el) => el === document.activeElement), "Down takes the keyboard out of the box");
  await page.keyboard.press("ArrowUp"); // around to the last one
  check(await box.getAttribute("aria-activedescendant") !== active || (await shown()).length === 1, "Up doesn't move");
  await page.keyboard.press("Escape");
  check(!(await page.locator("#find-menu").isVisible()), "Escape leaves the menu open");
  check(await page.locator(".find-button").evaluate((el) => el === document.activeElement), "Escape loses the keyboard");

  // Enter opens the first: Budget, in its panel, on its page.
  await open();
  await type("budget");
  await page.keyboard.press("Enter");
  await page.waitForSelector("#panel[data-panel=budget]");
  check((await page.locator("#panel h2").first().textContent()) === "Budget", "Enter opens another panel");
  await shot("opened");

  // Nothing fits: said once, with one thing to try. Emptied, the list is back.
  await open();
  await type("xyzzy");
  check(await page.locator("#find-results [data-find-none]").isVisible(), "xyzzy: it isn't said that nothing fits");
  await inside("xyzzy");
  await shot("nothing");
  await box.fill("");
  check((await shown()).length === places.length, "emptied, the list isn't back");
  await type("vault");
  check((await shown()).some((t) => t.includes("vault")), "vault isn't found");

  // The server doesn't answer: that is said, to a screen reader too.
  await page.route("**/find?**", (r) => r.abort());
  await box.fill("app");
  await page.waitForSelector("#find-failed:not([hidden])");
  check((await page.locator("#find-said").textContent()).includes("Try again"), "a screen reader isn't told that it failed");
  await page.unroute("**/find?**");

  // Ctrl K opens it from where one is, and Escape goes back there; in an
  // editor the key is the editor's.
  await page.goto(base + "/r/acme/app/tasks");
  const settings = page.locator("main a, main button").first();
  await settings.focus();
  await page.keyboard.press("Control+k");
  check(await box.evaluate((el) => el === document.activeElement), "Ctrl K doesn't open the box");
  await answered("");
  await page.keyboard.press("Escape");
  check(await settings.evaluate((el) => el === document.activeElement), "Escape doesn't go back to where Ctrl K was pressed");
  await page.evaluate(() => { const d = document.createElement("div"); d.contentEditable = "true"; d.id = "editor"; document.querySelector("main").append(d); d.focus(); });
  await page.keyboard.press("Control+k");
  check(!(await page.locator("#find-menu").isVisible()), "Ctrl K opens the box over an editor that uses the key");

  // The bar: a box with its key on a computer, a magnifying glass on a phone;
  // and changing repository has its own button.
  check(await page.locator(".find-key").isVisible() === (width === 1280), "the key shows on a phone, or not on a computer");
  await page.locator(".repo-button").click();
  check(await page.locator('#repo-menu a[href="/r/acme/vault"]').isVisible(), "the repository's button doesn't list the other one");
  await context.close();

  // Without script: a link to the page, whose form works.
  const plain = await browser.newContext({ viewport: { width, height: 800 }, javaScriptEnabled: false, colorScheme });
  await plain.addCookies(cookies);
  const p = await plain.newPage();
  await p.goto(base + "/r/acme/app/tasks");
  await p.locator('noscript a, a.help-link[href^="/find"]').first().click();
  await p.locator("#find-q").fill("teapot");
  await p.keyboard.press("Enter");
  await p.waitForURL("**/find?q=teapot**");
  check(await p.locator(".ui-row").count() >= 2, "without script teapot finds nothing");
  if (process.env.E2E_SHOTS) await p.screenshot({ path: `${process.env.E2E_SHOTS}/find-page-${colorScheme}-${width}.png` });
  await plain.close();
}
await browser.close();
for (const f of failures) console.log(f);
if (failures.length) process.exit(1);
