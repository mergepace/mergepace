// Find, the box in the app bar's menu (internal/web's TestFindBrowser starts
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
  const box = page.locator("#repo-find");
  const open = async () => { await page.goto(base + "/r/acme/app/tasks"); await page.locator(".repo-button").click(); };
  const type = async (text) => { await box.fill(text); await page.waitForFunction((q) => document.querySelector("#find-results [data-q]")?.getAttribute("data-q") === q, text); };
  const shown = () => page.locator("#repo-menu li a").evaluateAll((all) => all.filter((a) => a.checkVisibility()).map((a) => a.textContent.trim().replace(/\s+/g, " ")));
  const inside = async (what) => {
    check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), what + ": the page scrolls sideways");
    const small = await page.locator("#repo-menu :is(li a, input[type=search])").evaluateAll((all) => all.filter((a) => a.checkVisibility() && a.getBoundingClientRect().height < 44).map((a) => a.textContent));
    check(!small.length, `${what}: under 44 px: ${small}`);
    const menu = await page.locator("#repo-menu").boundingBox();
    check(menu.x >= 0 && menu.x + menu.width <= width && menu.y + menu.height <= 800, `${what}: the menu leaves the screen: ${JSON.stringify(menu)}`);
    await page.addScriptTag({ content: axeSource });
    const found = await page.evaluate(async () => {
      const r = await window.axe.run("#repo-menu", { runOnly: { type: "tag", values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"] } });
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
  check(await box.evaluate((el) => el === document.activeElement), "Down takes the keyboard out of the box");
  await page.keyboard.press("ArrowUp"); // around to the last one
  check(await box.getAttribute("aria-activedescendant") !== active || (await shown()).length === 1, "Up doesn't move");
  await page.keyboard.press("Escape");
  check(!(await page.locator("#repo-menu").isVisible()), "Escape leaves the menu open");
  check(await page.locator(".repo-button").evaluate((el) => el === document.activeElement), "Escape loses the keyboard");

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
  // A repository's own name needs no answer from the server.
  await box.fill("vault");
  check((await shown()).some((t) => t.includes("vault")), "vault isn't found at once");

  // The server doesn't answer: that is said, and the list still works.
  await page.route("**/find?**", (r) => r.abort());
  await box.fill("app");
  await page.waitForSelector("#find-failed:not([hidden])");
  check((await shown()).some((t) => t.includes("app")), "without an answer the list is gone");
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
