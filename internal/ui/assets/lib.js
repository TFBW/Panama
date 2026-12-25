// What all of the pages use. There is no framework and no build step, so that
// what runs is what is written here.

// h makes an element. Text always goes in as text, never as HTML, so nothing that
// anybody wrote in a record can become part of the page.
export function h(tag, props, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props ?? {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else e.setAttribute(k, v === true ? "" : v);
  }
  e.append(...children.flat(Infinity).filter((c) => c !== null && c !== undefined && c !== false));
  return e;
}

// Problem is a reply that says no.
export class Problem extends Error {
  constructor(status, body, wait) {
    super(body.message || `The server answered ${status}.`);
    Object.assign(this, { status, code: body.code, field: body.field, wait });
  }
}

const unreachable = () => new Problem(0, { message: "The server cannot be reached.", code: "unreachable" });

// read makes sense of the text of a reply, which is JSON unless something in
// between wrote it.
function read(text) {
  try {
    return text === "" ? null : JSON.parse(text);
  } catch {
    return { message: text.trim() };
  }
}

// call uses the API. It returns the reply, and its ETag. A body that is text is
// sent as it is, and anything else as JSON.
export async function call(method, path, body, etag) {
  const headers = { Accept: "application/json", "X-Requested-With": "panama" };
  const plain = typeof body === "string";
  if (body !== undefined) headers["Content-Type"] = plain ? "text/plain; charset=utf-8" : method === "PATCH" ? "application/merge-patch+json" : "application/json";
  if (etag) headers["If-Match"] = etag;
  let r;
  try {
    r = await fetch(path, { method, headers, body: body === undefined || plain ? body : JSON.stringify(body), credentials: "same-origin", redirect: "error" });
  } catch {
    throw unreachable();
  }
  const out = read(await r.text().catch(() => { throw unreachable(); }));
  if (!r.ok) throw new Problem(r.status, out ?? {}, Number(r.headers.get("Retry-After")));
  return { body: out, etag: r.headers.get("ETag") };
}

// send sends a file, or part of one, and says how much has gone. Only this older
// way of making requests can do that.
export function send(method, path, content, headers, progress, signal) {
  return new Promise((done, fail) => {
    const r = new XMLHttpRequest();
    r.open(method, path);
    for (const [k, v] of Object.entries({ Accept: "application/json", "X-Requested-With": "panama", ...headers })) r.setRequestHeader(k, v);
    if (progress) r.upload.addEventListener("progress", (event) => progress(event.loaded));
    r.addEventListener("load", () => {
      const out = read(r.responseText);
      if (r.status >= 200 && r.status < 300) done(out);
      else fail(new Problem(r.status, out ?? {}));
    });
    r.addEventListener("error", () => fail(unreachable()));
    r.addEventListener("abort", () => fail(new DOMException("stopped", "AbortError")));
    const stop = () => r.abort();
    signal.addEventListener("abort", stop);
    r.addEventListener("loadend", () => signal.removeEventListener("abort", stop));
    if (signal.aborted) return fail(new DOMException("stopped", "AbortError"));
    r.send(content);
  });
}

export const get = async (path) => (await call("GET", path)).body;

// all returns every item of a list, however many pages there are.
export async function all(path) {
  const items = [];
  let after = "";
  do {
    const page = await get(`${path}?limit=1000${after}`);
    items.push(...page.items);
    after = page.next ? `&after=${encodeURIComponent(page.next)}` : null;
  } while (after);
  return items;
}

// Times

const long = new Intl.DateTimeFormat("en-AU", { dateStyle: "full", timeStyle: "long" });
const sameYear = new Intl.DateTimeFormat("en-AU", { day: "numeric", month: "short", hour: "numeric", minute: "2-digit" });
const otherYear = new Intl.DateTimeFormat("en-AU", { day: "numeric", month: "short", year: "numeric" });

export function shortTime(t) {
  const d = new Date(t);
  return (d.getFullYear() === new Date().getFullYear() ? sameYear : otherYear).format(d);
}

// date shows a day, given as 2027-01-31, whatever the time zone here.
export const date = (day) => otherYear.format(new Date(`${day}T12:00:00`));

// time shows when something was. The whole of it is there on request.
export function time(t, none = "never") {
  return t ? h("time", { datetime: t, title: long.format(new Date(t)) }, shortTime(t)) : h("span", { class: "soft" }, none);
}

export function span(milliseconds) {
  const m = Math.abs(milliseconds) / 60000;
  const say = (n, unit) => `${n} ${unit}${n === 1 ? "" : "s"}`;
  if (m < 1) return "a moment";
  if (m < 90) return say(Math.round(m), "minute");
  if (m < 48 * 60) return say(Math.round(m / 60), "hour");
  if (m < 90 * 1440) return say(Math.round(m / 1440), "day");
  return say(Math.round(m / 43830), "month");
}

export const ago = (t) => (new Date(t) > new Date() ? `in ${span(new Date(t) - new Date())}` : `${span(new Date() - new Date(t))} ago`);

export const count = (n, one, many = `${one}s`) => `${n.toLocaleString("en-AU")} ${n === 1 ? one : many}`;

export function size(n) {
  for (const unit of ["bytes", "kB", "MB", "GB", "TB"]) {
    if (n < 1000 || unit === "TB") return `${n < 10 && unit !== "bytes" ? n.toFixed(1) : Math.round(n)} ${unit}`;
    n /= 1000;
  }
}

// say tells whoever is looking, or listening, what was just done. Nothing takes
// that away again.
let quiet;
export function say(text) {
  const e = document.getElementById("said");
  e.textContent = text;
  clearTimeout(quiet);
  quiet = setTimeout(() => (e.textContent = ""), 6000);
}

// field is a labelled input. Give it a name to match what the API calls it, so
// that an error about it can appear beside it.
export function field(name, label, { hint, type = "text", rows, ...props } = {}) {
  const id = `field-${name}-${field.n = (field.n ?? 0) + 1}`;
  if (hint) props["aria-describedby"] = `${id}-hint`;
  const input = rows ? h("textarea", { id, name, rows, ...props }) : h("input", { id, name, type, ...props });
  if (rows && props.value) input.value = props.value;
  return labelled(input, label, hint);
}

// choice is a labelled input with a few possible values. They are pairs of a value
// and what to call it.
export function choice(name, label, options, { hint, value } = {}) {
  const id = `field-${name}-${field.n = (field.n ?? 0) + 1}`;
  const input = h("select", { id, name, "aria-describedby": hint && `${id}-hint` }, options.map(([v, text]) => h("option", { value: v, selected: v === value }, text)));
  return labelled(input, label, hint);
}

function labelled(input, label, hint) {
  const id = input.id;
  return h("div", { class: "field" }, h("label", { for: id }, label), hint && h("p", { class: "soft hint", id: `${id}-hint` }, hint), input);
}

// describe adds what is wrong with an input to what describes it already.
function describe(input, wrong) {
  const ids = [document.getElementById(`${input.id}-hint`)?.id, wrong].filter(Boolean).join(" ");
  if (ids) input.setAttribute("aria-describedby", ids);
  else input.removeAttribute("aria-describedby");
}

// plainly says what is wrong with a field in the words that are on the page, and
// not with the names that the API has for things.
function plainly(text, f, input) {
  text = text.replace(/^invalid: /, "");
  for (const e of f.elements) {
    const name = e.name?.split(".").at(-1);
    if (!name || !e.labels?.length) continue;
    if (e === input && text.startsWith(`${name} `)) text = `this ${text.slice(name.length + 1)}`;
    if (name.includes("_")) text = text.replaceAll(name, `\u201c${e.labels[0].textContent}\u201d`);
  }
  return sentence(text);
}

// busy says that a button is doing something, or no longer is, and returns whether
// it was already. Disabling it would take the focus away from whoever pressed it.
export function busy(button, is) {
  const was = button.getAttribute("aria-disabled") === "true";
  if (is) button.setAttribute("aria-disabled", "true");
  else button.removeAttribute("aria-disabled");
  return was;
}

// form sends what is in its fields to send, which can throw a Problem.
export function form(send, button, fields, { grave } = {}) {
  const general = h("p", { class: "wrong", role: "alert" });
  const submit = h("button", { type: "submit", class: grave ? "grave" : undefined }, button);
  const f = h("form", { novalidate: true }, fields, general, submit);
  const clear = () => {
    general.textContent = "";
    for (const e of f.querySelectorAll("[aria-invalid]")) {
      e.removeAttribute("aria-invalid");
      describe(e, "");
    }
    for (const e of f.querySelectorAll(".field .wrong")) e.remove();
  };
  f.values = () => Object.fromEntries([...new FormData(f)].map(([k, v]) => [k, v.replaceAll("\r\n", "\n")]));
  f.addEventListener("submit", async (event) => {
    event.preventDefault();
    if (busy(submit, true)) return;
    clear();
    say(""); // that was about something else
    try {
      // Browsers say that half a date is no date, which would take away what
      // was there before.
      const half = [...f.elements].find((e) => e.validity?.badInput);
      if (half) throw Object.assign(new Problem(0, { message: "This is not complete." }), { field: half.name });
      await send(f.values());
    } catch (err) {
      const input = err.field && f.elements.namedItem(err.field);
      if (!(err instanceof Problem)) {
        console.error(err);
      }
      const text = plainly(err.message, f, input);
      if (input) {
        for (let e = input.closest("details"); e; e = e.parentElement.closest("details")) e.open = true;
        const why = h("p", { class: "wrong", id: `${input.id}-wrong` }, text);
        input.setAttribute("aria-invalid", "true");
        describe(input, why.id);
        input.after(why);
        input.focus();
      } else {
        general.textContent = text;
      }
    } finally {
      busy(submit, false);
    }
  });
  return f;
}

// sure is a button for something that cannot be undone. It asks first.
export function sure(label, question, yes, act) {
  const first = h("button", { type: "button", class: "quiet", onclick: () => {
    box.replaceChildren(h("span", {}, question), h("button", { type: "button", class: "grave", onclick: async (event) => {
      if (busy(event.target, true)) return;
      try {
        await act();
      } catch (err) {
        if (!(err instanceof Problem)) console.error(err);
        box.replaceChildren(first, h("span", { class: "wrong", role: "alert" }, sentence(err.message)));
      }
    } }, yes), h("button", { type: "button", class: "quiet", onclick: () => {
      box.replaceChildren(first);
      first.focus();
    } }, "Leave it"));
    box.lastChild.focus();
  } }, label);
  const box = h("div", { class: "sure" }, first);
  return box;
}

// copy works without HTTPS too, where browsers have no clipboard to offer.
export async function copy(text, element) {
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    const range = document.createRange(), selection = getSelection();
    range.selectNodeContents(element);
    selection.removeAllRanges();
    selection.addRange(range);
    if (!document.execCommand("copy")) return say("Press Ctrl and C to copy what is selected.");
  }
  say("Copied.");
}

// tabled is a table that scrolls sideways if it has to. A heading that begins with
// # is for numbers.
export const tabled = (heads, rows) => h("div", { class: "scroll" }, h("table", {},
  h("thead", {}, h("tr", {}, heads.map((t) => h("th", { scope: "col", class: t[0] === "#" ? "number" : undefined }, t.replace(/^#/, ""))))), h("tbody", {}, rows)));

export const facts = (rows) => h("dl", { class: "facts" }, rows.filter(Boolean).filter(([, v]) => v || v === 0).map(([k, v]) => [h("dt", {}, k), h("dd", {}, v)]));

export function sentence(s) {
  s = s.replace(/^invalid: /, "").trim();
  s = s.charAt(0).toUpperCase() + s.slice(1);
  return /[.!?]$/.test(s) ? s : `${s}.`;
}
