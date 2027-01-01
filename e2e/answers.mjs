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
  await inPanel("who", "Mergepace merges what your rules allow.");
  await shot("mode");
  check(await onScreen("#panel button", "Let Mergepace merge"), "Who merges: the question isn't on screen");
  check(await focusIn("#panel"), "Who merges: the question isn't read out (no focus)");
  // Closed at the question: it says that nothing changed.
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => document.querySelector("#said").textContent.includes("Nothing was changed."));
  check(await onScreen("#said p", "Nothing was changed."), "Who merges: closing at the question says nothing on screen");

  // Turn on, on Today: asked, answered and undone there.
  const said = page.locator("#said");
  const turnOn = page.locator("#live button", { hasText: /^Turn on$/ });
  const answered = async (words) => {
    await page.waitForFunction((w) => document.querySelector("#said").textContent.includes(w), words);
    await settled();
  };
  await open("/r/acme/app/today");
  await turnOn.click();
  await answered("Mergepace will merge what your rules allow, without asking you.");
  await shot("turn-on");
  check(await onScreen("#said button", "Let Mergepace merge"), "Turn on: the question isn't on screen");
  check(await focusIn("#said [data-focus]"), "Turn on: the question isn't read out (no focus)");
  await said.locator("a", { hasText: "Keep it as it is" }).click();
  await settled();
  check((await said.textContent()).trim() === "" && await turnOn.count() === 1, "Turn on: Keep it as it is didn't close the question");
  await turnOn.click();
  await answered("Mergepace will merge what your rules allow, without asking you.");
  await said.locator("button", { hasText: "Let Mergepace merge" }).click();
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

  // Save asks first when something gets looser; the other button goes back to Save.
  await open("/r/acme/app/merging/rules");
  await edited(() => page.locator("select[name=default_then]").selectOption({ label: "the agent merges it" }));
  await page.locator("#customize-bar button", { hasText: "Save" }).click();
  await page.waitForSelector("#customize-looser");
  await settled();
  await shot("customize-save");
  check(await onScreen("#customize-looser button", "Ask for less"), "Customize: Save's question isn't on screen");
  await page.locator("#customize-looser button", { hasText: "Keep it as it is" }).click();
  await page.waitForSelector("#customize-looser", { state: "detached" });
  await settled();
  check(await onScreen("#before-save h2", "Before you save"), "Customize: Cancel left the question's place");
  await page.unroute(edits);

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
  await page.locator("#add-task summary", { hasText: "Your own ID and a link" }).click();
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

  // Pause, in its panel: the date shows once "A day I pick" is picked.
  await open("/r/acme/app/today");
  await page.locator("#pause-open").click();
  const date = page.locator("#panel [data-pause-date]");
  await page.waitForSelector("#panel input[name=until]");
  check(!(await date.isVisible()), "Pause: the date shows before it is picked");
  await page.locator("#panel .choice", { hasText: "A day I pick" }).click();
  check(await date.isVisible(), "Pause: picking a date shows no date to fill in");

  // How careful, in its panel: the question comes in it. Keep leaves the
  // rules in force; the other button saves, on the last pass, as the checks above need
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
    await page.locator("#panel .ui-looser button").first().click();
    await page.waitForSelector("#panel .ui-saved");
    await settled();
    await shot("level-saved");
    check((await picked()) === "tests_pass", `How careful: the yes left ${await picked()} picked`);
    check((await page.locator("#feature-level").textContent()).includes("Fast"), "How careful: the row behind doesn't say the new level");
  }

  // On the first run the page comes back whole, with its question on screen.
  const first = await signedIn(process.env.E2E_FIRST_BASE, process.env.E2E_FIRST_COOKIE);
  await first.goto(process.env.E2E_FIRST_BASE + "/start?repo=acme/app&step=careful");
  await first.locator(".choice", { hasText: "Fast" }).click();
  await first.locator("button", { hasText: "Use this" }).click();
  await first.waitForSelector("#level-ask-title");
  await first.waitForTimeout(300);
  check(await onScreen(".ui-looser button", "Let agents merge", first), "First run: the level's question isn't on screen");
  check(await focusIn(".ui-looser", first), "First run: the level's question isn't read out (no focus)");

  await first.context().close();
  await page.context().close();
}
await browser.close();
for (const f of failures) console.log(f);
console.log(failures.length ? `${failures.length} problems` : "All on screen.");
process.exit(failures.length ? 1 : 0);
