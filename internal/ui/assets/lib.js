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
  e.append(...children.flat(3).filter((c) => c !== null && c !== undefined && c !== false));
  return e;
}

// Problem is a reply that says no.
export class Problem extends Error {
  constructor(status, body, wait) {
    super(body.message || `The server answered ${status}.`);
    Object.assign(this, { status, code: body.code, field: body.field, wait });
  }
}

// call uses the API. It returns the reply, and its ETag.
export async function call(method, path, body, etag) {
  const headers = { Accept: "application/json", "X-Requested-With": "panama" };
  if (body !== undefined) headers["Content-Type"] = method === "PATCH" ? "application/merge-patch+json" : "application/json";
  if (etag) headers["If-Match"] = etag;
  let r;
  try {
    r = await fetch(path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body), credentials: "same-origin", redirect: "error" });
  } catch {
    throw new Problem(0, { message: "The server cannot be reached.", code: "unreachable" });
  }
  const text = await r.text();
  let out = null;
  try {
    out = text === "" ? null : JSON.parse(text);
  } catch {
    out = { message: text.trim() };
  }
  if (!r.ok) throw new Problem(r.status, out ?? {}, Number(r.headers.get("Retry-After")));
  return { body: out, etag: r.headers.get("ETag") };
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
  return h("div", { class: "field" }, h("label", { for: id }, label), hint && h("p", { class: "soft hint", id: `${id}-hint` }, hint), input);
}

// describe adds what is wrong with an input to what describes it already.
function describe(input, wrong) {
  const ids = [document.getElementById(`${input.id}-hint`)?.id, wrong].filter(Boolean).join(" ");
  if (ids) input.setAttribute("aria-describedby", ids);
  else input.removeAttribute("aria-describedby");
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
  f.addEventListener("submit", async (event) => {
    event.preventDefault();
    clear();
    submit.disabled = true;
    try {
      await send(Object.fromEntries(new FormData(f)));
    } catch (err) {
      const input = err.field && f.elements.namedItem(err.field);
      if (!(err instanceof Problem)) {
        console.error(err);
      }
      const text = sentence(err.message);
      if (input) {
        const why = h("p", { class: "wrong", id: `${input.id}-wrong` }, text);
        input.setAttribute("aria-invalid", "true");
        describe(input, why.id);
        input.after(why);
        input.focus();
      } else {
        general.textContent = text;
      }
    } finally {
      submit.disabled = false;
    }
  });
  return f;
}

export function sentence(s) {
  s = s.replace(/^invalid: /, "").trim();
  s = s.charAt(0).toUpperCase() + s.slice(1);
  return /[.!?]$/.test(s) ? s : `${s}.`;
}
