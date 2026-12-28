// Refreshes and presses on Today (internal/web's TestRefreshKeepsStateBrowser
// starts the site and runs this; see README.md). A refresh keeps what a
// person did, and a press answers where they can see it, also when it fails.
//
// Input (environment): E2E_BASE, the site's address; E2E_COOKIE, the signed-in
// person's cookies; E2E_CHANNEL and E2E_SHOTS as in phone.mjs.
import * as playwright from "playwright";

const base = process.env.E2E_BASE;
const failures = [];
const check = (ok, what) => { if (!ok) failures.push(what); };

const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
for (const width of [390, 1280]) {
  const at = (what) => `${width} px: ${what}`;
  const context = await browser.newContext({ viewport: { width, height: 844 }, hasTouch: width === 390 });
  await context.addCookies(process.env.E2E_COOKIE.split("; ").map((c) => {
    const i = c.indexOf("=");
    return { name: c.slice(0, i), value: c.slice(i + 1), url: base };
  }));
  // The page's own stream of changes, so the test can send one.
  await context.addInitScript(() => {
    window.streams = [];
    window.EventSource = class extends EventSource { constructor(u) { super(u); window.streams.push(this); } };
  });
  const page = await context.newPage();
  page.on("pageerror", (e) => failures.push(at("script error: " + e.message)));
  const open = async (hash = "") => {
    await page.goto(base + "/r/acme/app/today" + hash);
    await page.waitForSelector("#needs-suggestions");
    // Today asks once when it opens: let that refresh end.
    await page.waitForTimeout(700);
  };
  // A refresh as an event makes one: #live asks again and is redrawn. One
  // sooner after a tap than 400 ms isn't drawn: it comes 600 ms later, in the
  // middle of whatever this does next.
  const refresh = async () => {
    await page.waitForTimeout(500);
    await page.evaluate(() => new Promise((done) => {
      const el = document.getElementById("live");
      el.addEventListener("htmx:afterRequest", () => setTimeout(done, 100), { once: true });
      htmx.trigger(el, "mp:changed");
    }));
  };
  const onScreen = (sel) => page.evaluate((s) => {
    const el = document.querySelector(s);
    if (!el) return false;
    const r = el.getBoundingClientRect();
    if (!r.width || r.top < 0 || r.bottom > innerHeight) return false;
    const hit = document.elementFromPoint(r.left + r.width / 2, r.top + Math.min(r.height / 2, 20));
    return !!hit && el.contains(hit);
  }, sel);
  const isOpen = (sel) => page.locator(sel).evaluate((d) => d.open);

  // The first page ever opened is drawn before the browser has named its time
  // zone: the line is asked for again at once, and never on the next pages.
  let lines = 0;
  page.on("request", (r) => { if (r.url().endsWith("/junction")) lines++; });
  await open();
  check(lines === 1, at(`the first page asked for the line ${lines} times, want 1`));
  lines = 0;

  // Folds, opened and closed by hand, and the page's own scroll.
  await open();
  check(lines === 0, at(`the next page asked for the line ${lines} times, want 0`));
  if (await page.locator("#needs-more").count()) {
    await page.locator("#needs-more > summary").click();
    await refresh();
    check(await isOpen("#needs-more"), at("a refresh closed “more need you”"));
    await page.locator("#needs-more > summary").click();
    await refresh();
    check(!(await isOpen("#needs-more")), at("a refresh opened a fold that was closed by hand"));
  }
  // Show opens an item, posts nothing, and closes the open one; a refresh
  // leaves them as they are.
  const items = page.locator(".today-need > details");
  if (await items.count() > 1) {
    const posts = [];
    const seen = (r) => { if (r.method() === "POST") posts.push(r.url()); };
    page.on("request", seen);
    await items.nth(1).locator(":scope > summary").click();
    await items.nth(1).evaluate((d) => { window.wasItem = d; });
    await refresh();
    check(await page.evaluate(() => !window.wasItem.isConnected), at("the refresh didn't redraw what needs you"));
    const now = await items.evaluateAll((all) => all.map((d) => d.open));
    check(now[1] && !now[0], at("a refresh changed which thing that needs you is open: " + now));
    check(!posts.length, at("opening a thing that needs you posted to " + posts));
    page.off("request", seen);
  } else failures.push(at("no second thing that needs you to open"));
  await page.locator("#right-now-lists > summary").click();
  await page.locator("#needs-suggestions > summary").click();
  await page.locator("#needs-suggestions details > summary").first().click();
  await page.evaluate(() => document.querySelector("#needs-suggestions > summary").focus());
  await page.evaluate(() => { window.wasFold = document.getElementById("needs-suggestions"); });
  await refresh();
  check(await page.evaluate(() => !window.wasFold.isConnected), at("the refresh didn't redraw the suggestions"));
  check(await isOpen("#right-now-lists"), at("a refresh closed the lists under Right now"));
  check(await isOpen("#needs-suggestions"), at("a refresh closed the suggestions"));
  check(await page.locator("#needs-suggestions details").first().evaluate((d) => d.open), at("a refresh closed a row's details"));
  check(await page.evaluate(() => document.activeElement?.parentElement?.id === "needs-suggestions"), at("a refresh dropped the focus"));

  // Text selected in a fold, to copy it by hand.
  // Each step finds the box and uses it in one go: a refresh of the page's own
  // can redraw it in between, and the step would act on the one that is gone.
  const copy = (step) => page.evaluate(`(${step})(document.querySelector("#live textarea[id^=copy-stuck]"))`);
  await copy((el) => {
    for (let d = el.closest("details"); d; d = d.parentElement.closest("details")) if (!d.open) d.querySelector("summary").click();
  });
  await copy((el) => { window.wasCopy = el; el.focus(); el.setSelectionRange(2, 9); });
  await refresh();
  check(await page.evaluate(() => !window.wasCopy.isConnected), at("the refresh didn't redraw the text to copy"));
  check(await copy((el) => el === document.activeElement && el.selectionStart === 2 && el.selectionEnd === 9), at("a refresh let go of selected text"));

  // A scroll right after a refresh was asked for, before it is drawn: the page
  // stays where the scroll put it, not where it was when the refresh began.
  await copy((el) => el.focus());
  const moved = await page.evaluate(() => new Promise((done) => {
    const el = document.getElementById("live");
    const field = document.activeElement;
    // Added after the page's own, so it runs once the page has measured.
    document.addEventListener("htmx:beforeSwap", () => {
      scrollBy(0, 150);
      window.scrolledTo = field.getBoundingClientRect().top;
    }, { once: true });
    el.addEventListener("htmx:afterRequest", () => setTimeout(done, 300), { once: true });
    htmx.trigger(el, "mp:changed");
  }));
  const wasAt = await page.evaluate(() => window.scrolledTo);
  const nowAt = await page.evaluate(() => (document.activeElement.getBoundingClientRect().top));
  check(Math.abs(nowAt - wasAt) < 20, at(`a refresh right after a scroll moved the page ${Math.round(nowAt - wasAt)} px`));

  // A press while a refresh lands: the tap still counts, once.
  let posts = 0;
  page.on("request", (r) => { if (r.method() === "POST" && r.url().endsWith("/apply")) posts++; });
  const turnOn = page.locator("#needs-suggestions button", { hasText: "Turn on" });
  const box = await page.evaluate(() => { // in one go, as above
    const el = [...document.querySelectorAll("#needs-suggestions button")].find((b) => b.textContent.includes("Turn on"));
    el.scrollIntoView({ block: "center", behavior: "instant" });
    const r = el.getBoundingClientRect();
    return { x: r.x, y: r.y, width: r.width, height: r.height };
  });
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down();
  await refresh();
  await page.mouse.up();
  await page.waitForTimeout(1200);
  check(posts === 1, at(`a press during a refresh was sent ${posts} times, want 1`));
  check(await onScreen("#proposal-note"), at("the question after Turn on isn't on screen"));
  await refresh();
  await refresh();
  if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/said-${width}.png` });
  check(await onScreen("#proposal-note"), at("a refresh took the question away"));
  check(await isOpen("#needs-suggestions"), at("the press closed the fold it was in"));

  // Keep closes the question and saves nothing.
  await page.locator("#said [data-said-close]").click();
  check((await page.locator("#proposal-note").count()) === 0, at("Keep didn't close the question"));

  // A press that fails says so.
  for (const [name, answer] of [
    ["an error", (r) => r.fulfill({ status: 500, contentType: "text/html", body: "<p>no</p>" })],
    ["a refusal in words", (r) => r.fulfill({ status: 409, contentType: "text/plain", body: "Someone else changed this." })],
    ["no answer", (r) => r.abort()],
  ]) {
    await page.route("**/apply", answer);
    await turnOn.click();
    await page.waitForTimeout(300);
    check(await onScreen("#said .error"), at(`nothing on screen after ${name}`));
    check(await turnOn.isEnabled(), at(`the button stays off after ${name}`));
    if (name === "a refusal in words") check((await page.locator("#said").innerText()).includes("Someone else changed this."), at("the refusal's words aren't shown"));
    await page.unroute("**/apply");
  }

  // An address with a #part scrolls there once, not on each refresh.
  await open("#waiting");
  await page.evaluate(() => scrollTo(0, document.body.scrollHeight));
  const y = await page.evaluate(() => scrollY);
  await refresh();
  check(Math.abs((await page.evaluate(() => scrollY)) - y) < 40, at("a refresh scrolled back to the address's part"));

  // A change while the tab is hidden asks nothing, and is asked for as soon
  // as the tab is shown again; without one, coming back asks nothing.
  const asks = [];
  page.on("request", (q) => { if (q.url().endsWith("/live")) asks.push(q); });
  const show = (visible) => page.evaluate((v) => {
    Object.defineProperty(document, "hidden", { configurable: true, get: () => !v });
    document.dispatchEvent(new Event("visibilitychange"));
  }, visible);
  const change = () => page.evaluate(() => window.streams.at(-1).dispatchEvent(new Event("changed")));
  const asked = (want, what) => {
    asks.length = 0;
    return async () => {
      await page.waitForTimeout(1500); // a burst of changes is asked for after 1 s
      check(asks.length === want, at(`${what}: asked ${asks.length} times, want ${want}`));
    };
  };
  await open();
  let done = asked(0, "a change in a hidden tab");
  await show(false);
  await change();
  await change();
  await done();
  done = asked(1, "back after a change");
  await show(true);
  await done();
  done = asked(0, "back with nothing new");
  await show(false);
  await show(true);
  await done();
  done = asked(1, "hidden right after a change, then back");
  await change();
  await show(false);
  await page.waitForTimeout(1200);
  await show(true);
  await done();

  // The last width says yes, so the change is saved: Undo stays too.
  if (width === 1280) {
    await page.locator("#needs-suggestions > summary").click().catch(() => {});
    if (!(await isOpen("#needs-suggestions"))) await page.locator("#needs-suggestions > summary").click();
    await turnOn.click();
    await page.locator("#proposal-note button", { hasText: "Let it do more" }).click();
    await page.waitForFunction(() => document.getElementById("said").innerText.includes("Saved"));
    await refresh();
    check(await onScreen("#proposal-note"), at("“Saved” with Undo isn't on screen after a refresh"));
    check((await page.locator("#said button", { hasText: "Undo" }).count()) === 1, at("no Undo after saving"));
  }
  await context.close();
}
await browser.close();
for (const f of failures) console.log(f);
console.log(failures.length ? `${failures.length} problems` : "All kept.");
process.exit(failures.length ? 1 : 0);
