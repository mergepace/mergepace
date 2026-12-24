// What a press answers is on screen (internal/web's
// TestAnswersOnScreenBrowser starts the site and runs this; see README.md).
// A form that posts as a whole page is answered with one the browser shows
// from its top: what it asks must be on screen all the same. An edit on
// Customize leaves the page and the focus where the person is.
//
// Input (environment): E2E_BASE, the site's address; E2E_COOKIE, the signed-in
// person's cookies; E2E_FIRST_BASE and E2E_FIRST_COOKIE, the same for a site
// whose first run isn't done; E2E_CHANNEL and E2E_SHOTS as in phone.mjs.
import * as playwright from "playwright";

const base = process.env.E2E_BASE;
const failures = [];

const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
for (const width of [390, 1280]) {
  const check = (ok, what) => { if (!ok) failures.push(`${width} px: ${what}`); };
  // signedIn is a page of its own browser, signed in to site with cookies.
  const signedIn = async (site, cookies) => {
    const context = await browser.newContext({ viewport: { width, height: 700 }, hasTouch: width === 390 });
    await context.addCookies(cookies.split("; ").map((c) => {
      const i = c.indexOf("=");
      return { name: c.slice(0, i), value: c.slice(i + 1), url: site };
    }));
    const opened = await context.newPage();
    opened.on("pageerror", (e) => check(false, "script error: " + e.message));
    return opened;
  };
  const page = await signedIn(base, process.env.E2E_COOKIE);
  // settled: the page is drawn and nothing on it moves any more.
  const settled = () => page.waitForTimeout(300);
  const open = async (path) => { await page.goto(base + path); await settled(); };
  const shot = async (name) => { if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/answers-${name}-${width}.png` }); };
  // onScreen: the control is where a person sees it, under nothing else.
  const onScreen = (sel, words, on = page) => on.evaluate(([s, w]) => {
    const el = [...document.querySelectorAll(s)].find((x) => x.textContent.trim() === w);
    if (!el) return false;
    const r = el.getBoundingClientRect();
    if (!r.width || r.top < 0 || r.bottom > innerHeight) return false;
    const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return !!hit && el.contains(hit);
  }, [sel, words]);
  const focusIn = (sel, on = page) => on.evaluate((s) => !!document.querySelector(s)?.contains(document.activeElement), sel);

  // What Mergepace does, deep in Rules' folds: the question comes up.
  await open("/r/acme/app/rules#mode");
  await page.locator("#mode button", { hasText: "Agents take tasks and merge" }).click();
  await page.waitForSelector("#mode-looser");
  await settled();
  await shot("mode");
  check(await onScreen("#mode-looser button", "Use it"), "What Mergepace does: the question isn't on screen");
  check(await focusIn("#mode-looser"), "What Mergepace does: the question isn't read out (no focus)");

  // Customize: an edit leaves the page and the focus where they are, also
  // when its answer takes a moment (the button is off until it comes).
  const edits = "**/rules/customize";
  let wait = 0;
  await page.route(edits, async (route) => {
    if (route.request().method() === "POST" && wait) await new Promise((done) => setTimeout(done, wait));
    await route.continue();
  });
  const edited = async (act) => {
    const done = page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/rules/customize"));
    await act();
    await done;
    await settled();
  };
  const stays = async (what, label, act) => {
    const control = page.locator(`[aria-label="${label}"]`);
    await control.scrollIntoViewIfNeeded();
    const top = () => control.evaluate((el) => el.getBoundingClientRect().top);
    const before = await top();
    await edited(() => act(control));
    const after = await top();
    check(Math.abs(after - before) < 2, `Customize: ${what} moved from ${before} to ${after}`);
    check(await page.evaluate((l) => document.activeElement?.getAttribute("aria-label") === l, label), `Customize: ${what} lost the focus`);
  };
  await open("/r/acme/app/rules/customize");
  for (wait of [0, 200]) {
    await stays(`+ (answered after ${wait} ms)`, "One more: How many reviewer agents for rule 2", (c) => c.click());
    await stays(`a choice (answered after ${wait} ms)`, "What happens under rule 3", async (c) => {
      await c.focus();
      await c.selectOption({ index: wait ? 0 : 1 });
    });
  }
  wait = 0;
  check((await page.locator("input[name=r2_then_reviewer]").inputValue()) === "4", "Customize: + pressed twice didn't add 2");

  // A button on a rule is answered at that rule; Save stays in reach.
  await open("/r/acme/app/rules/customize");
  check(await onScreen("#customize-bar button", "Save"), "Customize: Save isn't on screen");
  await page.locator("button", { hasText: "+ by size" }).click();
  await page.waitForSelector("#line-4");
  await settled();
  await shot("new-rule");
  check(await onScreen("#line-4 button", "Remove"), "Customize: the new rule isn't on screen");

  // Save asks first when something gets looser; Cancel goes back to Save.
  await open("/r/acme/app/rules/customize");
  await edited(() => page.locator("select[name=default_then]").selectOption({ label: "the agent merges it" }));
  await page.locator("#customize-bar button", { hasText: "Save" }).click();
  await page.waitForSelector("#customize-looser");
  await settled();
  await shot("customize-save");
  check(await onScreen("#customize-looser button", "Use it"), "Customize: Save's question isn't on screen");
  await page.locator("#customize-looser button", { hasText: "Cancel" }).click();
  await page.waitForSelector("#customize-looser", { state: "detached" });
  await settled();
  check(await onScreen("#before-save h2", "Before you save"), "Customize: Cancel left the question's place");
  await page.unroute(edits);

  // − and + on Team save the number beside them, twice in a row too, and
  // leave the button where it is.
  await open("/r/acme/app/agents");
  const most = page.locator('input[aria-label="Most agents at once"]');
  const less = page.locator('[aria-label="One less: Most agents at once"]');
  for (const press of [1, 2]) {
    await less.scrollIntoViewIfNeeded();
    const top = () => less.evaluate((el) => el.getBoundingClientRect().top);
    const number = Number(await most.inputValue()), before = await top();
    const done = page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/agents/usage"));
    await less.click();
    await done;
    await settled();
    await shot(`team-less-${press}`);
    check(Number(await most.inputValue()) === number - 1, `Team: − pressed (${press}) left the number at ${await most.inputValue()}, want ${number - 1}`);
    check(Math.abs(await top() - before) < 2, `Team: − moved from ${before} to ${await top()} when pressed (${press})`);
    check(await focusIn('[aria-label="One less: Most agents at once"]'), `Team: − lost the focus (${press})`);
    check(!(await page.locator("#usage-more").evaluate((fold) => fold.open)), `Team: − opened the fold under it (${press})`);
  }

  // A task card's menu opens in view, also on the last card of a column.
  await open("/r/acme/app/tasks");
  const last = page.locator("#col-up-next").locator("xpath=ancestor::*[contains(@class,'mp-column')]").locator(".mp-card-menu").last();
  await last.locator("summary").click();
  await last.locator("a", { hasText: "Remove" }).scrollIntoViewIfNeeded();
  await settled();
  await shot("card-menu");
  check(await last.evaluate((menu) => {
    const list = menu.querySelector(".mp-card-menu-list").getBoundingClientRect(), board = menu.closest(".mp-board").getBoundingClientRect();
    return list.height > 0 && list.bottom <= board.bottom && list.right <= board.right;
  }), "Work: the last card's menu is cut off");

  // Buttons side by side stand in line, a link drawn as one too.
  await last.locator("a", { hasText: "Remove" }).click();
  await page.waitForSelector("#remove-task .mp-dialog-actions");
  await settled();
  await shot("remove-task");
  const tops = await page.evaluate(() => [...document.querySelectorAll("#remove-task .mp-dialog-actions :is(a, button)")].map((b) => b.getBoundingClientRect().top));
  check(tops.length === 2 && Math.abs(tops[0] - tops[1]) < 1, `Remove a task: its buttons aren't in line (${tops})`);

  // Pause everything: the date shows once "The date below" is picked.
  await open("/r/acme/app/today");
  await page.locator(".pause-fold > summary").click();
  const date = page.locator(".pause-form [data-pause-date]");
  check(!(await date.isVisible()), "Pause everything: the date shows before it is picked");
  await page.locator(".pause-form select[name=until]").selectOption("date");
  check(await date.isVisible(), "Pause everything: picking a date shows no date to fill in");

  // Careful, Balanced and Fast on Rules: the question comes under the choice.
  // Keep leaves the rules in force; Use it saves, on the last pass, as the
  // checks above need the rules they start with.
  await open("/r/acme/app/rules");
  const picked = () => page.evaluate(() => document.querySelector("#rules-level input:checked")?.value);
  const pick = async (level) => {
    await page.locator("#rules-level .choice", { hasText: level }).click();
    await page.waitForSelector("#level-ask-title");
    await settled();
  };
  await pick("Fast");
  await shot("level");
  check(await onScreen("#level-ask button", "Use it"), "Rules: the level's question isn't on screen");
  check(await focusIn("#level-ask"), "Rules: the level's question isn't read out (no focus)");
  await page.locator("#level-ask a", { hasText: "Keep my rules" }).click();
  await page.waitForSelector("#level-ask-title", { state: "detached" });
  check((await picked()) === undefined, `Rules: Keep my rules left ${await picked()} picked`);
  if (width === 1280) {
    await pick("Fast");
    await page.locator("#level-ask button", { hasText: "Use it" }).click();
    await page.waitForSelector("#saved-line");
    await settled();
    await shot("level-saved");
    check((await picked()) === "answer:tests_pass", `Rules: Use it left ${await picked()} picked`);
    check(await page.evaluate(() => document.querySelector("#saved-line").textContent.includes("Saved: Your own rules → Fast")), "Rules: a saved level isn't said");
    check(await page.evaluate(() => !document.getElementById("customize-fold").open), "Rules: a level opened the fold under it");
  }

  // On the first run the page comes back whole, with its question on screen.
  const first = await signedIn(process.env.E2E_FIRST_BASE, process.env.E2E_FIRST_COOKIE);
  await first.goto(process.env.E2E_FIRST_BASE + "/start?repo=acme/app&step=careful");
  await first.locator(".choice", { hasText: "Fast" }).click();
  await first.locator("button", { hasText: "Use this" }).click();
  await first.waitForSelector("#level-ask-title");
  await first.waitForTimeout(300);
  check(await onScreen(".ui-looser button", "Use it", first), "First run: the level's question isn't on screen");
  check(await focusIn(".ui-looser", first), "First run: the level's question isn't read out (no focus)");

  await first.context().close();
  await page.context().close();
}
await browser.close();
for (const f of failures) console.log(f);
console.log(failures.length ? `${failures.length} problems` : "All on screen.");
process.exit(failures.length ? 1 : 0);
