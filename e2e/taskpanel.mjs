// A task in a side panel, and Work's sources (internal/web's
// TestTaskPanelBrowser starts the site and runs this; see README.md).
//
// Input (environment): E2E_BASE and E2E_COOKIE, a site with work on its way and
// the signed-in person's cookies; E2E_CHANNEL and E2E_SHOTS as in phone.mjs.
import * as playwright from "playwright";

const base = process.env.E2E_BASE, repo = "/r/acme/app", failures = [];
const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
const cookies = process.env.E2E_COOKIE.split("; ").map((c) => {
  const i = c.indexOf("=");
  return { name: c.slice(0, i), value: c.slice(i + 1), url: base };
});
for (const colorScheme of ["light", "dark"]) for (const width of [390, 1280]) {
  const check = (ok, what) => { if (!ok) failures.push(`${width} px, ${colorScheme}: ${what}`); };
  const context = await browser.newContext({ viewport: { width, height: 900 }, colorScheme, hasTouch: width === 390 });
  await context.addCookies(cookies);
  const page = await context.newPage();
  page.on("pageerror", (e) => check(false, "script error: " + e.message));
  const shot = (name) => process.env.E2E_SHOTS && page.screenshot({ path: `${process.env.E2E_SHOTS}/${name}-${colorScheme}-${width}.png` });
  const panel = page.locator("#panel:not([hidden])");
  const title = () => page.locator("#panel h2").first().innerText();
  const inPanel = () => page.evaluate(() => document.getElementById("panel").contains(document.activeElement));
  const go = async (path) => { await page.goto(base + path); await page.waitForLoadState("networkidle"); };

  await go(repo + "/tasks");
  await shot("work");
  const wide = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
  check(wide <= 0, `Work scrolls sideways by ${wide} px`);
  const small = await page.locator(".mp-chips a").evaluateAll((els) => els.filter((e) => e.getBoundingClientRect().height < 44).length);
  check(small === 0, `${small} of the source buttons are under 44 px`);

  // A press on a card opens its panel over the board, with its own address.
  const card = page.locator(".mp-card", { hasText: "Search finds archived projects" });
  await card.click();
  await panel.waitFor();
  check(await title() === "Search finds archived projects", `the panel is called ${await title()}`);
  check(new URL(page.url()).pathname === repo + "/tasks", "opening a task left Work");
  check(new URL(page.url()).searchParams.get("open") === "acme/app/task/#41", `the panel's address is ${page.url()}`);
  check(await inPanel(), "the keyboard isn't in the panel");
  await shot("task-panel");
  const side = await page.evaluate(() => { const b = document.querySelector(".mp-panel-box"); return b.scrollWidth - b.clientWidth; });
  check(side <= 0, `the panel scrolls sideways by ${side} px`);

  // Stop this run asks first, in the panel.
  await page.locator("#panel summary", { hasText: "Stop this run" }).click();
  check(await page.locator("#panel button", { hasText: "Stop this run" }).isVisible(), "Stop this run doesn't ask first");

  // Escape closes it and the keyboard is back on the card.
  await page.keyboard.press("Escape");
  await panel.waitFor({ state: "detached" });
  check(await card.evaluate((el) => el === document.activeElement), "the keyboard isn't back on the card");
  check(!page.url().includes("open="), "closing left the panel's address");

  // Its address opens it again, and Back closes one opened from the page.
  await go(repo + "/tasks?open=acme/app/pr/7");
  check(await title() === "Show required checks that never started", `its address opens ${await title()}`);
  await page.locator("[data-panel-close]").click();
  await page.locator(".mp-card", { hasText: "Show required checks" }).click();
  await panel.waitFor();
  await page.goBack();
  await panel.waitFor({ state: "detached" });
  check(new URL(page.url()).pathname === repo + "/tasks", "Back left Work");

  // The same from Today, the Report and Needs you.
  for (const [path, link] of [["/today", repo + "/pr/7"], ["/report", ""], ["", ""]]) {
    await go(path ? repo + path : "/needs");
    if (link) await page.locator(`main a[href="${link}"]`).first().click();
    else await page.evaluate((href) => { const a = document.createElement("a"); a.href = href; a.textContent = "A task"; document.querySelector("main").append(a); a.click(); }, repo + "/pr/7");
    await panel.waitFor();
    check(await title() === "Show required checks that never started", `${path || "Needs you"}: opened ${await title()}`);
    if (path === "/today") await shot("today-panel");
  }

  // A panel that can't be loaded opens the page instead; so does the address.
  await go(repo + "/tasks");
  await page.route("**" + repo + "/pr/7", (r) => (r.request().headers()["hx-request"] ? r.abort() : r.continue()));
  await page.locator(".mp-card", { hasText: "Show required checks" }).click();
  await page.waitForURL("**" + repo + "/pr/7");
  check(await page.locator("h1", { hasText: "Show required checks" }).count() === 1, "the page in place of a panel that failed isn't the task's");
  await shot("task-page");
  await page.unroute("**" + repo + "/pr/7");

  // Where tasks come from.
  for (const [id, name] of [["trackers", "sources-panel"], ["errors", "errors-panel"], ["order", "order-panel"]]) {
    await go(repo + "/tasks");
    await page.locator("#feature-" + id).click();
    await panel.waitFor();
    if (id === "errors") await page.waitForFunction(() => { const c = document.getElementById("error-tool"); return !c || !c.textContent.includes("Reading…"); });
    await page.waitForLoadState("networkidle");
    await page.waitForTimeout(300); // what a late answer would take away
    check(await panel.count() === 1, `${id}: its panel went away by itself: ${page.url()} ${await page.evaluate(() => (document.getElementById("panel") || { outerHTML: "no panel" }).outerHTML.slice(0, 300))}`);
    check(await inPanel(), `${id}: the keyboard left the panel`);
    await shot(name);
    if (id !== "trackers") continue;
    // A tracker's form: what went wrong is said over the button and the key
    // stays typed; a key that works lists its teams and what is in one.
    const row = page.locator("#source-acmetrack"), key = row.locator('input[name="secret:api_key"]');
    await row.locator("summary").click();
    await key.fill("bad-key");
    await row.locator('input[name="option:team"]').fill("WEB");
    await row.locator('button[value="sources_connect"]').click();
    await row.locator("#said-acmetrack", { hasText: "refused the key" }).waitFor();
    await page.waitForFunction(() => document.activeElement?.closest("#said-acmetrack"));
    check(await key.inputValue() === "bad-key", "the key typed is gone after a press that failed");
    await shot("tracker-refused");
    await key.fill("good-key");
    await key.press("Tab");
    const team = row.locator('select[name="option:team"]');
    await team.waitFor();
    check(await team.inputValue() === "WEB", "the team typed isn't the one picked");
    await row.getByText("2 open tasks in Website (WEB) have the label agent-ready.").waitFor();
    await shot("tracker-found");
  }
  // Add a task starts in its title.
  await go(repo + "/tasks");
  await page.locator(".mp-head a", { hasText: "Add a task" }).click();
  await page.waitForSelector("#add-task");
  check(await page.evaluate(() => document.activeElement?.name) === "title", "Add a task doesn't start in the title");
  await context.close();
}
await browser.close();
if (failures.length) {
  console.log([...new Set(failures)].join("\n"));
  process.exit(1);
}
