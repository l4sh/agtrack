// agtrack keyboard layer, shared by the spec viewer (app.js) and the browse app (browse.js):
// the command palette, the keyboard help overlay with its single-key switch, a modal stack
// that traps focus and closes the topmost layer on Esc, and the fuzzy ranking the palette uses.
//
// Security invariant (as in app.js and browse.js): every label, heading, title and note body
// that reaches the DOM here is untrusted text and goes through textContent, never innerHTML.

const SINGLE_KEY = "agtrack.keys.single"; // "off" turns single-key shortcuts off (WCAG 2.1.4)
const RECENT_KEY = "agtrack.palette.recent";
const RECENT_MAX = 20;
const MAX_ROWS = 50;

/** el("div", {class, text, on: {click}, data: {k: v}, ...attrs}, ...children) — text-only builder. */
function el(tag, attrs, ...children) {
  const node = document.createElement(tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v == null || v === false) continue;
      if (k === "class") node.className = v;
      else if (k === "text") node.textContent = v;
      else if (k === "on") for (const [ev, fn] of Object.entries(v)) node.addEventListener(ev, fn);
      else if (k === "data") for (const [dk, dv] of Object.entries(v)) node.dataset[dk] = String(dv);
      else node.setAttribute(k, v === true ? "" : String(v));
    }
  }
  for (const c of children.flat()) {
    if (c == null || c === false) continue;
    node.appendChild(typeof c === "string" ? document.createTextNode(c) : c);
  }
  return node;
}

function storageGet(key) {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}

function storageSet(key, value) {
  try {
    localStorage.setItem(key, value);
  } catch {
    /* private mode or blocked storage: the preference lasts for this page only */
  }
}

let singleKeysMemo = storageGet(SINGLE_KEY) !== "off";

/** Whether single-key shortcuts are on. Modifier shortcuts and the palette always are. */
export function singleKeysOn() {
  return singleKeysMemo;
}

export function setSingleKeys(on) {
  singleKeysMemo = !!on;
  storageSet(SINGLE_KEY, on ? "on" : "off");
}

/** True while the user is typing in a field, where single keys must type. */
export function isTyping() {
  const a = document.activeElement;
  return !!a && (a.tagName === "INPUT" || a.tagName === "TEXTAREA" || a.tagName === "SELECT" || a.isContentEditable);
}

/** The platform's palette chord, for labels. */
export const MOD = /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent) ? "⌘" : "Ctrl";

// ---------------------------------------------------------------------------
// Modal stack: focus trap, Esc closes the topmost, focus returns to the opener
// ---------------------------------------------------------------------------

const FOCUSABLE =
  'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

function focusables(root) {
  return Array.from(root.querySelectorAll(FOCUSABLE)).filter((n) => !n.closest("[hidden]") && n.getClientRects().length > 0);
}

const modals = [];

/**
 * pushModal registers an open dialog: Tab stays inside it, Esc calls onEscape, and popModal
 * later returns focus to whatever had it when the dialog opened (or to opts.returnTo).
 */
export function pushModal(root, opts = {}) {
  popModal(root, false);
  // Never return focus into the dialog itself (its field may still hold focus
  // from the last time it was open).
  let returnTo = opts.returnTo || document.activeElement;
  if (returnTo && root.contains(returnTo)) returnTo = null;
  modals.push({ root, onEscape: opts.onEscape, returnTo });
}

/** popModal unregisters a dialog and (by default) returns focus to its opener. */
export function popModal(root, restore = true) {
  const i = modals.findIndex((m) => m.root === root);
  if (i < 0) return;
  const [m] = modals.splice(i, 1);
  if (restore && m.returnTo && m.returnTo.isConnected && typeof m.returnTo.focus === "function") {
    m.returnTo.focus({ preventScroll: true });
  }
  // A closed dialog must not keep the focus (the opener may no longer take
  // it): keys would go to a hidden field and count as typing.
  if (root.contains(document.activeElement)) document.activeElement.blur();
}

/** Whether any registered dialog is open. */
export function modalOpen() {
  return modals.length > 0;
}

document.addEventListener(
  "keydown",
  (ev) => {
    const top = modals[modals.length - 1];
    if (!top) return;
    if (ev.key === "Escape" && top.onEscape) {
      ev.preventDefault();
      ev.stopImmediatePropagation();
      top.onEscape();
      return;
    }
    if (ev.key !== "Tab") return;
    const f = focusables(top.root);
    if (!f.length) {
      ev.preventDefault();
      return;
    }
    const first = f[0];
    const last = f[f.length - 1];
    const a = document.activeElement;
    if (ev.shiftKey && (a === first || !top.root.contains(a))) {
      ev.preventDefault();
      last.focus();
    } else if (!ev.shiftKey && (a === last || !top.root.contains(a))) {
      ev.preventDefault();
      first.focus();
    }
  },
  true
);

// ---------------------------------------------------------------------------
// Fuzzy ranking: subsequence match, scored on word starts and runs
// ---------------------------------------------------------------------------

const WORD_BREAK = /[\s\-_/#.:§()[\]@>→,'"“”]/;

/** fuzzyScore ranks text against a lowercase query; -1 when it is not a subsequence. */
export function fuzzyScore(query, text) {
  const q = query.replace(/\s+/g, "");
  if (!q) return 0;
  const t = String(text || "").toLowerCase();
  if (!t) return -1;
  let score = 0;
  let from = 0;
  let prev = -2;
  for (const ch of q) {
    let i = t.indexOf(ch, from);
    if (i < 0) return -1;
    // Prefer an occurrence at a word start a little further on.
    const atStart = (j) => j === 0 || WORD_BREAK.test(t[j - 1]);
    if (!atStart(i) && i !== prev + 1) {
      for (let j = t.indexOf(ch, i + 1); j >= 0 && j < i + 24; j = t.indexOf(ch, j + 1)) {
        if (atStart(j)) {
          i = j;
          break;
        }
      }
    }
    score += 1 + (atStart(i) ? 8 : 0) + (i === prev + 1 ? 5 : 0);
    prev = i;
    from = i + 1;
  }
  if (t.startsWith(q)) score += 12;
  else if (t.includes(q)) score += 6;
  return score - t.length * 0.02;
}

function recentIds() {
  try {
    const v = JSON.parse(storageGet(RECENT_KEY) || "[]");
    return Array.isArray(v) ? v.filter((x) => typeof x === "string").slice(0, RECENT_MAX) : [];
  } catch {
    return [];
  }
}

function noteRecent(id) {
  const ids = recentIds().filter((x) => x !== id);
  ids.unshift(id);
  storageSet(RECENT_KEY, JSON.stringify(ids.slice(0, RECENT_MAX)));
}

const PREFIX_GROUP = { ">": "command", "#": "doc", "@": "work" };
const KIND_LABEL = {
  command: "Command",
  section: "Section",
  thread: "Thread",
  task: "Task",
  project: "Project",
  spec: "Spec",
  note: "Note",
  rule: "Rule",
  context: "Context",
};

/**
 * rank filters and orders palette entries for the typed text. A leading > keeps commands,
 * # keeps sections and threads (group "doc"), @ keeps tasks and projects (group "work").
 * Without a query, recently used entries come first. At most MAX_ROWS are returned.
 */
export function rank(entries, raw) {
  let text = raw.trimStart();
  let group = null;
  if (text && PREFIX_GROUP[text[0]]) {
    group = PREFIX_GROUP[text[0]];
    text = text.slice(1);
  }
  const q = text.trim().toLowerCase();
  const recent = recentIds();
  const boost = (id) => {
    const i = recent.indexOf(id);
    return i < 0 ? 0 : RECENT_MAX - i;
  };
  const pool = entries.filter((e) => !group || e.group === group || e.group === "any");
  const scored = [];
  for (const e of pool) {
    let s;
    if (!q) s = boost(e.id) * 10;
    else {
      const a = fuzzyScore(q, e.label);
      const b = fuzzyScore(q, (e.match || "") + " " + e.label + " " + (e.detail || ""));
      s = Math.max(a, b >= 0 ? b - 3 : -1);
      if (s < 0) continue;
      s += boost(e.id);
    }
    scored.push({ e, s, i: scored.length });
  }
  scored.sort((x, y) => y.s - x.s || x.i - y.i);
  return scored.slice(0, MAX_ROWS).map((x) => x.e);
}

// ---------------------------------------------------------------------------
// Command palette
// ---------------------------------------------------------------------------

let paletteSeq = 0;

/**
 * createPalette({load}) builds the palette once. load() returns (or resolves to) the entries
 * available right now: {id, kind, group: "command"|"doc"|"work"|"any", label, detail?, key?, match?, run()}.
 * load(more) may also call more(entries) later, as data arrives. opts.dynamic(text) returns
 * entries computed from the typed text.
 */
export function createPalette(opts) {
  const uid = "kb-pal-" + ++paletteSeq;
  const input = el("input", {
    class: "kb-input",
    type: "text",
    role: "combobox",
    "aria-expanded": "true",
    "aria-controls": uid + "-list",
    "aria-autocomplete": "list",
    "aria-label": "Search commands, sections and threads",
    placeholder: opts.placeholder || "Type a command or search…",
    autocomplete: "off",
    spellcheck: "false",
  });
  const list = el("ul", { class: "kb-list", id: uid + "-list", role: "listbox", "aria-label": "Results" });
  const empty = el("p", { class: "kb-empty", hidden: true }, "No matches.");
  const foot = el(
    "div",
    { class: "kb-foot" },
    el("span", null, el("kbd", null, "↑"), el("kbd", null, "↓"), " move"),
    el("span", null, el("kbd", null, "Enter"), " run"),
    el("span", null, el("kbd", null, "Esc"), " close"),
    el("span", { class: "kb-foot-prefix" }, el("kbd", null, ">"), " commands ", el("kbd", null, "#"), " " + (opts.docLabel || "sections, threads") + " ", el("kbd", null, "@"), " " + (opts.workLabel || "tasks, projects"))
  );
  const box = el("div", { class: "kb-palette", role: "dialog", "aria-modal": "true", "aria-label": "Command palette" }, input, list, empty, foot);
  const backdrop = el("div", { class: "kb-backdrop kb-backdrop-top", hidden: true }, box);
  document.body.appendChild(backdrop);

  let entries = [];
  let shown = [];
  let active = 0;
  let loadSeq = 0;

  function setActive(i) {
    if (!shown.length) {
      input.removeAttribute("aria-activedescendant");
      return;
    }
    active = (i + shown.length) % shown.length;
    for (const li of list.children) {
      const on = Number(li.dataset.i) === active;
      li.setAttribute("aria-selected", String(on));
      li.classList.toggle("is-active", on);
      if (on) {
        input.setAttribute("aria-activedescendant", li.id);
        li.scrollIntoView({ block: "nearest" });
      }
    }
  }

  function renderList() {
    // opts.dynamic(text) adds entries computed from what was typed (browse: "#123" → task 123).
    shown = rank(opts.dynamic ? entries.concat(opts.dynamic(input.value) || []) : entries, input.value);
    list.textContent = "";
    shown.forEach((e, i) => {
      const li = el(
        "li",
        { class: "kb-opt", role: "option", id: uid + "-opt-" + i, "aria-selected": "false", data: { i } },
        el("span", { class: "kb-kind kb-kind-" + e.kind }, KIND_LABEL[e.kind] || e.kind),
        el("span", { class: "kb-label" }, e.label),
        e.detail ? el("span", { class: "kb-detail" }, e.detail) : null,
        e.key ? el("kbd", { class: "kb-key" }, e.key) : null
      );
      li.addEventListener("mousemove", () => {
        if (active !== i) setActive(i);
      });
      li.addEventListener("mousedown", (ev) => ev.preventDefault()); // keep focus in the field
      li.addEventListener("click", () => runAt(i));
      list.appendChild(li);
    });
    empty.hidden = shown.length > 0 || !input.value.trim();
    setActive(0);
  }

  function runAt(i) {
    const e = shown[i];
    if (!e) return;
    noteRecent(e.id);
    close(false);
    // The palette is gone before the command runs, so a command that opens a dialog keeps it.
    Promise.resolve()
      .then(() => e.run())
      .catch((err) => opts.onError && opts.onError(err));
  }

  input.addEventListener("input", renderList);
  input.addEventListener("keydown", (ev) => {
    if (ev.key === "ArrowDown") {
      ev.preventDefault();
      setActive(active + 1);
    } else if (ev.key === "ArrowUp") {
      ev.preventDefault();
      setActive(active - 1);
    } else if (ev.key === "Enter" && !ev.isComposing) {
      ev.preventDefault();
      runAt(active);
    } else if ((ev.metaKey || ev.ctrlKey) && (ev.key === "k" || ev.key === "K") && !backdrop.hidden) {
      // Closing here, the event must not reach the page's own Ctrl+K toggle,
      // which would reopen the palette. Only while it is open: focus can stay
      // on the hidden field after a command ran, and then Ctrl+K must open it.
      ev.preventDefault();
      ev.stopPropagation();
      close();
    }
  });
  backdrop.addEventListener("mousedown", (ev) => {
    if (ev.target === backdrop) close();
  });

  async function open(initial) {
    if (!backdrop.hidden) {
      input.focus();
      return;
    }
    pushModal(backdrop, { onEscape: () => close() });
    backdrop.hidden = false;
    input.value = initial || "";
    entries = [];
    list.textContent = "";
    empty.hidden = true;
    input.focus();
    const seq = ++loadSeq;
    try {
      const first = await opts.load((more) => {
        // Late data (browse mode loads lists from the API) merges in while the palette is open.
        if (seq !== loadSeq || backdrop.hidden) return;
        entries = entries.concat(more);
        renderList();
      });
      if (seq !== loadSeq) return;
      entries = entries.concat(first || []);
    } catch (err) {
      if (opts.onError) opts.onError(err);
    }
    renderList();
  }

  function close(restore = true) {
    if (backdrop.hidden) return;
    loadSeq++;
    backdrop.hidden = true;
    popModal(backdrop, restore);
  }

  return { open, close, isOpen: () => !backdrop.hidden, toggle: () => (backdrop.hidden ? open() : close()) };
}

// ---------------------------------------------------------------------------
// Keyboard help overlay
// ---------------------------------------------------------------------------

/**
 * createHelp({groups: [{title, keys: [[["j", "k"], "next / previous section"], …]}]}) builds the
 * help overlay: every shortcut, the palette chord, and the switch for single-key shortcuts.
 */
export function createHelp(opts) {
  const titleId = "kb-help-title-" + ++paletteSeq;
  const sw = el("input", { type: "checkbox", role: "switch", class: "kb-switch-input", id: titleId + "-sw" });
  const swState = el("span", { class: "kb-switch-state" });
  const syncSwitch = () => {
    sw.checked = singleKeysOn();
    sw.setAttribute("aria-checked", String(sw.checked));
    swState.textContent = sw.checked ? "on" : "off";
  };
  sw.addEventListener("change", () => {
    setSingleKeys(sw.checked);
    syncSwitch();
    if (opts.onSwitch) opts.onSwitch(sw.checked);
  });
  const groups = el("div", { class: "kb-help-groups" });
  for (const g of opts.groups) {
    const dl = el("dl", { class: "kb-help-list" });
    for (const [keys, desc] of g.keys) {
      const dt = el("dt");
      keys.forEach((k, i) => {
        if (i) dt.appendChild(document.createTextNode(" "));
        dt.appendChild(el("kbd", null, k));
      });
      dl.appendChild(dt);
      dl.appendChild(el("dd", null, desc));
    }
    groups.appendChild(el("section", { class: "kb-help-group" }, el("h3", null, g.title), dl));
  }
  const closeBtn = el("button", { type: "button", class: "kb-close", "aria-label": "Close keyboard help", on: { click: () => close() } }, "×");
  const box = el(
    "div",
    { class: "kb-help", role: "dialog", "aria-modal": "true", "aria-labelledby": titleId },
    el("div", { class: "kb-help-head" }, el("h2", { id: titleId }, "Keyboard shortcuts"), closeBtn),
    el(
      "label",
      { class: "kb-switch", for: titleId + "-sw" },
      sw,
      el("span", { class: "kb-switch-track", "aria-hidden": "true" }),
      el("span", null, "Single-key shortcuts "),
      swState,
      el("span", { class: "kb-switch-note" }, `${MOD}+K, Esc and ${MOD}+Enter stay on.`)
    ),
    groups
  );
  const backdrop = el("div", { class: "kb-backdrop", hidden: true }, box);
  backdrop.addEventListener("mousedown", (ev) => {
    if (ev.target === backdrop) close();
  });
  document.body.appendChild(backdrop);

  function open() {
    if (!backdrop.hidden) return;
    syncSwitch();
    pushModal(backdrop, { onEscape: () => close() });
    backdrop.hidden = false;
    closeBtn.focus();
  }
  function close() {
    if (backdrop.hidden) return;
    backdrop.hidden = true;
    popModal(backdrop);
  }
  return { open, close, isOpen: () => !backdrop.hidden, toggle: () => (backdrop.hidden ? open() : close()) };
}

/**
 * radioGroup wires arrow keys on a set of role="radio" buttons: arrows move and select,
 * the selected chip is the only tab stop.
 */
export function radioGroup(container, onSelect) {
  container.addEventListener("keydown", (ev) => {
    const radios = Array.from(container.querySelectorAll('[role="radio"]:not([disabled])'));
    const i = radios.indexOf(document.activeElement);
    if (i < 0) return;
    let j = -1;
    if (ev.key === "ArrowRight" || ev.key === "ArrowDown") j = (i + 1) % radios.length;
    else if (ev.key === "ArrowLeft" || ev.key === "ArrowUp") j = (i - 1 + radios.length) % radios.length;
    else if (ev.key === "Home") j = 0;
    else if (ev.key === "End") j = radios.length - 1;
    else if (ev.key === " " || ev.key === "Enter") {
      ev.preventDefault();
      onSelect(radios[i].dataset.value);
      return;
    }
    if (j < 0) return;
    ev.preventDefault();
    radios[j].focus();
    onSelect(radios[j].dataset.value);
  });
}
