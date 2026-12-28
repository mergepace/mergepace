// Adds something on Knowledge with the keyboard only, as a person would: a
// rule and a decision from the one box, and a file from the picker. Each is on
// the page after it. internal/web's TestKnowledgeAddBrowser starts the site
// and runs this; see README.md.
//
// Input (environment): E2E_BASE, the site's address; E2E_COOKIE, the
// person's cookies; E2E_BROWSER and E2E_CHANNEL as in README.md.
import * as playwright from "playwright";

const env = process.env;
const browser = await playwright[env.E2E_BROWSER || "chromium"].launch({ channel: env.E2E_CHANNEL || undefined });
const failures = [];

for (const width of [1280, 390]) {
  const context = await browser.newContext({ viewport: { width, height: 844 } });
  await context.addCookies(env.E2E_COOKIE.split("; ").map((c) => {
    const i = c.indexOf("=");
    return { name: c.slice(0, i), value: c.slice(i + 1), url: env.E2E_BASE };
  }));
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  page.on("pageerror", (e) => failures.push(`${width} px: script error: ${e.message}`));

  // Tab until the control with these words, value or name has the focus.
  const tabTo = async (what) => {
    for (let i = 0; i < 150; i++) {
      const on = await page.evaluate((what) => {
        const el = document.activeElement;
        return el !== document.body && [el.innerText?.trim(), el.name, el.value].includes(what);
      }, what);
      if (on) return;
      await page.keyboard.press("Tab");
    }
    throw new Error(`the keyboard never reaches "${what}"`);
  };
  const press = async (what, key = "Enter") => { await tabTo(what); await page.keyboard.press(key); };
  const say = async (text) => {
    await page.goto(env.E2E_BASE + "/r/acme/app/knowledge");
    await tabTo("text");
    await page.keyboard.type(text);
    await page.keyboard.press("Enter");
    await page.waitForSelector('#panel[data-panel="addrule"] textarea[name=text]');
  };
  const step = async (name, run) => {
    try { await run(); } catch (e) { failures.push(`${width} px: ${name}: ${String(e.message).split("\n")[0]}`); }
  };

  await step("a rule", async () => {
    await say(`Never put a password in the code at ${width}.`);
    await press("A rule for every change");
    await page.getByText("When the check fails").waitFor();
    await press("Add the rule");
    await page.waitForSelector("#panel .ui-saved");
    await page.keyboard.press("Escape");
    await page.locator("#section-house-rules", { hasText: `Never put a password in the code at ${width}` }).waitFor();
  });
  await step("a decision", async () => {
    await say(`We use Postgres at ${width}, not SQLite`);
    await press("A decision we made");
    await page.waitForSelector('#panel[data-panel="dec"] textarea[name=text]');
    await press("Record it");
    await page.locator("#panel .ui-rows, #panel .mp-panel-box ul", { hasText: `We use Postgres at ${width}` }).first().waitFor();
  });
  await step("a file", async () => {
    await page.goto(env.E2E_BASE + "/r/acme/app/knowledge");
    await press("Browse files and pages");
    const file = `document acme/app:docs/${width}.md`;
    await page.waitForSelector(`#panel input[value="${file}"]`);
    await press(file, "Space");
    await press("Add what is ticked");
    await page.waitForSelector("#panel .ui-saved");
    await page.locator("#panel .ui-row", { hasText: `${width}.md` }).first().waitFor();
  });
  await context.close();
}
await browser.close();
for (const f of failures) console.log(f);
console.log(failures.length ? `${failures.length} problems` : "Added with the keyboard.");
process.exit(failures.length ? 1 : 0);
