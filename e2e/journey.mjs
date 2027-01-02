// A whole journey, as a new team walks it (internal/web's TestJourneyBrowser
// starts the sites and runs this; see README.md): sign in, the first run to
// done, then Add a task, an agent takes it, its pull request's tests pass, it
// merges, and Today and Work show each step. A second pass is someone who may
// only read: nothing that changes anything is on the pages.
//
// The agent and the code host are not in the browser: each step they take is
// a POST to E2E_STEPS + "/<step>", which the test answers by changing what the
// fake code host says.
//
// Input (environment): E2E_STEPS, the address that takes the steps;
// E2E_FIRST_BASE and E2E_FIRST_COOKIE, a site whose first run isn't done;
// E2E_BASE and E2E_COOKIE, a site with Mergepace's own task list and the
// person (an admin) signed in; E2E_READER_BASE and E2E_READER_COOKIE, the same
// with a person who may only read; E2E_SHOTS, the folder a failed step's
// screenshot goes to (default: the system's temporary folder); E2E_BROWSER
// and E2E_CHANNEL as in README.md.
import os from "node:os";
import path from "node:path";
import * as playwright from "playwright";

const env = process.env;
const shots = env.E2E_SHOTS || path.join(os.tmpdir(), "mergepace-journey");
const browser = await playwright[env.E2E_BROWSER || "chromium"].launch({ channel: env.E2E_CHANNEL || undefined });

const signedIn = async (base, cookies) => {
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  if (cookies) {
    await context.addCookies(cookies.split("; ").map((c) => {
      const i = c.indexOf("=");
      return { name: c.slice(0, i), value: c.slice(i + 1), url: base };
    }));
  }
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  page.on("pageerror", (e) => { throw new Error("script error on the page: " + e.message); });
  return page;
};

// The journey stops at the first step that fails, which it names, and keeps
// that step's screenshot.
let current = "start";
let page = null;
const step = async (name, run) => {
  current = name;
  console.log("step:", name);
  try {
    await run();
  } catch (e) {
    const file = path.join(shots, "journey-" + name.replace(/\W+/g, "-") + ".png");
    await page?.screenshot({ path: file, fullPage: true }).catch(() => {});
    console.log(`FAILED step "${name}": ${String(e.message).split("\n")[0]}\n  screenshot: ${file}`);
    await browser.close();
    process.exit(1);
  }
};

// The agent's or the code host's part of a step.
const happens = async (what) => {
  const r = await fetch(`${env.E2E_STEPS}/${encodeURIComponent(what)}`, { method: "POST" });
  if (!r.ok) throw new Error(`the test couldn't do "${what}": ${await r.text()}`);
};

// A page shows words: it is loaded again, as a person would, until they are
// there (a change reaches a page in moments, not at once).
const shows = async (base, route, ...words) => {
  const until = Date.now() + 20000;
  let text = "";
  for (;;) {
    await page.goto(base + route);
    await page.waitForLoadState("networkidle");
    text = (await page.locator("main").innerText()).replace(/\s+/g, " ");
    const lacking = words.filter((w) => !text.includes(w));
    if (!lacking.length) return;
    if (Date.now() > until) throw new Error(`${route} doesn't show ${lacking.map((w) => `"${w}"`).join(", ")}; it says: ${text.slice(0, 400)}`);
    await page.waitForTimeout(500);
  }
};

// The words in a column of Work's board.
const column = async (name) => page.locator(".mp-column", { has: page.locator("h2, h3", { hasText: name }) }).first().innerText();
const columnHas = async (name, word) => {
  const until = Date.now() + 20000;
  for (;;) {
    await page.goto(env.E2E_BASE + "/r/acme/app/tasks");
    await page.waitForLoadState("networkidle");
    const text = (await column(name)).replace(/\s+/g, " ");
    if (text.includes(word)) return;
    if (Date.now() > until) throw new Error(`Work's ${name} column lacks "${word}"; it says: ${text.slice(0, 300)}`);
    await page.waitForTimeout(500);
  }
};

// First run: install, connect an agent, pick how careful, turn it on.
page = await signedIn(env.E2E_FIRST_BASE, env.E2E_FIRST_COOKIE);
await step("first run: install", async () => {
  await page.goto(env.E2E_FIRST_BASE + "/");
  await page.waitForSelector("#first-run-title");
  await happens("install");
  await page.goto(env.E2E_FIRST_BASE + "/installed?setup_action=install&installation_id=7");
  await page.getByText("Mergepace is installed on acme/app.").waitFor();
  // The address is one that survives a reload (and Back): step 2 again.
  if (!page.url().includes("/start?repo=acme%2Fapp&step=agent")) throw new Error("after the install the address is " + page.url());
  await page.reload();
  await page.getByText("Step 2 of 4").waitFor();
});
await step("first run: say how the agents work", async () => {
  await page.getByText("How do your agents work today?").waitFor();
  await page.getByText("I want Mergepace to give them tasks").click();
  await page.locator("button", { hasText: "Continue" }).click();
  if (!page.url().includes("way=tasks")) throw new Error("the pick is not in the address: " + page.url());
});
await step("first run: connect an agent", async () => {
  await page.getByText("Waiting for your agent to connect…").waitFor();
  await happens("connect");
  await page.getByText("octo/builder-1 is connected.").waitFor({ timeout: 20000 }); // the screen checks by itself
});
await step("first run: pick how careful", async () => {
  await page.locator("button", { hasText: "Use this" }).click();
  await page.getByText("Step 4 of 4").waitFor();
  // The last screen is a true list with one button, not a tour.
  await page.getByText("Installed", { exact: true }).waitFor();
  await page.locator("button", { hasText: "Turn it on" }).or(page.getByText("It's on")).first().waitFor();
});
await step("first run: done", async () => {
  await happens("first task");
  await page.goto(env.E2E_FIRST_BASE + "/");
  if (await page.locator("#first-run").count()) throw new Error("the first run still shows after a first task was taken");
});

// A task, from added to merged.
page = await signedIn(env.E2E_BASE, env.E2E_COOKIE);
await step("add a task", async () => {
  await page.goto(env.E2E_BASE + "/r/acme/app/tasks");
  await page.locator("a", { hasText: "Add a task" }).click();
  await page.waitForSelector("#add-task");
  await page.locator("#add-title").fill("Add a footer");
  await page.locator("#add-paths").fill("docs/**");
  await page.locator("#add-task button", { hasText: "Add the task" }).click();
  await columnHas("Up next", "Add a footer");
});
await step("an agent takes it", async () => {
  await happens("agent");
  await columnHas("Working", "Add a footer");
  await shows(env.E2E_BASE, "/r/acme/app/today", "1 agent working");
});
await step("its pull request opens", async () => {
  await happens("pull request");
  await columnHas("Tests and review", "#42");
  await shows(env.E2E_BASE, "/r/acme/app/today", "#42");
});
await step("its tests pass", async () => {
  await happens("tests pass");
  await columnHas("Merging", "#42 · ready to merge");
  await shows(env.E2E_BASE, "/r/acme/app/today", "Next to merge");
});
await step("it merges", async () => {
  await happens("merge");
  await columnHas("Merged today", "#42");
  await shows(env.E2E_BASE, "/r/acme/app/today", "1 merged today");
});

// Someone who may only read.
page = await signedIn(env.E2E_READER_BASE, env.E2E_READER_COOKIE);
await step("a reader sees no button that changes anything", async () => {
  for (const route of ["/r/acme/app/today", "/r/acme/app/tasks"]) {
    await page.goto(env.E2E_READER_BASE + route);
    await page.waitForLoadState("networkidle");
    const found = await page.evaluate(() => {
      const out = [];
      // A form that writes, other than signing out, and the words that start one.
      for (const f of document.querySelectorAll("form")) {
        if ((f.method || "get").toLowerCase() !== "post") continue;
        const to = new URL(f.getAttribute("action") || "", location.href).pathname;
        if (/log-?out|sign-?out/.test(to)) continue;
        out.push("form to " + to);
      }
      for (const el of document.querySelectorAll("main a, main button")) {
        const words = el.innerText.trim().replace(/\s+/g, " ");
        if (/^(Add a task|Edit|Remove|Move up|Pause|Go away|Turn on)/.test(words)) out.push(`"${words}"`);
      }
      return out;
    });
    if (found.length) throw new Error(`${route} has what changes things for someone who may only read: ${found.join(", ")}`);
  }
  await shows(env.E2E_READER_BASE, "/r/acme/app/tasks", "Add a footer"); // and still sees the work
});

await browser.close();
console.log("journey: every step passed");
