// Make a workspace, invite by link and by email, and join (internal/web's
// TestWorkspaceInviteJoinBrowser starts the site and runs this; see
// README.md).
//
// Input (environment): E2E_BASE, the site; E2E_OWNER, E2E_CAT and E2E_BOB,
// each person's cookies; E2E_PHASE: "make" (the owner makes workspace
// Fabrikam with acme's code, makes an invite link that cat opens and joins
// with, and emails an invite to dan@example.com) or "join" (bob opens
// E2E_LINK, the link that email carries, and joins); E2E_CHANNEL and
// E2E_SHOTS as in phone.mjs.
import * as playwright from "playwright";

const base = process.env.E2E_BASE;
const failures = [];
const check = (ok, what) => { if (!ok) failures.push(what); };
const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
const as = async (cookies) => {
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  await context.addCookies(cookies.split("; ").map((c) => {
    const i = c.indexOf("=");
    return { name: c.slice(0, i), value: c.slice(i + 1), url: base };
  }));
  const page = await context.newPage();
  page.on("pageerror", (e) => check(false, "script error: " + e.message));
  return page;
};
const shot = async (page, name) => {
  if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/workspace-${name}.png`, fullPage: true });
};

// join opens an invite link and presses Join: the page then says so.
const join = async (who, link, name) => {
  const page = await as(who);
  await page.goto(link);
  const button = page.locator("#invite-join");
  await button.waitFor({ state: "visible" });
  await button.click();
  const done = page.locator("#invite-done");
  await done.waitFor({ state: "visible" });
  check((await done.textContent()).trim() !== "", `${name}: joining says nothing`);
  await shot(page, `joined-${name}`);
};

if (process.env.E2E_PHASE === "make") {
  const owner = await as(process.env.E2E_OWNER);
  // New workspace: its name, then where its code is: nothing is picked in
  // advance, and connecting acme shows what it changes first.
  await owner.goto(base + "/organizations/new");
  await owner.getByRole("textbox", { name: "Name" }).fill("Fabrikam");
  check(await owner.locator('input[name=code][value="skip"]').isChecked(), "New workspace: an account is picked in advance");
  await owner.locator('input[name=code][value="github.com:50"]').check();
  await shot(owner, "new");
  await owner.getByRole("button", { name: "Make workspace" }).click();
  await shot(owner, "ask");
  await Promise.all([owner.waitForURL(base + "/w/fabrikam"), owner.getByRole("button", { name: "Make and connect" }).click()]);
  check((await owner.textContent("body")).includes("Fabrikam"), "the new workspace's Home doesn't name it");

  // People: Invite someone, by link.
  await owner.goto(base + "/w/fabrikam/people?open=people");
  await Promise.all([owner.waitForLoadState("load"), owner.getByRole("button", { name: "Make an invite link" }).click()]);
  const link = await owner.locator("#invite-link").inputValue();
  check(link.startsWith(base + "/invite#mpi_"), `the invite link is ${link}`);
  await shot(owner, "link");

  // And by email.
  await owner.goto(base + "/w/fabrikam/people?open=people");
  await owner.locator("textarea[name=emails]").fill("dan@example.com");
  await Promise.all([owner.waitForLoadState("load"), owner.getByRole("button", { name: "Send", exact: true }).click()]);
  await owner.getByText("Invited dan@example.com.").waitFor();
  check(!(await owner.content()).includes("mpi_"), "the page shows the emailed link");
  await shot(owner, "emailed");

  await join(process.env.E2E_CAT, link, "cat");
} else {
  await join(process.env.E2E_BOB, process.env.E2E_LINK, "bob");
}

await browser.close();
if (failures.length) {
  console.log(failures.join("\n"));
  process.exit(1);
}
console.log("workspace: made, invited by link and by email, joined");
