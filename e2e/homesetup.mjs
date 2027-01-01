// A repository's Setup button on a workspace's Home opens its Setup beside the
// list (internal/web's TestHomeSetupBrowser starts the site and runs this; see
// README.md).
//
// Input (environment): E2E_BASE, a site where acme/app is in workspace acme;
// E2E_BROWSER and E2E_CHANNEL as in README.md.
import * as playwright from "playwright";

const home = process.env.E2E_BASE + "/w/acme", failures = [];
const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
for (const width of [390, 1280]) {
  const fail = (what) => failures.push(`${width} px: ${what}`);
  const page = await browser.newPage({ viewport: { width, height: 844 } });
  page.on("pageerror", (e) => fail("script error: " + e.message));
  let release, broken = false;
  const held = new Promise((r) => { release = r; });
  await page.route("**/panel/setup", async (route) => {
    if (broken) return route.abort();
    await held;
    return route.continue();
  });
  await page.goto(home, { waitUntil: "networkidle" });
  const button = page.locator('.has-act > a[href="/r/acme/app/setup?open=setup"]');
  const box = await button.boundingBox();
  if (!box || box.x < 0 || box.x + box.width > width || box.height < 44) fail(`the button is at ${JSON.stringify(box)}`);
  const words = (await button.innerText()).trim();
  await button.click();
  const title = page.locator("#panel:not([hidden]) h2").first();
  await title.waitFor({ timeout: 5000 });
  if ((await title.innerText()).trim() !== words || !(await page.locator("#panel").innerText()).includes("Reading…")) fail("the press shows nothing until the answer comes");
  release();
  await page.waitForSelector("#panel:not([hidden]):not([data-panel-loading])", { timeout: 15000 });
  if ((await title.innerText()).trim() !== "Setup") fail(`the panel is called ${await title.innerText()}`);
  if (new URL(page.url()).pathname !== "/w/acme") fail(`the press left Home for ${page.url()}`);
  await page.keyboard.press("Escape");
  await page.waitForSelector("#panel[hidden]", { state: "attached", timeout: 5000 });
  if (!(await button.evaluate((el) => el === document.activeElement))) fail("closing doesn't give the focus back to the button");
  broken = true;
  await button.click();
  await page.waitForURL((u) => u.pathname === "/r/acme/app/setup", { timeout: 15000 }).catch(() => fail(`a panel that can't load leaves the person at ${page.url()}`));
  await page.close();
}
await browser.close();
if (failures.length) {
  console.log(failures.join("\n"));
  process.exit(1);
}
