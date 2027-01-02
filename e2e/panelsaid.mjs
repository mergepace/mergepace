// What a press in a side panel says, where it is read (internal/web's
// TestPanelSaysItBrowser starts the site and runs this; see README.md): a
// press that failed, a session that ended and a save are said in the panel,
// over the page, with the focus on them; Today's Pause and Go away open theirs;
// the page behind is darker, never lighter; and a phone's tabs all fit.
//
// Input (environment): E2E_BASE, a site with acme/app, and E2E_COOKIE, an
// admin's cookies; E2E_CHANNEL as in phone.mjs.
import * as playwright from "playwright";

const base = process.env.E2E_BASE, repo = "/r/acme/app", failures = [];
const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
const cookies = process.env.E2E_COOKIE.split("; ").map((c) => {
  const i = c.indexOf("=");
  return { name: c.slice(0, i), value: c.slice(i + 1), url: base };
});
for (const colorScheme of ["light", "dark"]) for (const width of [360, 390, 1280]) {
  const check = (ok, what) => { if (!ok) failures.push(`${width} px, ${colorScheme}: ${what}`); };
  const context = await browser.newContext({ viewport: { width, height: 844 }, colorScheme, hasTouch: width < 600, isMobile: width < 600, reducedMotion: "reduce" });
  await context.addCookies(cookies);
  const page = await context.newPage();
  page.on("pageerror", (e) => check(false, "script error: " + e.message));
  const go = async (path) => { await page.goto(base + path); await page.waitForLoadState("networkidle"); };
  // said is what the panel says after a press: its words, whether it has the
  // focus, is announced, and is the topmost thing where it is drawn.
  const said = (sel) => page.evaluate((sel) => {
    const el = document.querySelector("#panel " + sel);
    if (!el) return { text: "" };
    const r = el.getBoundingClientRect(), top = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return { text: el.innerText.trim(), focus: el.contains(document.activeElement) || document.activeElement.contains(el) && document.activeElement !== document.body, role: !!el.closest("[role=alert]") || !!el.querySelector("[role=alert]"), seen: !!top && (el.contains(top) || top.contains(el)) };
  }, sel);
  const press = () => page.locator("#panel .mp-panel-actions button").first().click();

  if (process.env.E2E_ADD_AGENT) {
    // With E2E_ADD_AGENT (a site that has agents to add) only this runs.
    // Add an agent: after a pick, what comes next is in view
    // ("Where does it run?" when it is asked, else the steps) and the focus stays
    // on the picked agent, so the arrow keys go on, by keyboard too.
    for (const agent of ["codex", "claude", "copilot", "opencode"]) {
      await go(repo + "/agents?open=addagent");
      await page.waitForSelector("#panel input[name=agent]", { state: "attached" });
      await page.locator(`#panel input[name=agent][value=${agent}]`).focus();
      await page.keyboard.press("Space");
      await page.waitForSelector("#panel #add-how input[name=agent]:checked", { state: "attached" });
      await page.waitForTimeout(300);
      const next = (await page.locator("#panel #add-ways").count()) ? "Where does it run?" : "The steps for";
      const after = await page.evaluate(() => {
        const f = document.activeElement, box = document.querySelector("#panel .mp-panel-box").getBoundingClientRect();
        const n = [...document.querySelectorAll("#panel #add-ways, #panel #agent-steps")][0], r = n && n.getBoundingClientRect();
        return { on: f && f.matches("input[name=agent]") ? f.value : "", label: n ? (n.getAttribute("aria-label") || n.innerText || "").slice(0, 40) : "", seen: !!r && r.height > 0 && r.top >= box.top - 1 && r.bottom <= box.bottom + 1 };
      });
      check(after.on === agent && after.seen && after.label.startsWith(next), `Add an agent, after picking ${agent}: expected ${next} in view and the focus on the pick: ${JSON.stringify(after)}`);
    }
    await context.close();
    continue;
  }

  await go(repo + "/merging");
  const bar = await page.evaluate(() => {
    const nav = document.querySelector(".appbar > nav"), of = [...nav.querySelectorAll("a")].map((a) => a.getBoundingClientRect());
    return { over: nav.scrollWidth - nav.clientWidth, small: of.filter((r) => r.width < 44 || r.height < 44).length, out: of.filter((r) => r.left < 0 || r.right > innerWidth).length, tabs: of.length };
  });
  check(bar.tabs === 6 && bar.over <= 0 && !bar.small && !bar.out, `the tabs don't all fit: ${JSON.stringify(bar)}`);

  // Behind an open panel the page is darker than it was, in both themes.
  await page.locator("#feature-speed").click();
  await page.waitForSelector("#panel:not([hidden])");
  const shade = await page.evaluate(() => {
    const light = (c) => { const n = c.match(/[\d.]+/g).map(Number); return n[0] * 0.21 + n[1] * 0.72 + n[2] * 0.07; };
    return { shade: light(getComputedStyle(document.getElementById("panel")).backgroundColor), page: light(getComputedStyle(document.body).backgroundColor) };
  });
  check(shade.shade < shade.page, `the shade lightens the page: ${JSON.stringify(shade)}`);

  const at = "**" + repo + "/panel/speed";
  for (const [what, answer, words] of [
    ["a refused press", (r) => r.fulfill({ status: 500, contentType: "text/plain", body: "Couldn't save it just now." }), "Couldn't save it just now."],
    ["a session that ended", (r) => r.fulfill({ status: 401, contentType: "text/plain", body: "Your session has ended. Sign in again." }), "Your session has ended. Sign in again."],
    ["no answer", (r) => r.abort(), "Mergepace didn't answer."],
  ]) {
    await page.route(at, (r) => (r.request().method() === "POST" ? answer(r) : r.continue()));
    await press();
    await page.waitForFunction((w) => (document.getElementById("panel-said")?.innerText || "").includes(w), words, { timeout: 5000 }).catch(() => {});
    const got = await said("#panel-said");
    check(got.text.startsWith(words) && got.focus && got.role && got.seen, `${what}: the panel says ${JSON.stringify(got)}`);
    check(await page.locator("#panel-said").count() === 1, `${what}: said more than once`);
    check(!(await page.locator("#session-alert").isVisible()) && !(await page.locator("#said").innerText()), `${what}: said behind the panel too`);
    await page.unroute(at);
  }

  // The next press is answered: the problem goes, and what was saved is read out.
  await page.locator("#panel input[type=radio]:not(:checked):not(:disabled)").first().check({ force: true });
  await press();
  await page.waitForSelector("#panel .ui-saved, #panel .ui-looser");
  if (await page.locator("#panel .ui-looser button").count()) await page.locator("#panel .ui-looser button").first().click();
  await page.waitForSelector("#panel .ui-saved");
  await page.waitForTimeout(100);
  const saved = await said(".ui-saved");
  check(saved.focus && saved.seen, `Saved isn't read out: ${JSON.stringify(saved)}`);
  check(!(await page.locator("#panel-said").count()), "the last problem stayed after a save");

  // Today's two controls, one name each, open their panels; what they did
  // shows on the page behind.
  await go(repo + "/today");
  check((await page.locator(".head-folds a").allInnerTexts()).join() === "Pause,Go away", "Today's controls: " + (await page.locator(".head-folds").innerText()));
  await page.locator("#pause-open").click();
  await page.waitForSelector("#panel h2");
  check((await page.locator("#panel h2").innerText()) === "Pause", "Pause opens another panel");
  await page.keyboard.press("Escape");
  check(await page.locator("#pause-open").evaluate((el) => el === document.activeElement), "closing Pause loses the keyboard");
  await page.locator("#pause-open").click();
  await page.waitForSelector("#panel input[name=until]");
  await press();
  await page.waitForSelector("#pause-block .pause-banner", { state: "attached" });
  check((await page.locator("#panel .mp-panel-actions button").innerText()) === "Resume", "paused, and the panel doesn't offer Resume");
  await press();
  await page.waitForSelector("#pause-open", { state: "attached" });
  await page.keyboard.press("Escape");
  await page.locator("#away-open").click();
  await page.waitForSelector("#panel input[name=date]");
  await press();
  await page.waitForSelector("#away-block .ui-notice", { state: "attached" });
  check((await page.locator("#panel .mp-panel-now").innerText()).includes("Away until"), "away, and the panel doesn't say it");
  await press(); // I'm back
  await page.waitForSelector("#away-open", { state: "attached" });
  await context.close();
}
await browser.close();
if (failures.length) {
  console.log(failures.join("\n"));
  process.exit(1);
}
console.log("panels say what a press did");
