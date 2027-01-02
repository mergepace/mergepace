// Pages stay where the person is (internal/web's TestPagesStayPutBrowser
// starts the sites and runs this; see README.md).
//
// Input (environment): E2E_BASE and E2E_COOKIE, a site with settings at levels and
// the signed-in person's cookies; E2E_RULES_BASE and E2E_RULES_COOKIE, the same
// for one whose Rules page asks for its rest; E2E_PANEL_BASE and
// E2E_PANEL_COOKIE, one whose settings have a history, for the side panel;
// E2E_HOME_BASE, Home while the person's list is checked; E2E_CHANNEL and E2E_SHOTS as in
// phone.mjs.
import * as playwright from "playwright";

const failures = [];
const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
for (const width of [390, 1280]) {
  const check = (ok, what) => { if (!ok) failures.push(`${width} px: ${what}`); };
  const signedIn = async (site, cookies) => {
    const context = await browser.newContext({ viewport: { width, height: 700 }, hasTouch: width === 390, timezoneId: "Asia/Tokyo" });
    await context.addCookies(cookies.split("; ").map((c) => {
      const i = c.indexOf("=");
      return { name: c.slice(0, i), value: c.slice(i + 1), url: site };
    }));
    const page = await context.newPage();
    page.on("pageerror", (e) => check(false, "script error: " + e.message));
    return page;
  };

  const team = await signedIn(process.env.E2E_BASE, process.env.E2E_COOKIE);
  const onScreen = (sel) => team.evaluate((s) => [...document.querySelectorAll(s)].some((el) => {
    const r = el.getBoundingClientRect(), hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return r.width > 0 && r.top >= 0 && r.bottom <= innerHeight && !!hit && el.contains(hit);
  }), sel);
  const answered = async (act) => {
    const done = team.waitForResponse((r) => r.request().method() === "POST" && r.url().includes("/r/acme/app/"));
    await act();
    await done;
    await team.waitForTimeout(400);
  };

  // Merging: its first answer is what is saved, and it asks for the rest by
  // itself. The rows stay on the page before and after that answer.
  const merging = await signedIn(process.env.E2E_RULES_BASE, process.env.E2E_RULES_COOKIE);
  let asked = false, letRest;
  const rest = new Promise((done) => { letRest = done; });
  await merging.route("**/merging?refreshed=*", async (route) => { asked = true; await rest; await route.continue(); });
  await merging.goto(process.env.E2E_RULES_BASE + "/r/acme/app/merging");
  await merging.waitForTimeout(300);
  check(asked, "Merging: the page didn't ask for its rest, so this checks nothing");
  check(await merging.locator("#feature-level").count() === 1, "Merging: the page is empty before its refresh");
  const answeredRest = merging.waitForResponse("**/merging?refreshed=*");
  letRest();
  await answeredRest;
  await merging.waitForTimeout(500);
  check(await merging.locator("#feature-level").count() === 1, "Merging: the page is empty after its refresh");
  // The side panel (docs/design/lean): it opens from its row over the page,
  // keeps the keyboard, has an address of its own, and gives everything back.
  const site = await signedIn(process.env.E2E_PANEL_BASE, process.env.E2E_PANEL_COOKIE);
  const press = async (act) => {
    const done = site.waitForResponse((r) => r.request().method() === "POST" && r.url().includes("/panel/"));
    await act();
    await done;
    await site.waitForTimeout(400);
  };
  await site.goto(process.env.E2E_PANEL_BASE + "/r/acme/app/agents");
  await site.waitForLoadState("networkidle");
  const row = site.locator("#feature-limits");
  await row.scrollIntoViewIfNeeded();
  const where = () => site.evaluate(() => location.pathname + location.search);
  const opened = () => site.locator("#panel:not([hidden])").count();
  const inPanel = () => site.evaluate(() => document.getElementById("panel").contains(document.activeElement));
  const onRow = () => site.evaluate(() => document.activeElement && document.activeElement.id === "feature-limits");
  const openRow = async () => { await row.focus(); await site.keyboard.press("Enter"); await site.waitForSelector("#panel:not([hidden])"); await site.waitForTimeout(100); };
  const plain = await where(), scrolled = await site.evaluate(() => scrollY);
  await openRow();
  if (process.env.E2E_SHOTS) await site.screenshot({ path: `${process.env.E2E_SHOTS}/panel-${width}.png` });
  check(await where() === plain + "?open=limits", `Panel: its address is ${await where()}`);
  check(await inPanel(), "Panel: the keyboard didn't go in");
  check(await site.evaluate(() => document.getElementById("main").inert && document.querySelector("header").inert), "Panel: the page behind can still be used");
  for (const key of ["Tab", "Shift+Tab"]) {
    let left = 0;
    for (let i = 0; i < 40; i++) { await site.keyboard.press(key); if (!await inPanel()) left++; }
    check(left === 0, `Panel: ${key} left it ${left} times`);
  }
  const box2 = await site.locator(".mp-panel-box").boundingBox();
  check(width === 390 ? box2.x === 0 && box2.width === 390 && box2.height === 700 : box2.x + box2.width === width && box2.width < 600, `Panel: it is ${JSON.stringify(box2)}`);
  const small44 = await site.evaluate(() => [...document.querySelectorAll("#panel :is(a, button, .choice, input:not([type=radio]):not([type=hidden]), textarea)")].filter((el) => {
    const r = el.getBoundingClientRect(); return r.width && (r.height < 44 || r.width < 44);
  }).map((el) => el.outerHTML.slice(0, 80)));
  check(small44.length === 0, `Panel: smaller than 44 px: ${small44.join(" | ")}`);
  await site.keyboard.press("Escape");
  check(await opened() === 0 && await onRow() && await where() === plain, `Panel: after Escape it is ${await opened()}, the row has the focus: ${await onRow()}, at ${await where()}`);
  check(await site.evaluate(() => !document.getElementById("main").inert), "Panel: the page stays out of use after Escape");
  check(await site.evaluate(() => scrollY) === scrolled, "Panel: the page moved while it was open");
  // Back closes it without loading the page again; Forward opens it again.
  await site.evaluate(() => { window.mpStillHere = true; });
  await openRow();
  await site.goBack();
  await site.waitForTimeout(300);
  check(await opened() === 0 && await onRow() && await where() === plain, "Panel: Back doesn't close it onto its row");
  check(await site.evaluate(() => window.mpStillHere === true), "Panel: Back loaded the page again");
  await site.goForward();
  await site.waitForTimeout(600);
  check(await opened() === 1 && await where() === plain + "?open=limits", "Panel: Forward doesn't open it again");
  await site.keyboard.press("Escape");
  await site.waitForTimeout(200);
  if (width > 390) {
    await openRow();
    await site.mouse.click(40, 400);
    check(await opened() === 0 && await onRow(), "Panel: a press beside it doesn't close it");
  }
  // A rare value and its way back, by keyboard alone; then a looser choice is
  // asked with the focus, saved, said on the row behind, and undone.
  await openRow();
  await site.locator("#panel .mp-panel-rare .mp-feature").first().focus();
  await site.keyboard.press("Enter");
  await site.waitForSelector('#panel[data-panel="z_usage"]');
  check(await inPanel(), "Panel: the keyboard left it for a rare value");
  await site.locator("#panel .mp-panel-head a", { hasText: "Back" }).click();
  await site.waitForSelector('#panel[data-panel="limits"]');
  await press(async () => { await site.locator('#panel input[name=review_rounds][value="5"]').check(); await site.locator("#panel .mp-panel-actions button", { hasText: "Save" }).click(); });
  check(await site.evaluate(() => document.querySelector("#panel .ui-looser")?.contains(document.activeElement)), "Panel: the question isn't read out (no focus)");
  await press(() => site.locator("#panel .ui-looser button", { hasText: "Allow more" }).click());
  check(await site.locator('#panel input[name=review_rounds][value="5"]').isChecked(), "Panel: the choice saved isn't picked");
  check(await row.locator(".mp-feature-value").textContent() === "1 changed", `Panel: the row behind says ${await row.locator(".mp-feature-value").textContent()}`);
  check(await inPanel(), "Panel: the keyboard left it after a save");
  await press(() => site.locator("#panel .ui-saved button", { hasText: "Undo" }).click());
  check(await row.locator(".mp-feature-value").textContent() === "Default", "Panel: Undo isn't on the row behind");
  await site.keyboard.press("Escape");
  await site.waitForTimeout(200);
  check(await opened() === 0 && await onRow() && await where() === plain, `Panel: Escape after going into a rare value leaves ${await where()}`);
  // Back twice and Forward twice, then Escape: off the panel and on the page
  // it was opened from, not a page before it.
  await openRow();
  await site.locator("#panel .mp-panel-rare .mp-feature").first().click();
  await site.waitForSelector('#panel[data-panel="z_usage"]');
  for (const go of ["goBack", "goBack", "goForward", "goForward"]) { await site[go](); await site.waitForTimeout(500); }
  check(await site.locator('#panel[data-panel="z_usage"]').count() === 1, "Panel: Forward twice isn't on the rare value");
  await site.keyboard.press("Escape");
  await site.waitForTimeout(400);
  check(await opened() === 0 && await where() === plain && await site.evaluate(() => window.mpStillHere === true), `Panel: Escape after Forward twice leaves ${await where()}`);
  // A whole page that answers a save takes the page's place, whatever its
  // code, and can be scrolled and used.
  await openRow();
  await site.route("**/panel/limits", (route) => route.fulfill({ status: 409, contentType: "text/html; charset=utf-8",
    headers: { "HX-Retarget": "body", "HX-Reswap": "innerHTML show:window:top" }, body: '<!doctype html><html><body><main id="main"><h1 id="asked">One question first</h1></main></body></html>' }));
  await press(async () => { await site.locator('#panel input[name=review_rounds][value="2"]').check(); await site.locator("#panel .mp-panel-actions button", { hasText: "Save" }).click(); });
  check(await site.locator("#asked").count() === 1, "Panel: a whole page that answers a save doesn't show");
  check(await site.evaluate(() => !document.documentElement.classList.contains("mp-panel-open") && ![...document.body.children].some((el) => el.inert)), "Panel: a whole page that answers a save can't be scrolled or used");
  await site.unroute("**/panel/limits");
  await site.goto(process.env.E2E_PANEL_BASE + "/r/acme/app/agents");
  await site.waitForLoadState("networkidle");
  // A panel that can't be loaded opens its page instead, and a page that opens
  // with one in it closes it in place.
  await site.route("**/panel/limits", (route) => route.abort());
  await row.click();
  await site.waitForURL("**/agents?open=limits");
  await site.waitForSelector("#panel:not([hidden])");
  check(await inPanel(), "Panel: a page that opens with it leaves the keyboard behind");
  await site.locator("#panel [data-panel-close]").click();
  check(await opened() === 0 && await where() === plain, "Panel: Close on a page that opened with it");
  // A link to a #part of Team or Rules, from an old message, opens its panel;
  // one whose address opened a panel itself keeps that one.
  for (const [from, to] of [["/team#add", "/agents?open=addagent"], ["/team#how-much", "/agents?open=atonce"], ["/team?open=limits#add", "/agents?open=limits"], ["/rules#enforce", "/merging?open=enforce"]]) {
    await site.goto("about:blank");
    await site.goto(process.env.E2E_PANEL_BASE + "/r/acme/app" + from);
    await site.waitForSelector("#panel:not([hidden])", { timeout: 10000 }).catch(() => {});
    await site.waitForLoadState("networkidle");
    check(await opened() === 1 && await where() === "/r/acme/app" + to, `${from}: leads to ${await where()}, ${await opened()} panels open`);
  }
  // Home while the person's list is checked (#1982): the full page's own
  // layout, so nothing on it moves (4 px at most) when the full page takes
  // its place; what may show later keeps its place out of reach.
  for (const colorScheme of ["light", "dark"]) {
    const context = await browser.newContext({ viewport: { width, height: 900 }, hasTouch: width === 390, colorScheme });
    const home = await context.newPage();
    home.on("pageerror", (e) => check(false, "Home: script error: " + e.message));
    let letFull;
    const full = new Promise((done) => { letFull = done; });
    let askedFull = false;
    await home.route("**/home/part**", async (route) => { askedFull = true; await full; await route.continue(); });
    await home.goto(process.env.E2E_HOME_BASE + "/");
    await home.waitForTimeout(300);
    check(askedFull, "Home: the waiting page didn't ask for the full page, so this checks nothing");
    const places = () => home.evaluate(() => {
      const at = {};
      const put = (key, el) => { if (el) { const r = el.getBoundingClientRect(); at[key] = { x: Math.round(r.left), y: Math.round(r.top + scrollY), w: Math.round(r.width) }; } };
      put("heading", document.querySelector(".org-head h1"));
      put("line under the heading", document.querySelector("#org-numbers > .lede"));
      put("Find", document.querySelector("#org-find"));
      for (const card of document.querySelectorAll("#org-list > .org-group")) put("card " + card.getAttribute("aria-label"), card.querySelector("h2") || card);
      for (const a of document.querySelectorAll("#org-list .ui-row-title a")) put("row " + a.getAttribute("href"), a.closest(".ui-row"));
      return at;
    });
    const before = await places();
    const shot = async (name) => { if (process.env.E2E_SHOTS) await home.screenshot({ path: `${process.env.E2E_SHOTS}/home-${name}-${width}-${colorScheme}.png`, fullPage: true }); };
    await shot("waiting");
    check(Object.keys(before).filter((k) => k.startsWith("row ")).length === 4, `Home: the waiting page has ${JSON.stringify(Object.keys(before))}`);
    // Nothing held back can be reached with the keyboard.
    let heldFocus = 0;
    for (let i = 0; i < 30; i++) { await home.keyboard.press("Tab"); if (await home.evaluate(() => !!document.activeElement?.closest(".held, [aria-hidden=true]") || document.activeElement?.disabled)) heldFocus++; }
    check(heldFocus === 0, `Home: Tab reached a part held back ${heldFocus} times`);
    const said = await home.evaluate(() => [...document.querySelectorAll("#main [role=status], #main [aria-live]")].map((el) => el.textContent.trim()).filter(Boolean));
    check(said.length === 1 && said[0].endsWith("Checking what you can open…"), `Home: screen readers hear ${JSON.stringify(said)}`);
    const swapped = home.waitForResponse("**/home/part**");
    letFull();
    await swapped;
    await home.waitForSelector("#find-repo:not([disabled])");
    await home.waitForTimeout(200);
    await shot("full");
    const after = await places();
    for (const [key, was] of Object.entries(before)) {
      const now = after[key];
      check(!!now, `Home (${colorScheme}): ${key} is gone from the full page`);
      if (now) check(Math.abs(now.x - was.x) <= 4 && Math.abs(now.y - was.y) <= 4, `Home (${colorScheme}): ${key} moved from ${JSON.stringify(was)} to ${JSON.stringify(now)}`);
    }
    await context.close();
  }
  await site.context().close();
  await team.context().close();
  await merging.context().close();
}
await browser.close();
for (const f of failures) console.log(f);
process.exit(failures.length ? 1 : 0);
