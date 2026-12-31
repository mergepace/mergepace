// A Report row opens its panel at once, while the answer is held back
// (internal/web's TestPanelLoadingBrowser starts the site and runs this; see
// README.md): the panel shows the row's title and "Reading…"; a second press
// asks nothing again; and Close, Escape and Back each leave the page at the
// right address, with the late answer not opening the panel again.
//
// Input (environment): E2E_BASE, a site with acme/app and a Report; E2E_CHANNEL
// as in phone.mjs.
import * as playwright from "playwright";

const base = process.env.E2E_BASE, repo = "/r/acme/app", failures = [];
const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
for (const how of ["close", "escape", "back"]) for (const width of [390, 1280]) {
  const check = (ok, what) => { if (!ok) failures.push(`${how}, ${width} px: ${what}`); };
  const context = await browser.newContext({ viewport: { width, height: 900 }, hasTouch: width === 390 });
  const page = await context.newPage();
  page.on("pageerror", (e) => check(false, "script error: " + e.message));
  let asked = 0, release;
  const gate = new Promise((r) => { release = r; });
  await page.route("**/panel/**", async (route) => { asked++; await gate; await route.continue().catch(() => {}); });
  const open = page.locator("#panel:not([hidden])");
  const where = () => new URL(page.url());

  await page.goto(base + repo); // the page before the Report, for Back
  const before = where().pathname;
  await page.locator('a[href^="' + repo + '/report"]').first().click(); // boosted, as a person gets there: Back is then a step inside the page
  await page.waitForURL("**/report**");
  await page.waitForLoadState("networkidle");
  const row = page.locator(".mp-feature").first();
  const name = (await row.locator("strong").first().innerText()).trim();
  await row.click();
  await open.waitFor({ timeout: 2000 });
  check((await page.locator("#panel h2").first().innerText()).trim() === name, "the panel isn't called by its row while it loads");
  check((await open.innerText()).includes("Reading…"), "the panel doesn't say Reading…");
  await row.evaluate((el) => el.click()); // a second press, past the shade
  check(asked === 1, `a second press asked again: ${asked} requests`);

  if (how === "close") await page.locator("#panel [data-panel-close]").click();
  else if (how === "escape") await page.keyboard.press("Escape");
  else await page.goBack();
  await page.waitForLoadState("networkidle");
  check(await open.count() === 0, `${how} left the panel open`);
  check(where().searchParams.get("open") === null, `${how} left ${page.url()}`);
  check(how === "back" ? where().pathname === before : where().pathname === repo + "/report", `${how} ended at ${where().pathname}`);
  const rows = await page.locator(".mp-feature").count();
  check(how === "back" ? rows === 0 : rows > 0, `${how} left ${rows} Report rows on ${where().pathname}`); // Back shows the page before, not the Report
  release(); // the late answer
  await page.waitForTimeout(400);
  check(await open.count() === 0, `${how}: the late answer opened the panel again`);
  await context.close();
}
await browser.close();
if (failures.length) {
  console.log([...new Set(failures)].join("\n"));
  process.exit(1);
}
