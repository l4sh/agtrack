// Browser checks for the browse app's keyboard layer (docs/improvements-2026-12.md §6–§8):
// the command palette over the browse API, j/k/Enter, g-chords, one-step resolve with undo,
// and untrusted task titles in the palette. Run by TestBrowseKeyboardBrowser
// (browse_browser_test.go, -tags devui) against a real `agtrack serve` on a temporary
// database, with the page URL as argv[2]. Exits non-zero if any check failed.

const { chromium } = require(require.resolve("playwright", { paths: [process.env.AGTRACK_PW_DIR || "."] }));

const url = process.argv[2];
let failed = 0;
const check = (cond, msg) => {
  console.log((cond ? "ok   " : "FAIL ") + msg);
  if (!cond) failed++;
};

async function run(browser, width, scheme) {
  const tag = `${width}px ${scheme}:`;
  const ctx = await browser.newContext({ viewport: { width, height: 900 }, colorScheme: scheme });
  const page = await ctx.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.goto(url);
  await page.waitForFunction(() => !document.getElementById("app").hasAttribute("aria-busy"));

  // Palette: projects, tasks by title and by #id, notes.
  await page.keyboard.press("Control+k");
  const input = page.locator(".kb-input");
  check(await input.isVisible(), `${tag} Ctrl+K opens the palette`);
  const pal = await page.locator(".kb-palette").boundingBox();
  check(pal.x >= 0 && pal.x + pal.width <= width + 1, `${tag} the palette fits the screen`);
  await page.keyboard.type("@pagin");
  await page.waitForFunction(() => Array.from(document.querySelectorAll(".kb-opt .kb-label")).some((l) => l.textContent.includes("Paginate")));
  check((await page.locator(".kb-opt").first().locator(".kb-label").innerText()).includes("Paginate the order list"), `${tag} @ finds a task by title`);
  await page.keyboard.press("Enter");
  await page.waitForFunction(() => location.hash === "#/t/3");
  check(true, `${tag} Enter opens the task`);

  await page.keyboard.press("Control+k");
  await page.waitForFunction(() => document.activeElement && document.activeElement.classList.contains("kb-input"));
  await page.keyboard.type("#2");
  const offered = await page
    .waitForFunction(() => { const l = document.querySelector(".kb-opt .kb-label"); return l && l.textContent === "Go to task #2"; }, null, { timeout: 5000 })
    .then(() => true, () => false);
  check(offered, `${tag} #2 offers task 2`);
  await page.keyboard.press("Escape");

  await page.keyboard.press("Control+k");
  await page.keyboard.type("rate");
  await page.waitForFunction(() => Array.from(document.querySelectorAll(".kb-opt .kb-label")).some((l) => l.textContent.includes("<img")));
  check((await page.locator(".kb-palette img").count()) === 0 && !(await page.evaluate(() => window.__xss)), `${tag} a task title with <img onerror> is text in the palette`);
  await page.keyboard.press("Escape");
  check(!(await page.locator(".kb-palette").isVisible()), `${tag} Esc closes the palette`);

  await page.keyboard.press("Control+k");
  await page.waitForFunction(() => document.activeElement && document.activeElement.classList.contains("kb-input"));
  await page.keyboard.press("Control+k");
  await page.waitForTimeout(100);
  check(!(await page.locator(".kb-palette").isVisible()), `${tag} Ctrl+K in the palette closes it`);

  await page.keyboard.press("Control+k");
  await page.keyboard.type(">open notes");
  check((await page.locator(".kb-opt").first().locator(".kb-key").innerText()) === "g n", `${tag} a command row teaches its keys (g n)`);
  await page.keyboard.press("Escape");

  // g-chords and rows.
  await page.locator("body").focus();
  await page.keyboard.press("g");
  await page.keyboard.press("t");
  await page.waitForFunction(() => /^#\/p\/acme\/api/.test(location.hash));
  check(true, `${tag} g t goes to the current project's tasks`);
  await page.waitForSelector(".b-table tbody tr");
  await page.keyboard.press("g");
  await page.keyboard.press("p");
  await page.waitForFunction(() => location.hash === "#/c/acme");
  await page.waitForSelector(".b-tree-row");
  await page.keyboard.press("j");
  const row = await page.evaluate(() => document.activeElement.className);
  check(row.includes("b-tree-row"), `${tag} j focuses the first row (${row})`);
  await page.keyboard.press("Enter");
  await page.waitForFunction(() => /^#\/p\/acme\//.test(location.hash));
  check(true, `${tag} Enter opens the row`);
  await page.keyboard.press("g");
  await page.keyboard.press("n");
  await page.waitForFunction(() => location.hash === "#/notes");

  // One-step resolve with undo on a handoff (on its task: the open-notes list is read-only).
  await page.keyboard.press("Control+k");
  await page.keyboard.type("#1");
  await page.keyboard.press("Enter");
  await page.waitForFunction(() => location.hash === "#/t/1");
  const note = page.locator(".b-note", { hasText: "pick up the rotation step" });
  await note.waitFor();
  await note.getByRole("button", { name: "Resolve", exact: true }).click();
  const undo = page.locator("#toast .toast-action", { hasText: "Undo" });
  await undo.waitFor();
  check((await page.locator("#dialog:not([hidden])").count()) === 0, `${tag} Resolve opens no dialog`);
  await page.waitForFunction(() => Array.from(document.querySelectorAll(".b-note.is-resolved")).some((n) => n.textContent.includes("pick up the rotation step")));
  check(true, `${tag} the handoff is resolved at once`);
  await undo.click();
  await page.waitForFunction(() => Array.from(document.querySelectorAll(".b-note:not(.is-resolved)")).some((n) => n.textContent.includes("pick up the rotation step")));
  check(true, `${tag} Undo reopens it`);
  await note.getByRole("button", { name: "Resolve with note…" }).click();
  await page.waitForSelector("#dialog form");
  const ta = page.locator("#dialog textarea");
  check((await page.evaluate(() => document.activeElement.tagName)) === "TEXTAREA", `${tag} “with note…” opens the dialog with focus in it`);
  for (let i = 0; i < 6; i++) await page.keyboard.press("Tab");
  check(await page.evaluate(() => !!document.activeElement.closest("#dialog")), `${tag} Tab stays inside the dialog`);
  await ta.fill("done in #1");
  await page.keyboard.press("Control+Enter");
  await page.waitForSelector("#dialog", { state: "hidden" });
  check(await undo.isVisible(), `${tag} resolving with a note offers Undo too`);
  await undo.click();
  await page.waitForFunction(() => Array.from(document.querySelectorAll(".b-note:not(.is-resolved)")).some((n) => n.textContent.includes("pick up the rotation step")));

  // The token stays in the address and rides on links to the spec viewer:
  // reloads work, and no cookie is ever set.
  check(new URL(page.url()).searchParams.get("t") !== null, `${tag} the token stays in the address`);
  await page.goto(url + "#/p/acme/shop?tab=specs");
  const specLink = page.locator('a[href^="/s/"]').first();
  await specLink.waitFor();
  check((await specLink.getAttribute("href")).includes("?t="), `${tag} a spec link carries the token`);
  await specLink.click();
  await page.waitForFunction(() => document.getElementById("spec-title").textContent !== "Loading…");
  check(new URL(page.url()).searchParams.get("t") !== null, `${tag} the spec viewer keeps the token`);
  await page.reload();
  await page.waitForFunction(() => document.getElementById("spec-title").textContent !== "Loading…");
  check(true, `${tag} a reload of the spec viewer works`);
  check((await page.locator("#back-link").getAttribute("href")).includes("?t="), `${tag} the back link carries the token`);
  check((await ctx.cookies()).length === 0, `${tag} no cookie is set`);
  await page.goto(url);
  await page.waitForFunction(() => !document.getElementById("app").hasAttribute("aria-busy"));

  // The page proves the server holds its token without sending it.
  const tok = new URL(url).searchParams.get("t");
  const proofs = await page.evaluate(async (t) => {
    const m = await import("/assets/conn.js");
    return [await m.proveServer(t), await m.proveServer(t + "x")];
  }, tok);
  check(proofs[0] === true && proofs[1] === false, `${tag} proveServer tells our server from another (${proofs})`);

  if (width === 1280 && scheme === "light") {
    // Another service on the port after the stream drops: it never gets the token,
    // and the page reconnects once the real server answers again.
    const leaked = [];
    const p2 = await ctx.newPage();
    p2.on("request", (r) => {
      if (r.url().includes("/api/") && (r.headers()["x-agtrack-token"] || r.url().includes("t=" + tok)) && impostor) leaked.push(r.url());
    });
    let impostor = false;
    await p2.route("**/api/events**", (r) => r.abort());
    await p2.route("**/api/ping", (r) => r.fulfill({ status: 200, contentType: "application/json", body: '{"proof":"forged","pid":1}' }));
    await p2.goto(url);
    const stopped = await p2
      .waitForFunction(() => document.getElementById("conn").dataset.state === "stopped", null, { timeout: 8000 })
      .then(() => true, () => false);
    check(stopped, `${tag} a server that cannot prove the token is treated as stopped`);
    impostor = true;
    await p2.keyboard.press("g");
    await p2.keyboard.press("n");
    await p2.waitForTimeout(500);
    check(leaked.length === 0, `${tag} nothing carrying the token went to it` + (leaked.length ? ": " + leaked.join(", ") : ""));
    impostor = false;
    await p2.unroute("**/api/events**");
    await p2.unroute("**/api/ping");
    const back = await p2
      .waitForFunction(() => document.getElementById("conn").dataset.state === "live" && document.getElementById("stopped").hidden, null, { timeout: 10000 })
      .then(() => true, () => false);
    check(back, `${tag} the page reconnects once the real server answers`);
    await p2.close();
  }

  // Help and the switch.
  await page.locator("body").focus();
  await page.keyboard.press("?");
  check(await page.locator(".kb-help").isVisible(), `${tag} ? opens the help`);
  await page.keyboard.press("Escape");
  check(!(await page.locator(".kb-help").isVisible()), `${tag} Esc closes it`);
  check(errors.length === 0, `${tag} no page errors` + (errors.length ? ": " + errors.join("; ") : ""));
  await ctx.close();
}

(async () => {
  const browser = await chromium.launch(process.env.AGTRACK_CHROME ? { executablePath: process.env.AGTRACK_CHROME } : {});
  for (const [width, scheme] of [[1280, "light"], [1280, "dark"], [390, "light"], [390, "dark"]]) await run(browser, width, scheme);
  await browser.close();
  process.exit(failed ? 1 : 0);
})().catch((err) => {
  console.error(err);
  process.exit(2);
});
