// The newest merges in main's block, where the line ends (internal/web's
// TestMainMergesFitBrowser starts the site and runs this; see README.md): each
// title keeps room to read, whatever its time says ("2 minutes ago" or a full
// date), and nothing leaves the block.
//
// Input (environment): E2E_BASE, a site whose /dev/parts draws the block;
// E2E_CHANNEL and E2E_BROWSER as in phone.mjs; E2E_SHOTS, a folder for a
// picture of the block at each width.
import * as playwright from "playwright";

const failures = [], minTitle = 130;
const browser = await playwright[process.env.E2E_BROWSER || "chromium"].launch({ channel: process.env.E2E_CHANNEL || undefined });
for (const width of [320, 390, 899, 900, 1280]) {
  const page = await browser.newPage({ viewport: { width, height: 844 }, timezoneId: "America/Toronto" });
  await page.goto(process.env.E2E_BASE + "/dev/parts");
  await page.waitForLoadState("networkidle");
  const block = page.locator(".mp-main:has(li)").first();
  const rows = await block.evaluate((el) => {
    const box = el.getBoundingClientRect();
    return [...el.querySelectorAll("li")].map((li) => {
      const a = li.querySelector("a").getBoundingClientRect(), when = li.querySelector(":scope > span").getBoundingClientRect();
      return { text: li.innerText, title: Math.round(a.width), tall: Math.round(a.height), out: a.right > box.right || when.right > box.right || when.left < box.left };
    });
  });
  if (rows.length < 3) failures.push(`${width} px: expected 3 merges, got ${rows.length}`);
  for (const r of rows) {
    if (r.title < minTitle) failures.push(`${width} px: the title has ${r.title} px, under ${minTitle}: ${r.text}`);
    if (r.tall < 44) failures.push(`${width} px: the link is ${r.tall} px tall, under 44: ${r.text}`);
    if (r.out) failures.push(`${width} px: leaves main's block: ${r.text}`);
  }
  if (process.env.E2E_SHOTS) await block.screenshot({ path: `${process.env.E2E_SHOTS}/main-${width}.png` });
  await page.close();
}
await browser.close();
for (const f of failures) console.log(f);
process.exit(failures.length ? 1 : 0);
