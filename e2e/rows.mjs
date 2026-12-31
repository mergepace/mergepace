// Presses every row of the settings pages as a person does (internal/web's
// TestEveryRowBrowser starts the site and runs this; see README.md): open it
// with Enter, pick another choice, save (saying yes to "Looser:"), undo, save
// again, and open it again.
//
// Input (environment): E2E_BASE, E2E_COOKIE, E2E_PAGES (a JSON list of paths),
// E2E_LEAST, how many rows must have been saved and undone.
import * as playwright from "playwright";

const base = process.env.E2E_BASE, failures = [];
// These add something of the person's own words, so a choice alone saves
// nothing; a rule's own rows are pressed by the Go tests of Knowledge.
const typed = /^feature-(addrule|docs2|budget|r2-\d+)$/;
const least = Number(process.env.E2E_LEAST || 1);
const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
for (const width of [390, 1280]) {
  let saved = 0;
  const only = []; // rows whose panel has nothing to pick
  const context = await browser.newContext({ viewport: { width, height: 844 }, hasTouch: width === 390, isMobile: width === 390, reducedMotion: "reduce" });
  await context.addCookies(process.env.E2E_COOKIE.split("; ").map((c) => {
    const i = c.indexOf("=");
    return { name: c.slice(0, i), value: c.slice(i + 1), url: base };
  }));
  const page = await context.newPage();
  let where = "";
  const fail = (what) => failures.push(`${width} px ${where}: ${what}`);
  page.on("pageerror", (e) => fail("script error: " + e.message));
  const post = async (act) => {
    await Promise.all([page.waitForResponse((r) => r.request().method() === "POST", { timeout: 15000 }), act()]);
    await page.waitForTimeout(150);
  };
  const picked = () => page.evaluate(() => Object.fromEntries([...document.querySelectorAll("#panel .mp-panel-form input[type=radio]:checked")].map((el) => [el.name, el.value])));
  for (const path of JSON.parse(process.env.E2E_PAGES)) {
    await page.goto(base + path, { waitUntil: "load" });
    await page.waitForLoadState("networkidle", { timeout: 5000 }).catch(() => {});
    const ids = await page.evaluate(() => [...document.querySelectorAll("main a.mp-feature[id][hx-get]")].map((el) => el.id));
    if (!ids.length) failures.push(`${width} px ${path}: no rows`);
    for (const id of ids.filter((i) => !typed.test(i))) {
      where = `${path} › ${id}`;
      const open = async () => {
        await page.locator(`[id="${id}"]`).focus();
        await page.keyboard.press("Enter");
        // The panel shows "Reading…" at once; its choices come with the answer.
        await page.waitForSelector("#panel:not([hidden]):not([data-panel-loading])", { timeout: 15000 });
        await page.waitForTimeout(50);
      };
      const shut = async () => {
        await page.keyboard.press("Escape");
        await page.waitForSelector("#panel[hidden]", { state: "attached", timeout: 5000 });
      };
      try {
        await open();
        const was = await picked();
        const other = page.locator("#panel .mp-panel-form input[type=radio]:not(:checked):not(:disabled)").first();
        if (!(await other.count()) || !(await page.locator("#panel .mp-panel-form .mp-panel-actions button").count())) {
          only.push(id);
          await shut();
          continue;
        }
        const name = await other.getAttribute("name"), value = await other.getAttribute("value");
        // choose picks v and saves, saying yes to "Looser:"; false when nothing was saved.
        const undo = page.locator("#panel .ui-saved button", { hasText: "Undo" });
        const agree = async () => {
          const yes = page.locator("#panel .ui-looser button").first();
          if (await yes.count()) await post(() => yes.click());
        };
        const choose = async (v) => {
          await page.evaluate(([n, v]) => [...document.querySelectorAll("#panel .mp-panel-form input[type=radio]")].find((el) => el.name === n && el.value === v).closest("label").click(), [name, v]);
          for (const box of await page.locator("#panel .mp-panel-form input[type=text]:enabled").all()) {
            if (!(await box.inputValue()) && /address/i.test(await box.evaluate((el) => el.labels[0]?.innerText || ""))) await box.fill("https://app.example.com");
          }
          await post(() => page.locator("#panel .mp-panel-form .mp-panel-actions button").first().click());
          await agree();
          if ((await undo.count()) && (await picked())[name] === v) return true;
          fail(`picking ${name}=${v} isn't saved with an Undo: ${(await page.locator("#panel [role=alert], #panel [role=status]").allInnerTexts()).join(" ").slice(0, 200)}`);
          return false;
        };
        if (!(await choose(value))) { await shut(); continue; }
        await post(() => undo.click());
        await agree(); // going back can be looser too
        if ((await picked())[name] !== was[name]) fail(`after Undo ${name} is ${(await picked())[name]}, not ${was[name]}`);
        if (!(await choose(value))) { await shut(); continue; }
        await shut();
        await open();
        if ((await picked())[name] !== value) fail(`opened again, ${name} is ${(await picked())[name]}, not ${value}`);
        if (was[name] !== undefined) await choose(was[name]); // as it was, for the rows after it
        saved++;
        await shut();
      } catch (e) {
        fail(String(e.message).split("\n")[0].slice(0, 200));
        await page.goto(base + path, { waitUntil: "load" });
      }
    }
  }
  console.log(`${width} px: ${saved} rows saved and undone; nothing to pick in ${only.join(", ")}`);
  if (saved < least) failures.push(`${width} px: only ${saved} rows were saved and undone, want ${least}`);
  await context.close();
}
await browser.close();
for (const f of failures) console.log(f);
process.exit(failures.length ? 1 : 0);
