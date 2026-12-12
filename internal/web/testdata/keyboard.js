// Browser checks for the review viewer's keyboard layer, command palette, comment scopes and
// one-step resolve (docs/improvements-2026-12.md §5–§8). Run by TestKeyboardBrowser
// (devserver_test.go, -tags devui), which passes the page URL as argv[2]. Same requirements as
// the other scripts here: the `playwright` npm package through AGTRACK_PW_DIR, and
// AGTRACK_CHROME or Playwright's own Chromium. Exits non-zero if any check failed.
//
// Each check opens a fresh page (the fixture server keeps state across pages, so checks look
// only at what they create), at 1280 and 390 px wide, in light and dark colour schemes.

const { chromium } = require(require.resolve("playwright", { paths: [process.env.AGTRACK_PW_DIR || "."] }));

const url = process.argv[2];
let failed = 0;
const check = (cond, msg) => {
  console.log((cond ? "ok   " : "FAIL ") + msg);
  if (!cond) failed++;
};

async function openPage(browser, width, height, scheme, opts = {}) {
  const ctx = await browser.newContext({ viewport: { width, height }, colorScheme: scheme, acceptDownloads: true });
  const page = await ctx.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  if (opts.route) await page.route(opts.route.match, opts.route.handler);
  await page.goto(url);
  await page.waitForSelector("#section-tokens__rotation");
  await page.waitForFunction(() => !document.getElementById("app").hasAttribute("aria-busy"));
  // Count pointer input, so a keyboard-only walkthrough can prove it used none.
  await page.evaluate(() => {
    window.__pointer = 0;
    for (const t of ["pointerdown", "mousedown", "click"]) {
      document.addEventListener(t, (e) => {
        if (e.isTrusted && e.detail !== 0) window.__pointer++;
      }, true);
    }
  });
  return { ctx, page, errors };
}

const press = (page, key) => page.keyboard.press(key);
const active = (page) => page.evaluate(() => {
  const a = document.activeElement;
  return { tag: a.tagName, id: a.id, cls: a.className, section: a.dataset ? a.dataset.section : undefined, inDialog: !!a.closest('[role="dialog"]') };
});
const focusedSection = (page) => page.evaluate(() => {
  const s = document.querySelector(".section.is-kbd-focus");
  return s ? s.dataset.section : null;
});
const selectionText = (page) => page.evaluate(() => String(window.getSelection()));
const threadCount = (page) => page.locator("#notes-list .note-card").count();

// --- keyboard-only walkthrough --------------------------------------------------------------

async function walkthrough(browser, width, scheme) {
  const tag = `${width}px ${scheme}:`;
  const { ctx, page, errors } = await openPage(browser, width, 900, scheme);

  // Move to a section.
  await press(page, "Home");
  const first = await focusedSection(page);
  await press(page, "j");
  await press(page, "j");
  await press(page, "j");
  check((await focusedSection(page)) === "tokens__rotation" && first !== "tokens__rotation", `${tag} Home then j j j lands on 2.1 Rotation (from ${first})`);
  check((await active(page)).section === "tokens__rotation", `${tag} the focused section holds keyboard focus`);
  await press(page, "]");
  check((await focusedSection(page)) === "sessions", `${tag} ] jumps to the next top-level section`);
  await press(page, "[");
  check((await focusedSection(page)) === "tokens", `${tag} [ jumps back to the previous top-level section`);
  await press(page, "j");

  // Select text with v and grow it by word, sentence and block.
  await press(page, "v");
  const s0 = await selectionText(page);
  check(s0.trim().length > 0 && s0.length < 200, `${tag} v selects the first sentence (“${s0.slice(0, 40)}…”)`);
  await press(page, "ArrowRight");
  const s1 = await selectionText(page);
  await press(page, "Shift+ArrowRight");
  const s2 = await selectionText(page);
  await press(page, "ArrowLeft");
  const s3 = await selectionText(page);
  check(s1.length > s0.length && s2.length > s1.length && s3.length < s2.length, `${tag} → adds a word, Shift+→ a sentence, ← takes a word back (${s0.length}/${s1.length}/${s2.length}/${s3.length})`);
  // The section is one sentence: the extension ran into 3 Sessions; Shift+← comes back.
  await press(page, "Shift+ArrowLeft");
  check((await selectionText(page)) === s0, `${tag} Shift+← shrinks back to the sentence end`);

  // Comment on it.
  const before = await threadCount(page);
  await press(page, "c");
  await page.waitForSelector("#comment-dialog:not([hidden])");
  const chip = await page.locator('#comment-scope [role="radio"][aria-checked="true"]').innerText();
  check(chip === "Selected text", `${tag} c opens the comment dialog on the selection (${chip})`);
  check((await active(page)).id === "comment-body", `${tag} focus starts in the comment field`);
  for (let i = 0; i < 8; i++) await press(page, "Tab");
  check((await active(page)).inDialog, `${tag} Tab stays inside the dialog`);
  await page.locator("#comment-body").focus();
  await page.keyboard.type("keyboard comment " + tag);
  await press(page, "Control+Enter");
  await page.waitForSelector("#comment-dialog", { state: "hidden" });
  await page.waitForFunction((n) => document.querySelectorAll("#notes-list .note-card").length > n, before);
  check((await active(page)).section === "tokens__rotation", `${tag} focus returns to the section that opened the dialog`);

  // Thread navigation, reply, resolve, undo.
  const myCard = page.locator("#notes-list .note-card", { hasText: "keyboard comment " + tag });
  const myId = Number(await myCard.getAttribute("data-note-id"));
  for (let i = 0; i < 60; i++) { // every viewport run adds open threads
    const sel = await page.evaluate(() => Number((document.querySelector(".note-card.is-selected") || {}).dataset?.noteId));
    if (sel === myId) break;
    await press(page, "n");
  }
  check((await myCard.getAttribute("class")).includes("is-selected"), `${tag} n walks the open threads to the new one`);
  await press(page, "r");
  await page.waitForSelector(`#thread-${myId} .inline-form textarea`);
  check((await active(page)).tag === "TEXTAREA", `${tag} r opens a focused reply box`);
  await page.keyboard.type("a reply");
  await press(page, "Enter");
  await page.waitForSelector(`#thread-${myId} .reply`);
  check(await page.locator(`#thread-${myId} .reply`).first().isVisible(), `${tag} the reply is posted`);
  await page.evaluate(() => document.activeElement.blur());
  await press(page, "e");
  await page.waitForSelector(`#thread-${myId}.is-resolved`);
  check((await page.locator(`#thread-${myId}`).getAttribute("class")).includes("is-collapsed"), `${tag} e resolves at once and the card collapses`);
  check(await page.locator("#toast .toast-action", { hasText: "Undo" }).isVisible(), `${tag} the toast offers Undo`);
  await press(page, "u");
  await page.waitForSelector(`#thread-${myId}:not(.is-resolved)`);
  check(true, `${tag} u reopens the thread`);

  // Approve.
  await press(page, "a");
  await page.waitForSelector("#approve-dialog:not([hidden])");
  check((await active(page)).id === "approve-note", `${tag} a opens the approve dialog`);
  await page.keyboard.type("looks right");
  await press(page, "Control+Enter");
  await page.waitForSelector("#approve-dialog", { state: "hidden" });
  await page.waitForFunction(() => /approved r6/.test(document.getElementById("spec-approval").textContent));
  check(true, `${tag} Ctrl+Enter approves r6`);

  // Download.
  const dl = page.waitForEvent("download");
  await press(page, "d");
  const file = await dl;
  check(file.suggestedFilename() === "auth-r6.md", `${tag} d downloads ${file.suggestedFilename()}`);

  // Help, and the single-key switch.
  await press(page, "?");
  await page.waitForSelector(".kb-help");
  const help = page.locator(".kb-help");
  check(await help.isVisible(), `${tag} ? opens the keyboard help`);
  const box = await help.boundingBox();
  check(box.x >= 0 && box.x + box.width <= width + 1, `${tag} the help fits the screen`);
  const sw = page.locator(".kb-help input[role=switch]");
  await sw.focus();
  await press(page, "Space");
  check((await sw.getAttribute("aria-checked")) === "false", `${tag} the switch turns single keys off`);
  await press(page, "Escape");
  check(!(await help.isVisible()), `${tag} Esc closes the help`);
  const was = await focusedSection(page);
  await press(page, "j");
  check((await focusedSection(page)) === was, `${tag} with single keys off, j does nothing`);
  await press(page, "Control+k");
  check(await page.locator(".kb-palette").isVisible(), `${tag} with single keys off, Ctrl+K still opens the palette`);
  await press(page, "Escape");
  check(!(await page.locator(".kb-palette").isVisible()), `${tag} Esc closes the palette`);
  const stored = await page.evaluate(() => localStorage.getItem("agtrack.keys.single"));
  check(stored === "off", `${tag} the switch is kept in localStorage (${stored})`);
  await page.evaluate(() => localStorage.removeItem("agtrack.keys.single"));

  // Drawers on a phone, columns on a wide screen.
  await page.goto(url);
  await page.waitForSelector("#section-tokens__rotation");
  await press(page, "t");
  if (width < 1280) check(await page.locator("#app.rail-open").count() === 1, `${tag} t opens the threads drawer`);
  else check(!(await page.locator("#rail").isVisible()), `${tag} t hides the threads column`);
  await press(page, width < 1280 ? "Escape" : "t");
  await press(page, "o");
  if (width < 1280) check(await page.locator("#app.outline-open").count() === 1, `${tag} o opens the outline drawer`);
  else check(!(await page.locator("#outline").isVisible()), `${tag} o hides the outline column`);

  check((await page.evaluate(() => window.__pointer || 0)) === 0, `${tag} the walkthrough used no pointer events`);
  check(errors.length === 0, `${tag} no page errors` + (errors.length ? ": " + errors.join("; ") : ""));
  await ctx.close();
}

// --- palette ----------------------------------------------------------------------------------

async function palette(browser, width, scheme) {
  const tag = `${width}px ${scheme}:`;
  const { ctx, page, errors } = await openPage(browser, width, 900, scheme);
  await press(page, "Control+k");
  const input = page.locator(".kb-input");
  check((await input.getAttribute("role")) === "combobox" && (await active(page)).cls.includes("kb-input"), `${tag} the palette field is a focused combobox`);
  const pal = await page.locator(".kb-palette").boundingBox();
  check(pal.x >= 0 && pal.x + pal.width <= width + 1, `${tag} the palette fits the screen`);
  await page.keyboard.type("rotat");
  const firstOpt = page.locator(".kb-opt").first();
  check((await firstOpt.locator(".kb-label").innerText()).includes("Rotation"), `${tag} typing “rotat” ranks the Rotation section first`);
  check((await input.getAttribute("aria-activedescendant")) === (await firstOpt.getAttribute("id")), `${tag} aria-activedescendant names the active row`);
  await press(page, "ArrowDown");
  check((await page.locator(".kb-opt").nth(1).getAttribute("aria-selected")) === "true" || (await page.locator(".kb-opt").count()) === 1, `${tag} ↓ moves the active row`);
  await press(page, "ArrowUp");
  await press(page, "Enter");
  check(!(await page.locator(".kb-palette").isVisible()) && (await focusedSection(page)) === "tokens__rotation", `${tag} Enter goes to the section`);

  await press(page, "Control+k");
  await page.keyboard.type(">downl");
  const opts = await page.locator(".kb-opt .kb-kind").allInnerTexts();
  check(opts.length > 0 && opts.every((k) => /command/i.test(k)), `${tag} > keeps commands only`);
  check((await page.locator(".kb-opt").first().locator(".kb-key").innerText()) === "d", `${tag} a command row shows its key`);
  const dl = page.waitForEvent("download");
  await press(page, "Enter");
  check((await dl).suggestedFilename() === "auth-r6.md", `${tag} running “Download markdown” downloads it`);

  // In Diff View the revision on screen is the "to" side: downloading there
  // saves that revision, not the head.
  await page.locator('[data-view="diff"]').click();
  const toSel = page.locator('#diff-banner select[aria-label="Compare to revision"]');
  await toSel.waitFor();
  await toSel.selectOption("4");
  await page.waitForTimeout(200);
  await page.locator("body").focus();
  const dl2 = page.waitForEvent("download");
  await press(page, "d");
  check((await dl2).suggestedFilename() === "auth-r4.md", `${tag} d in Diff View downloads the revision shown (r4)`);
  await page.locator('[data-view="document"]').click();

  await press(page, "Control+k");
  await page.keyboard.type("#");
  const kinds = await page.locator(".kb-opt .kb-kind").allInnerTexts();
  check(kinds.length > 0 && kinds.every((k) => /section|thread/i.test(k)), `${tag} # keeps sections and threads`);
  check((await page.locator(".kb-opt").count()) <= 50, `${tag} at most 50 rows`);
  await page.keyboard.type("grace");
  await press(page, "Enter");
  check((await page.locator(".note-card.is-selected").count()) === 1, `${tag} choosing a thread opens it`);
  check(errors.length === 0, `${tag} no page errors` + (errors.length ? ": " + errors.join("; ") : ""));
  await ctx.close();
}

// --- comment scopes -------------------------------------------------------------------------

async function scopes(browser, width, scheme) {
  const tag = `${width}px ${scheme}:`;
  const { ctx, page, errors } = await openPage(browser, width, 900, scheme);

  // A selection from 2 Tokens into 2.1 Rotation is a range.
  await page.evaluate(() => {
    const text = (sel) => {
      const w = document.createTreeWalker(document.querySelector(sel), NodeFilter.SHOW_TEXT);
      for (let n = w.nextNode(); n; n = w.nextNode()) if (n.data.length > 12) return n;
      return null;
    };
    const r = document.createRange();
    r.setStart(text("#section-tokens .section-body p"), 0);
    r.setEnd(text("#section-tokens__rotation .section-body p"), 12);
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(r);
  });
  await page.waitForSelector("#comment-fab:not([hidden])");
  await page.locator("#comment-fab").click();
  await page.waitForSelector("#comment-dialog:not([hidden])");
  const chips = await page.locator("#comment-scope .scope-chip").allInnerTexts();
  check(chips.length === 2 && chips[0] === "§2 → §2.1" && chips[1] === "Whole spec", `${tag} a cross-section selection offers range → spec (${chips.join(" | ")})`);
  await page.locator("#comment-body").fill("range comment " + width + scheme);
  await page.locator("#comment-form button[type=submit]").click();
  const rangeCard = page.locator(".note-card", { hasText: "range comment " + width + scheme });
  await rangeCard.waitFor();
  check((await rangeCard.locator(".card-section").innerText()).includes("§2 → §2.1"), `${tag} the range card is labelled §2 → §2.1`);
  check((await page.locator("#section-tokens > .scope-gutter").count()) === 1 && (await page.locator("#section-tokens__rotation > .scope-gutter").count()) === 1, `${tag} both sections of the range carry a gutter mark`);

  // Whole spec, with Shift+C.
  await page.evaluate(() => window.getSelection().removeAllRanges());
  await page.locator("#canvas").focus();
  await press(page, "Shift+C");
  await page.waitForSelector("#comment-dialog:not([hidden])");
  check((await page.locator("#comment-scope .scope-chip").allInnerTexts()).join("|") === "Whole spec", `${tag} Shift+C offers the whole spec only`);
  check((await page.locator("#comment-title").innerText()) === "Comment on the whole spec", `${tag} the dialog says so`);
  await page.locator("#comment-body").fill("whole spec " + width + scheme);
  await press(page, "Control+Enter");
  const specCard = page.locator(".note-card", { hasText: "whole spec " + width + scheme });
  await specCard.waitFor();
  check((await specCard.locator(".card-section").innerText()).includes("Whole spec"), `${tag} the card says Whole spec`);
  const firstCard = page.locator("#notes-list .note-card").first();
  check((await firstCard.getAttribute("data-scope")) === "spec", `${tag} whole-spec threads list first`);

  // Section, widened to subtree with the arrow keys.
  await page.locator("#section-tokens").focus();
  await press(page, "c");
  await page.waitForSelector("#comment-dialog:not([hidden])");
  check((await page.locator("#comment-scope .scope-chip").allInnerTexts()).join("|") === "§2|§2 and below|Whole spec", `${tag} c with no selection offers section → subtree → spec`);
  await page.locator('#comment-scope [aria-checked="true"]').focus();
  await press(page, "ArrowRight");
  check((await page.locator('#comment-scope [aria-checked="true"]').innerText()) === "§2 and below", `${tag} → widens the scope chip`);
  await page.locator("#comment-body").fill("subtree " + width + scheme);
  await press(page, "Control+Enter");
  const subCard = page.locator(".note-card", { hasText: "subtree " + width + scheme });
  await subCard.waitFor();
  check((await subCard.locator(".card-section").innerText()).includes("and below"), `${tag} the subtree card says “and below”`);
  check(errors.length === 0, `${tag} no page errors` + (errors.length ? ": " + errors.join("; ") : ""));
  await ctx.close();
}

// --- one-step resolve with undo (pointer) -------------------------------------------------------

async function resolveUndo(browser, width, scheme) {
  const tag = `${width}px ${scheme}:`;
  const { ctx, page, errors } = await openPage(browser, width, 900, scheme);
  if (width < 1280) await page.locator("#btn-rail").click();
  const card = page.locator("#notes-list .note-card:not(.is-resolved)").first();
  const id = await card.getAttribute("data-note-id");
  await card.locator(".card-foot .resolve-btn").click();
  await page.waitForSelector(`#thread-${id}.is-resolved`);
  check((await page.locator(".resolve-form").count()) === 0, `${tag} Resolve asks for nothing`);
  check((await page.locator(`#thread-${id}`).getAttribute("class")).includes("is-collapsed"), `${tag} the card collapses`);
  await page.locator("#toast .toast-action", { hasText: "Undo" }).click();
  await page.waitForSelector(`#thread-${id}:not(.is-resolved)`);
  check(true, `${tag} Undo reopens it`);
  await page.locator(`#thread-${id} .resolve-note-btn`).click();
  check(await page.locator(`#thread-${id} .resolve-form textarea`).isVisible(), `${tag} “with note…” opens the rationale box`);
  check(errors.length === 0, `${tag} no page errors` + (errors.length ? ": " + errors.join("; ") : ""));
  await ctx.close();
}

// --- untrusted text in the palette and on cards -------------------------------------------------

async function xss(browser, width, scheme) {
  const tag = `${width}px ${scheme}:`;
  const evil = '<img src=x onerror="window.__xss=1">Evil';
  const { ctx, page, errors } = await openPage(browser, width, 900, scheme, {
    route: {
      match: (u) => /\/api\/spec\/[^/]+$/.test(new URL(u).pathname),
      handler: async (route) => {
        const res = await route.fetch();
        const doc = await res.json();
        const sec = doc.sections.find((s) => s.slug === "overview");
        sec.heading = evil;
        doc.notes.push({ id: 9001, section: "overview", anchor: "overview", scope: "subtree", span: null, orphaned: false, kind: "question", body: evil, actor: "web:dev", created_at: "2026-12-01T10:00:00Z", quote: null, quote_ok: null, parent_id: null, resolved_at: null, resolved_by: null, released: false });
        await route.fulfill({ response: res, json: doc });
      },
    },
  });
  const card = page.locator("#thread-9001");
  await card.waitFor({ state: "attached" });
  check((await card.locator(".card-section").textContent()).includes("<img"), `${tag} a heading with <img onerror> is text on the card`);
  check((await card.locator("img").count()) === 0, `${tag} no img element on the card`);
  await press(page, "Control+k");
  await page.keyboard.type("evil");
  await page.waitForSelector(".kb-opt");
  const labels = await page.locator(".kb-opt .kb-label").allInnerTexts();
  check(labels.some((l) => l.includes("<img")), `${tag} the palette shows the heading as text`);
  check((await page.locator(".kb-palette img").count()) === 0, `${tag} no img element in the palette`);
  check(!(await page.evaluate(() => window.__xss)), `${tag} no script ran`);
  check(errors.length === 0, `${tag} no page errors` + (errors.length ? ": " + errors.join("; ") : ""));
  await ctx.close();
}

// --- lost connection: no token to a server that cannot prove it holds it ----------------------

async function impostor(browser) {
  const tag = "1280px light:";
  const tok = new URL(url).searchParams.get("t");
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  const page = await ctx.newPage();
  let armed = false;
  const leaked = [];
  page.on("request", (r) => {
    if (armed && r.url().includes("/api/") && (r.headers()["x-agtrack-token"] || r.url().includes("t=" + tok))) leaked.push(r.url());
  });
  let pings = 0;
  await page.route("**/api/events**", (r) => r.abort());
  await page.route("**/api/ping", (r) => {
    pings++;
    r.fulfill({ status: 200, contentType: "application/json", body: '{"proof":"forged","pid":1}' });
  });
  await page.goto(url);
  await page.waitForSelector("#section-tokens__rotation");
  await page.waitForFunction(() => !document.getElementById("app").hasAttribute("aria-busy"));
  const probed = await page.waitForFunction(() => true, null, { timeout: 100 }).then(async () => {
    for (let i = 0; i < 40 && pings === 0; i++) await page.waitForTimeout(100);
    return pings > 0;
  });
  check(probed, `${tag} after the stream drops the page challenges the server`);
  armed = true;
  await press(page, "d");
  await press(page, "r");
  await page.waitForTimeout(500);
  check(leaked.length === 0, `${tag} nothing carrying the token went to a server that failed the challenge` + (leaked.length ? ": " + leaked.join(", ") : ""));
  armed = false;
  await page.unroute("**/api/events**");
  await page.unroute("**/api/ping");
  const back = await page
    .waitForRequest((r) => r.url().includes("/api/events"), { timeout: 10000 })
    .then(() => true, () => false);
  check(back, `${tag} the page reconnects once the real server answers`);
  await ctx.close();
}

(async () => {
  const browser = await chromium.launch(process.env.AGTRACK_CHROME ? { executablePath: process.env.AGTRACK_CHROME } : {});
  // The full matrix the spec asks for: 1280 and 390 px, light and dark.
  for (const [width, scheme] of [
    [1280, "light"],
    [1280, "dark"],
    [390, "light"],
    [390, "dark"],
  ]) {
    await walkthrough(browser, width, scheme);
    await palette(browser, width, scheme);
    await scopes(browser, width, scheme);
    await resolveUndo(browser, width, scheme);
    await xss(browser, width, scheme);
  }
  await impostor(browser);
  await browser.close();
  process.exit(failed ? 1 : 0);
})().catch((err) => {
  console.error(err);
  process.exit(2);
});
