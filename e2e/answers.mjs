// What a press answers is on screen (internal/web's
// TestAnswersOnScreenBrowser starts the site and runs this; see README.md).
// A form that posts as a whole page is answered with one the browser shows
// from its top: what it asks must be on screen all the same. An edit on
// Customize leaves the page and the focus where the person is.
//
// Input (environment): E2E_BASE, the site's address; E2E_COOKIE, the signed-in
// person's cookies; E2E_FIRST_BASE and E2E_FIRST_COOKIE, the same for a site
// whose first run isn't done; E2E_HOURS_BASE and E2E_HOURS_COOKIE, for one that
// keeps quiet hours; E2E_CHANNEL and E2E_SHOTS as in phone.mjs.
import * as playwright from "playwright";

const base = process.env.E2E_BASE;
const failures = [];

const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
for (const width of [390, 1280]) {
  const check = (ok, what) => { if (!ok) failures.push(`${width} px: ${what}`); };
  // signedIn is a page of its own browser, signed in to site with cookies.
  const signedIn = async (site, cookies) => {
    const context = await browser.newContext({ viewport: { width, height: 700 }, hasTouch: width === 390, timezoneId: "Asia/Tokyo" });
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

  // Who merges, in its panel: a looser choice asks there first.
  const inPanel = async (id, choice, button = "Save") => {
    await open("/r/acme/app/merging?open=" + id);
    if (choice) await page.locator("#panel .choice", { hasText: choice }).first().click();
    await page.locator("#panel button[type=submit]", { hasText: button }).first().click();
    await page.waitForSelector("#panel .ui-looser");
    await settled();
  };
  await inPanel("who", "Agents take tasks too.");
  await shot("mode");
  check(await onScreen("#panel button", "Use it"), "Who merges: the question isn't on screen");
  check(await focusIn("#panel"), "Who merges: the question isn't read out (no focus)");

  // Turn on, on Today: asked, answered and undone there.
  const said = page.locator("#said");
  const turnOn = page.locator("#live button", { hasText: /^Turn on$/ });
  const answered = async (words) => {
    await page.waitForFunction((w) => document.querySelector("#said").textContent.includes(w), words);
    await settled();
  };
  await open("/r/acme/app/today");
  await turnOn.click();
  await answered("Nothing is changed yet.");
  await shot("turn-on");
  check(await onScreen("#said button", "Use it"), "Turn on: the question isn't on screen");
  check(await focusIn("#said [data-focus]"), "Turn on: the question isn't read out (no focus)");
  await said.locator("a", { hasText: "Cancel" }).click();
  await settled();
  check((await said.textContent()).trim() === "" && await turnOn.count() === 1, "Turn on: Cancel didn't close the question");
  await turnOn.click();
  await answered("Nothing is changed yet.");
  await said.locator("button", { hasText: "Use it" }).click();
  await answered("Saved. Mergepace hands out tasks, starts agents and merges");
  await shot("turned-on");
  check(await turnOn.count() === 0, "Turn on: it is on, and Today still offers it");
  check(!(await page.locator("#live").textContent()).includes("Watch only"), "Turn on: it is on, and Today still says Watch only");
  await said.locator("button", { hasText: "Undo" }).click();
  await answered("does nothing");
  check(await turnOn.count() === 1, "Turn on: Undo didn't go back to Watch only");

  // Customize: an edit leaves the page and the focus where they are, also
  // when its answer takes a moment.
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
  await open("/r/acme/app/merging/rules");
  for (wait of [0, 200]) {
    await stays(`+ (answered after ${wait} ms)`, "One more: How many reviewer agents for rule 2", (c) => c.click());
    await stays(`a choice (answered after ${wait} ms)`, "What happens under rule 3", async (c) => {
      await c.focus();
      await c.selectOption({ index: wait ? 0 : 1 });
    });
  }
  wait = 0;
  check((await page.locator("input[name=r2_then_reviewer]").inputValue()) === "4", "Customize: + pressed twice didn't add 2");

  // + twice and Save, one press after the other as a person's are, while the
  // page still works out what the first would do: none is lost, and Save
  // shows at once that it was pressed. (Answered with 204: nothing is saved.)
  await open("/r/acme/app/merging/rules");
  let saved = null;
  const keepSave = async (route) => {
    if (!route.request().isNavigationRequest() || route.request().method() !== "POST") return route.fallback();
    saved = new URLSearchParams(route.request().postData());
    await route.fulfill({ status: 204 });
  };
  await page.route(edits, keepSave);
  wait = 2000;
  const more = page.locator('[aria-label="One more: How many reviewer agents for rule 2"]');
  const save = page.locator("#customize-bar button", { hasText: "Save" });
  const from = Number(await page.locator("input[name=r2_then_reviewer]").inputValue());
  await more.scrollIntoViewIfNeeded();
  for (const button of [more, more, save]) {
    const at = await button.boundingBox();
    await page.mouse.click(at.x + at.width / 2, at.y + at.height / 2);
  }
  await settled();
  await shot("customize-save-at-once");
  check(saved?.get("action") === "save", "Customize: Save pressed right after + did nothing");
  check(Number(saved?.get("r2_then_reviewer")) === from + 2, `Customize: + twice and Save at once sent ${saved?.get("r2_then_reviewer")}, want ${from + 2}`);
  const busy = await page.locator("#customize-form [aria-busy=true]").allTextContents();
  check(busy.join() === "Save", `Customize: Save pressed, and busy shows on [${busy}], not on Save alone`);
  await page.unroute(edits, keepSave);
  wait = 0;

  // Enter in a number's box keeps the number and redraws in place. It never
  // presses a button of a rule: the first one takes a condition off rule 2.
  await open("/r/acme/app/merging/rules");
  const box = page.locator("input[name=r2_then_reviewer]");
  const conditions = page.locator("#customize-form button[value^='drop:2:']");
  const had = await conditions.count();
  await page.evaluate(() => { window.samePage = true; });
  await box.fill("5");
  await edited(() => box.press("Enter"));
  check((await box.inputValue()) === "5", `Customize: Enter left ${await box.inputValue()} in the box, want 5`);
  check(had > 0 && (await conditions.count()) === had, `Customize: Enter left ${await conditions.count()} of rule 2's ${had} conditions`);
  check(await page.evaluate(() => window.samePage === true), "Customize: Enter loaded the page again");

  // A button on a rule is answered at that rule; Save stays in reach.
  await open("/r/acme/app/merging/rules");
  check(await onScreen("#customize-bar button", "Save"), "Customize: Save isn't on screen");
  await page.locator("button", { hasText: "+ by size" }).click();
  await page.waitForSelector("#line-4");
  await settled();
  await shot("new-rule");
  check(await onScreen("#line-4 button", "Remove"), "Customize: the new rule isn't on screen");

  // Save asks first when something gets looser; Cancel goes back to Save.
  await open("/r/acme/app/merging/rules");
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

  // Add a task starts in the title, which is as wide as the boxes under it.
  await open("/r/acme/app/tasks");
  await page.locator("a", { hasText: "Add a task" }).click();
  await page.waitForSelector("#add-task");
  await settled();
  await shot("add-task");
  check(await focusIn("#add-title"), "Add a task: the title isn't ready to type in");
  const wide = await page.evaluate(() => ["add-title", "add-done"].map((id) => Math.round(document.getElementById(id).getBoundingClientRect().width)));
  check(wide[0] === wide[1], `Add a task: the title is ${wide[0]} px wide, the box under it ${wide[1]}`);
  // Refused, the form comes back with the cursor in the box to fix.
  await page.locator("#add-title").fill("Tidy up");
  await page.locator("#add-task summary", { hasText: "More" }).click();
  await page.locator("#add-ref").fill("#12");
  await page.locator("#add-task button", { hasText: "Add the task" }).click();
  await page.waitForSelector("#add-ref-err");
  await settled();
  await shot("add-task-refused");
  check(await focusIn("#add-ref"), "Add a task: refused, and the box to fix isn't ready to type in");
  check(await page.locator("#add-ref").evaluate((el) => { const r = el.getBoundingClientRect(); return r.top >= 0 && r.bottom <= innerHeight; }), "Add a task: refused, and the box to fix isn't on screen");
  await page.locator("#add-task a", { hasText: "Cancel" }).click();
  await page.waitForSelector("#add-task", { state: "detached" });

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

  // How careful, in its panel: the question comes in it. Keep leaves the
  // rules in force; Use it saves, on the last pass, as the checks above need
  // the rules they start with.
  const picked = () => page.evaluate(() => document.querySelector("#panel input[name=merge]:checked")?.value);
  await inPanel("level", "Fast");
  await shot("level");
  // It lists all that goes with the repository's own rules, so it can be
  // longer than a phone: it starts on screen, and is read out.
  check(await page.evaluate(() => { const t = document.querySelector("#panel .ui-looser").getBoundingClientRect().top; return t > -1 && t < innerHeight / 2; }), "How careful: the question doesn't start on screen");
  check(await focusIn("#panel"), "How careful: the question isn't read out (no focus)");
  await page.locator("#panel a", { hasText: "Keep it as it is" }).click();
  await page.waitForSelector("#panel .ui-looser", { state: "detached" });
  check((await picked()) === "own", `How careful: Keep left ${await picked()} picked`);
  if (width === 1280) {
    await inPanel("level", "Fast");
    await page.locator("#panel button", { hasText: "Use it" }).click();
    await page.waitForSelector("#panel .ui-saved");
    await settled();
    await shot("level-saved");
    check((await picked()) === "tests_pass", `How careful: Use it left ${await picked()} picked`);
    check((await page.locator("#feature-level").textContent()).includes("Fast"), "How careful: the row behind doesn't say the new level");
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

  // When do they work? on Team: the hours are on this browser's clock, also
  // on the first page it ever opens here. Change hours opens the form under
  // the picture, and what a save says or asks stands over it, on screen.
  const team = await signedIn(process.env.E2E_HOURS_BASE, process.env.E2E_HOURS_COOKIE);
  const card = team.locator("#work-hours");
  const says = async (what, ...words) => {
    const text = (await card.innerText()).replace(/\s+/g, " ");
    for (const w of words) check(text.includes(w), `${what}: "${w}" isn't in: ${text}`);
  };
  const press = async (label) => {
    const done = team.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/agents/limits"));
    await card.locator("button", { hasText: label }).click();
    await done;
    await team.waitForTimeout(300);
    if (process.env.E2E_SHOTS) await team.screenshot({ path: `${process.env.E2E_SHOTS}/answers-hours-${label.toLowerCase().replaceAll(" ", "-")}-${width}.png` });
  };
  const changeHours = async () => {
    const fold = card.locator("#quiet-hours");
    if (!(await fold.evaluate((f) => f.open))) await fold.locator("summary").click();
  };
  await team.goto(process.env.E2E_HOURS_BASE + "/r/acme/app/team");
  await team.waitForSelector('#work-hours[data-zone="Asia/Tokyo"]', { timeout: 5000 }).catch(() => check(false, "Team: the hours aren't on this browser's clock"));
  await changeHours();
  await press("Save the hours");
  await says("Team: hours saved", "Saved: Quiet hours none → 22:00 to 06:00 every day", "06:00 to 22:00", "on your clock (Asia/Tokyo)");
  check(await onScreen("#work-hours button", "Undo", team), "Team: that the hours were saved isn't on screen");
  await changeHours();
  await card.locator("select[name=quiet_end]").selectOption("5");
  await press("Save the hours");
  await says("Team: a shorter night", "Looser: 7 hours a week are no longer quiet.");
  check(await onScreen("#work-hours button", "Use it", team), "Team: the question about the hours isn't on screen");
  check(await focusIn("#work-hours .ui-looser", team), "Team: the question about the hours isn't read out (no focus)");
  await card.locator("a", { hasText: "Keep the hours as they are" }).click();
  await team.waitForSelector("#work-hours .ui-looser", { state: "detached" });
  await says("Team: Keep the hours", "06:00 to 22:00");
  await changeHours();
  for (const day of ["sat", "sun"]) await card.locator(`input[name=quiet_days][value=${day}]`).uncheck();
  await press("Save the hours");
  await press("Use it");
  await says("Team: weekdays only", "22:00 to 06:00, Mon–Fri", "any hour");
  const scales = await card.locator(".mp-range svg").evaluateAll((bars) => bars.map((b) => { const r = b.getBoundingClientRect(); return `${Math.round(r.left)} to ${Math.round(r.right)}`; }));
  check(scales.length > 1 && new Set(scales).size === 1, `Team: the hours' bars aren't on one scale (${scales.join(", ")})`);
  await changeHours();
  await press("Remove the hours");
  await press("Use it");
  await says("Team: hours removed", "Saved: Quiet hours 22:00 to 06:00, Mon–Fri → none", "any hour");

  // More limits on Team: a limit saves when its box is left, without Enter or
  // a Save button; what is typed in the next box while a save is on its way
  // stays, and saves next; a question is asked before anything looser, and a
  // box typed in meanwhile waits for its answer.
  const limits = team.locator("#more-limits");
  const limitBox = (name) => limits.locator(`input[name=${name}]:not([type=hidden])`);
  const limitSaved = async (words) => {
    await team.locator(".ui-saved", { hasText: words }).waitFor({ timeout: 5000 })
      .catch(async () => check(false, `More limits: "${words}" isn't said, but: ${(await team.locator(".ui-saved, .ui-notice, .ui-looser").allInnerTexts()).join(" | ")}`));
    await team.waitForTimeout(100); // the new part is set up a moment after it is drawn
  };
  const holds = async (name, want) => { const v = await limitBox(name).inputValue(); check(v === want, `More limits: ${name} shows ${v}, not ${want}`); };
  const lower = (phone, wide) => String(width === 390 ? phone : wide); // each width saves lower numbers than the last
  let sent = [], hold = null;
  await team.route("**/agents/limits", async (route) => {
    sent.push(route.request().postData());
    if (hold) await hold;
    await route.continue();
  });
  for (const group of await limits.locator("> details > summary").all()) await group.click();
  await limitBox("run_minutes").fill(lower(120, 100));
  await limitBox("review_rounds").focus();
  await limitSaved(`→ ${lower(120, 100)} minutes`);
  check(sent.length === 1, `More limits: leaving a box sent ${sent.length} saves, not 1`);
  check(await team.evaluate(() => document.activeElement.name) === "review_rounds", "More limits: the save took the focus from the next box");

  let go;
  hold = new Promise((r) => { go = r; });
  await limitBox("run_minutes").fill(lower(110, 90));
  await limitBox("improver_daily").click();
  await limitBox("improver_daily").fill("3");
  await limitBox("planner_daily").click();
  await limitBox("planner_daily").fill(lower(15, 10));
  hold = (go(), null);
  await limitSaved("Improver starts a day");
  await holds("run_minutes", lower(110, 90));
  await holds("planner_daily", lower(15, 10));
  await limitBox("merges_per_hour").focus();
  await limitSaved("Planner starts a day");

  sent = [];
  hold = new Promise((r) => { go = r; });
  await limitBox("run_minutes").fill("300");
  await limitBox("improver_daily").click();
  await limitBox("improver_daily").fill("2");
  hold = (go(), null);
  await limits.locator(".ui-looser").waitFor({ timeout: 5000 });
  await team.waitForTimeout(400);
  check(sent.length === 1, `More limits: ${sent.length - 1} more saves were sent over an open question`);
  await holds("improver_daily", "2");
  await limits.locator(".ui-looser a").click();
  await limitSaved("Improver starts a day");
  await holds("run_minutes", lower(110, 90));

  sent = [];
  await limitBox("hold").check();
  await team.waitForTimeout(300);
  check(sent.length === 0 && await limitBox("hold").isChecked(), "More limits: Also hold big tasks was sent with no amount, or lost its tick");
  await limitBox("amount").fill("900k");
  await limitBox("percent").focus();
  await limitSaved("900k tokens, big tasks held");
  await team.locator(".ui-saved button", { hasText: "Undo" }).click();
  const use = limits.locator(".ui-looser button", { hasText: "Use it" });
  await use.click();
  await limitSaved("Biggest task");
  // Back to where it began, for the next width.
  await limitBox("improver_daily").fill("4");
  await limitBox("percent").focus();
  await use.click();
  await limitSaved("4 a day");

  await team.context().close();
  await first.context().close();
  await page.context().close();
}
await browser.close();
for (const f of failures) console.log(f);
console.log(failures.length ? `${failures.length} problems` : "All on screen.");
process.exit(failures.length ? 1 : 0);
