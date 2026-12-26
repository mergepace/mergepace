// Pages stay where the person is (internal/web's TestPagesStayPutBrowser
// starts the sites and runs this; see README.md).
//
// Input (environment): E2E_BASE and E2E_COOKIE, a site with Team's limits and
// the signed-in person's cookies; E2E_RULES_BASE and E2E_RULES_COOKIE, the same
// for one whose Rules page asks for its rest; E2E_PANEL_BASE and
// E2E_PANEL_COOKIE, one whose settings have a history, for the side panel; E2E_CHANNEL and E2E_SHOTS as in
// phone.mjs.
import * as playwright from "playwright";

const failures = [];
const browser = await playwright[process.env.E2E_BputRowSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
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

  // Team › More limits: a value far down is saved, then undone from where
  // the page says so. Neither moves the row that was changed.
  const team = await signedIn(process.env.E2E_BASE, process.env.E2E_COOKIE);
  await team.goto(process.env.E2E_BASE + "/r/acme/app/team");
  await team.waitForSelector('#work-hours[data-zone="Asia/Tokyo"]'); // drawn again on this browser's clock
  await team.waitForLoadState("networkidle");
  await team.locator("#limits-tokens > summary").click();
  const box = team.locator("#more-limits input[name=percent]");
  await box.evaluate((el) => el.scrollIntoView({ block: "center" }));
  const place = () => box.evaluate((el) => ({ row: el.getBoundingClientRect().top, page: scrollY }));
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
  const was = await place();
  // The box the person goes on to stays put under their eyes, and the one
  // they left is still on screen.
  const next = team.locator("#more-limits input[name=leftover]");
  const at = () => next.evaluate((el) => el.getBoundingClientRect().top);
  const nextWas = await at();
  await answered(async () => { await box.click(); await team.keyboard.press("ControlOrMeta+a"); await team.keyboard.type("90"); await team.keyboard.press("Tab"); });
  let now = await place();
  check(Math.abs(await at() - nextWas) < 2, `More limits: the next box moved from ${nextWas} to ${await at()} (the page from ${was.page} to ${now.page})`);
  check(now.row >= 0 && now.row < 700, `More limits: the row saved went from ${was.row} to ${now.row}, off screen`);
  check(await onScreen(".ui-saved button"), "More limits: that it was saved, with Undo, isn't on screen");
  check(await team.locator(".ui-saved").count() === 1, "More limits: that it was saved is said more than once");
  if (process.env.E2E_SHOTS) await team.screenshot({ path: `${process.env.E2E_SHOTS}/staysput-saved-${width}.png` });
  // Undo holds agents less, so it asks first: there too.
  await answered(() => team.locator(".ui-saved button", { hasText: "Undo" }).click());
  check(await onScreen(".ui-looser button"), "More limits: the question isn't on screen");
  check(await team.evaluate(() => document.querySelector(".ui-looser")?.contains(document.activeElement)), "More limits: the question isn't read out (no focus)");
  await answered(() => team.locator(".ui-looser button", { hasText: "Use it" }).click());
  now = await place();
  check(await box.inputValue() === "95", `More limits: Undo left ${await box.inputValue()}, want 95`);
  check(now.row >= 0 && now.row < 700, `More limits: Undo moved the row from ${was.row} to ${now.row}, off screen`);

  // A size changes several rows, so it is said over them: from far below,
  // that is above the screen, and it shows at the bottom of it instead.
  const low = team.locator("#usage-sizes .choice:has(input[value=small])");
  await low.evaluate((el) => scrollBy(0, el.getBoundingClientRect().top - 8));
  const top = () => low.evaluate((el) => el.getBoundingClientRect().top);
  const sizes = await top();
  await answered(() => low.click());
  check(Math.abs(await top() - sizes) < 2, `Sizes: the choice moved from ${sizes} to ${await top()}`);
  check(await onScreen("#said .ui-saved button"), "Sizes: that it was saved, with Undo, isn't on screen");
  if (process.env.E2E_SHOTS) await team.screenshot({ path: `${process.env.E2E_SHOTS}/staysput-size-${width}.png` });
  await answered(() => team.locator("#said button", { hasText: "Undo" }).click());
  check(await onScreen(".ui-looser button"), "Sizes: Undo's question isn't on screen");
  await answered(() => team.locator(".ui-looser button", { hasText: "Use it" }).click());
  check(await team.locator("#usage-sizes .choice:has(input[value=small])").locator("input").isChecked() === false, "Sizes: Undo left Low picked");

  // Rules › Customize: a save in one fold leaves the page and the other
  // folds as they are, and a looser choice asks where it can be seen.
  await team.goto(process.env.E2E_BASE + "/r/acme/app/rules");
  await team.waitForLoadState("networkidle");
  await team.locator("#customize-fold > summary").click();
  await team.locator("#fold-safety > summary").click();
  const tick = team.locator("#agent-checks input");
  await tick.evaluate((el) => el.scrollIntoView({ block: "center" }));
  const folds = () => team.evaluate(() => [...document.querySelectorAll("#customize-fold .limit-group")].filter((d) => d.open).map((d) => d.id).join());
  const tickAt = () => tick.evaluate((el) => el.getBoundingClientRect().top);
  const at0 = await tickAt();
  await answered(() => tick.click());
  check(Math.abs(await tickAt() - at0) < 2, `Merge safety: a save moved the row from ${at0} to ${await tickAt()}`);
  check(await folds() === "fold-safety", `Merge safety: a save left these folds open: ${await folds()}`);
  await answered(() => tick.click());
  check(await onScreen("#brake-looser button"), "Merge safety: the question isn't on screen");
  await answered(() => team.locator("#brake-looser button", { hasText: "Use it" }).click());
  check(await tick.isChecked() === false, "Merge safety: Use it left the choice on");
  check(await folds() === "fold-safety", `Merge safety: the answer left these folds open: ${await folds()}`);

  // Rules: the question about errors has nothing to ask, and its empty
  // answer comes before the page's own refresh. The page keeps its contents.
  const rules = await signedIn(process.env.E2E_RULES_BASE, process.env.E2E_RULES_COOKIE);
  let asked = false, letRest;
  const small = new Promise((done) => { letRest = done; });
  await rules.route("**/rules?refreshed=*", async (route) => { asked = true; await small; await route.continue(); });
  await rules.route("**/rules/errors", (route) => route.fulfill({ status: 200, contentType: "text/html", body: "" }));
  const answeredSmall = rules.waitForResponse("**/rules/errors");
  await rules.goto(process.env.E2E_RULES_BASE + "/r/acme/app/rules");
  await answeredSmall;
  await rules.waitForTimeout(300);
  check(asked, "Rules: the page didn't ask for its rest, so this checks nothing");
  check(await rules.locator("#rules-level").count() === 1, "Rules: the page is empty once its question about errors answers");
  letRest();
  await rules.waitForTimeout(1000);
  check(await rules.locator("#rules-level").count() === 1, "Rules: the page is empty after its refresh");
  // The side panel (docs/design/lean): it opens from its row over the page,
  // keeps the keyboard, has an address of its own, and gives everything back.
  // No page has rows yet, so one is put on Team as a page will draw it.
  const site = await signedIn(process.env.E2E_PANEL_BASE, process.env.E2E_PANEL_COOKIE);
  const press = async (act) => {
    const done = site.waitForResponse((r) => r.request().method() === "POST" && r.url().includes("/panel/"));
    await act();
    await done;
    await site.waitForTimeout(400);
  };
  await site.goto(process.env.E2E_PANEL_BASE + "/r/acme/app/team");
  await site.waitForLoadState("networkidle");
  const putRow = () => {
    const main = document.getElementById("main");
    main.insertAdjacentHTML("beforeend", '<a class="mp-feature" id="feature-limits" href="/r/acme/app/team?open=limits" hx-get="/r/acme/app/panel/limits" hx-target="#panel" hx-swap="outerHTML"><strong>Limits for one task</strong><span class="mp-feature-value">Default</span></a>');
    htmx.process(main);
  };
  await site.evaluate(putRow);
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
  await press(() => site.locator("#panel .ui-looser button", { hasText: "Use it" }).click());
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
  await site.goto(process.env.E2E_PANEL_BASE + "/r/acme/app/team");
  await site.waitForLoadState("networkidle");
  await site.evaluate(putRow);
  // A panel that can't be loaded opens its page instead, and a page that opens
  // with one in it closes it in place.
  await site.route("**/panel/limits", (route) => route.abort());
  await row.click();
  await site.waitForURL("**/team?open=limits");
  await site.waitForSelector("#panel:not([hidden])");
  check(await inPanel(), "Panel: a page that opens with it leaves the keyboard behind");
  await site.locator("#panel [data-panel-close]").click();
  check(await opened() === 0 && await where() === plain, "Panel: Close on a page that opened with it");
  await site.context().close();
  await team.context().close();
  await rules.context().close();
}
await browser.close();
for (const f of failures) console.log(f);
process.exit(failures.length ? 1 : 0);
