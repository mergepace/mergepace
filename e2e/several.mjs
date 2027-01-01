// Set up several on a workspace's Home, from the row to a pull request in each
// repository (internal/web's TestSeveralBrowser starts the site and runs this;
// see README.md).
//
// Input (environment): E2E_BASE, a site where the person may change acme/app,
// acme/site and acme/shut, and the code host refuses writes to acme/shut;
// E2E_BROWSER and E2E_CHANNEL as in README.md.
import * as playwright from "playwright";

const home = process.env.E2E_BASE + "/w/acme", failures = [];
const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
for (const width of [390, 1280]) {
  const fail = (what) => failures.push(`${width} px: ${what}`);
  const page = await browser.newPage({ viewport: { width, height: 844 } });
  page.on("pageerror", (e) => fail("script error: " + e.message));
  // Lines ask one after the other; the first answer for acme/site is lost.
  let asking = 0, lost = false;
  await page.route("**/w/acme/several", async (route) => {
    const body = route.request().postData() || "";
    if (!body.includes("repo=")) return route.continue();
    if (++asking > 1) fail("two lines ask at the same time");
    if (body.includes("site") && !lost) {
      lost = true;
      asking--;
      return route.abort();
    }
    const answer = await route.fetch();
    asking--;
    return route.fulfill({ response: answer });
  });
  await page.goto(home, { waitUntil: "networkidle" });
  await page.locator("#feature-several").click();
  const panel = page.locator("#panel:not([hidden])");
  await panel.locator('input[name="pick"]').first().waitFor({ timeout: 15000 });
  // htmx listens for a new choice on the list it swapped in only once that list
  // has settled (it drops htmx-added then): a tick before that is not heard.
  await panel.locator("#several-list:not(.htmx-added)").waitFor({ timeout: 15000 });
  await panel.locator('input[name="what"][value="tokens"]').check({ force: true });
  await panel.getByText("On already").waitFor({ timeout: 15000 }).catch(() => fail("picking Token counts doesn't read the list again"));
  for (const box of await panel.locator(".docpick-one").all()) {
    const b = await box.boundingBox();
    if (!b || b.height < 44 || b.x < 0 || b.x + b.width > width) fail(`a repository to tick is at ${JSON.stringify(b)}`);
  }
  await panel.locator('.docpick-one input[value="acme/app"]').focus();
  await page.keyboard.press("Space");
  if (await panel.locator('input[value="acme/app"]').isChecked()) fail("Space doesn't take the tick away");
  await page.keyboard.press("Space");
  await panel.getByRole("button", { name: "Turn it on" }).focus();
  await page.keyboard.press("Enter");
  const line = (repo) => panel.locator("li.ui-row", { hasText: repo });
  await line("acme/app").getByText(/pull request #\d+/).first().waitFor({ timeout: 20000 }).catch(() => fail("acme/app has no pull request on its line"));
  await line("acme/shut").getByText("Not done").waitFor({ timeout: 20000 }).catch(() => fail("a refused one doesn't say so"));
  await line("acme/site").getByRole("button", { name: "Try again" }).click({ timeout: 20000 }).catch(() => fail("a line with no answer can't be tried again"));
  await line("acme/site").getByText(/pull request #\d+/).first().waitFor({ timeout: 20000 }).catch(() => fail("trying again does nothing"));
  if (new URL(page.url()).pathname !== "/w/acme") fail(`the press left Home for ${page.url()}`);
  if (await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)) fail("the page scrolls sideways");
  await page.close();
}
await browser.close();
if (failures.length) {
  console.log(failures.join("\n"));
  process.exit(1);
}
