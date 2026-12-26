// Pages stay where the person is (internal/web's TestPagesStayPutBrowser
// starts the sites and runs this; see README.md).
//
// Input (environment): E2E_BASE and E2E_COOKIE, a site with Team's limits and
// the signed-in person's cookies; E2E_RULES_BASE and E2E_RULES_COOKIE, the same
// for one whose Rules page asks for its rest; E2E_CHANNEL and E2E_SHOTS as in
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
  await team.context().close();
  await rules.context().close();
}
await browser.close();
for (const f of failures) console.log(f);
process.exit(failures.length ? 1 : 0);
