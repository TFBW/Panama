// The guide, in the browser. Its pages are the same files that are in the
// repository. Other pages take from it what words mean, and the commands to give to
// a script, so that there is only one copy of each.
import { h, get, Problem, field, sentence } from "./lib.js";
import { blocks, inline, render, commands } from "./markdown.js";

const topics = [
  ["Using Panama", [["collecting", "Collecting files"], ["publishing", "Publishing files"], ["channels", "Looking after channels"], ["accounts", "Accounts and signing in"], ["terms", "Terms"]]],
  ["Writing programs", [["api", "Using the API"], ["reference", "API reference"]]],
  ["Running a server", [["server", "Running a server"], ["certificates", "HTTPS and certificates"], ["proxies", "Behind a proxy"], ["gateways", "Files for people without an account"], ["metrics", "Collecting metrics"], ["moving", "Moving and copying"]]],
];
const pages = topics.flatMap(([, ps]) => ps).filter(([t]) => t !== "reference");

const got = new Map(); // what was read already, which cannot change while the server runs
function read(path) {
  if (!got.has(path)) {
    const reading = (async () => {
      let r;
      try {
        r = await fetch(path, { redirect: "error" });
      } catch {
        throw new Problem(0, { message: "The server cannot be reached." });
      }
      if (!r.ok) throw new Problem(r.status, { message: r.status === 404 ? "There is no such page in the guide." : undefined });
      return path.endsWith(".json") ? r.json() : r.text();
    })();
    got.set(path, reading);
    reading.catch(() => got.delete(path)); // so as to try again
  }
  return got.get(path);
}
const guide = async (topic) => blocks(await read(`/help/${topic}.md`));

const address = (topic, section) => `#/-/help/${topic}${section ? `/${section}` : ""}`;

// linkFrom returns what makes sense of the links in a page, which are those that
// work in the repository.
const linkFrom = (topic) => (to) => {
  const [file, section] = to.split("#");
  if (/^https?:/.test(to)) return { href: to, rel: "noreferrer" };
  if (file === "") return { href: address(topic, section) };
  if (file.endsWith("openapi.yaml")) return { href: address("reference", section) };
  if (file.startsWith("../")) return { href: `/files/${file.split("/").at(-1)}`, download: true };
  return { href: file === "index.md" ? "#/-/help" : address(file.replace(".md", ""), section) };
};

function around(topic, sections, ...content) {
  return h("div", { class: "help" },
    h("nav", { "aria-label": "Help" }, h("details", { open: matchMedia("(min-width: 50rem)").matches }, h("summary", {}, "All help"), topics.map(([title, ps]) => [h("h2", {}, title), h("ul", {}, ps.map(([t, name]) => h("li", {}, h("a", { href: address(t), "aria-current": t === topic ? "page" : undefined }, name),
      t === topic && sections.length > 1 && h("ul", {}, sections.map((s) => h("li", {}, h("a", { href: address(topic, s.id) }, s.text)))))))]))),
    h("article", {}, ...content));
}

export async function help(topic = "index", section) {
  const all = await guide(topic);
  return {
    title: all[0].text,
    at: section,
    content: around(topic, all.filter((b) => b.kind === "heading" && b.level === 2), render(all.slice(0, 2), linkFrom(topic)), topic === "index" && finder(), render(all.slice(2), linkFrom(topic))),
  };
}

// finder looks for words in every page.
function finder() {
  const box = field("find", "Find in the help", { type: "search", autocomplete: "off" }), found = h("div", { role: "status" });
  let turn = 0;
  box.querySelector("input").addEventListener("input", async (event) => {
    const now = ++turn, words = event.target.value.toLowerCase().split(/\s+/).filter((w) => w.length > 1);
    if (words.length === 0) return found.replaceChildren();
    try {
      const hits = [];
      for (const [topic, name] of pages) {
        let at = null;
        for (const b of await guide(topic)) {
          if (b.kind === "heading" || !at) hits.push((at = { topic, name, title: b.level === 1 ? "" : b.text, id: b.level === 1 ? "" : b.id, text: "" }));
          at.text += ` ${plain(b)}`;
        }
      }
      if (now !== turn) return;
      const best = hits.filter((x) => words.every((w) => x.text.toLowerCase().includes(w)));
      const titled = (x) => words.every((w) => (x.title || x.name).toLowerCase().includes(w));
      best.sort((a, b) => titled(b) - titled(a));
      found.replaceChildren(best.length === 0 ? h("p", {}, "Nothing has all of these words in it.") : h("ul", { class: "found" }, best.slice(0, 12).map((x) =>
        h("li", {}, h("a", { href: address(x.topic, x.id) }, x.title ? `${x.name}: ${x.title}` : x.name)))));
    } catch (err) {
      found.replaceChildren(h("p", { class: "wrong" }, sentence(err.message)));
    }
  });
  return h("div", { class: "finder" }, box, found);
}

const plain = (b) => b.text ?? [...(b.head ?? []), ...(b.rows ?? []).flat(), ...(b.items ?? []).flat().map(plain)].join(" ");

// Explanations on other pages

// opening is something to open that gets its content only then.
function opening(summary, load, css) {
  const inside = h("div", {});
  let loaded = false;
  return h("details", { class: `opens ${css ?? ""}`.trim(), ontoggle: async (event) => {
    if (!event.target.open || loaded) return;
    loaded = true;
    try {
      inside.replaceChildren(...[await load()].flat(Infinity).filter(Boolean));
    } catch (err) {
      loaded = false;
      if (!(err instanceof Problem)) console.error(err);
      inside.replaceChildren(h("p", { class: "wrong", role: "alert" }, sentence(err.message)));
    }
  } }, h("summary", {}, summary), inside);
}

// meanings says what some words on a page mean. They are as they are in the terms.
export const meanings = (...words) => opening("What these words mean", async () => {
  const rows = (await guide("terms")).filter((b) => b.kind === "table").flatMap((b) => b.rows);
  return [h("dl", { class: "facts" }, words.map((w) => {
    const row = rows.find(([term]) => term === `**${w}**`);
    if (!row) throw new Error(`the terms do not have "${w}"`);
    return [h("dt", {}, w.replace(" (number)", "")), h("dd", {}, inline(row[1], linkFrom("terms")))];
  }))];
}, "meanings");

// about is a link to the part of the guide that a page is about.
export const about = ([topic, title, section]) => h("p", { class: "about" }, "Help: ", h("a", { href: address(topic, section) }, title));

// script offers commands from the guide, with the names in them replaced. parts are
// pairs of what one does and what the guide calls it.
export const script = (topic, account, names, parts, more) => opening("Commands for a script", async () => {
  const [all, { transfer }] = await Promise.all([guide(topic), get("/v1/-/util/address")]);
  const file = `${account.replace("/", "-")}.curlrc`;
  const put = { "lab-eli.curlrc": file, "lab-maker.curlrc": file, ...names };
  // All at once, so that a name that is put in is not taken for one to replace.
  const old = new RegExp(Object.keys(put).sort((a, b) => b.length - a.length).map((k) => k.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join("|"), "g");
  return [
    h("p", {}, "These are for ", h("strong", {}, account), ". They need its secret, in a file called ", h("code", {}, file), ". ", h("a", { href: address("accounts", "secrets") }, "How to get one"), "."),
    /\/\/(127\.|localhost|\[::1\])/.test(transfer) && h("p", { class: "soft" }, "For now, only the server's own machine can transfer files. Its settings decide that, with ", h("code", {}, "transfer: listen"), "."),
    [["First, say where the server is, and get the script:", "setup"], ...parts].map(([what, name]) => {
      const block = all.find((b) => b.kind === "code" && b.info === `sh ${name}`);
      if (!block) throw new Error(`the guide has no commands called "${name}"`);
      return [h("p", {}, what), commands(block.text.replace(/http:\/\/panama\.example:8480/g, () => transfer).replace(old, (k) => put[k]))];
    }),
    about(more),
  ];
});

// The reference, which is made from the description of the API

const methods = ["get", "put", "post", "patch", "delete"];

export async function reference(id) {
  const doc = await read("/files/openapi.json");
  const real = (x) => (x?.$ref ? real(x.$ref.slice(2).split("/").reduce((o, k) => o[k.replaceAll("~1", "/")], doc)) : x);
  const ops = Object.entries(doc.paths).flatMap(([path, all]) => methods.filter((m) => all[m] && !planned(all[m])).map((m) => ({ ...all[m], path, method: m.toUpperCase(), parameters: [...(all.parameters ?? []), ...(all[m].parameters ?? [])].map(real).filter((p) => !planned(p)) })));
  const text = (s) => render(blocks(s ?? ""), linkFrom("api"));
  if (!id) {
    return {
      title: "API reference",
      content: around("reference", [], h("h1", {}, "API reference"),
        h("p", {}, "Every operation that this server has. Read ", h("a", { href: address("api") }, "Using the API"), " first. For tools, there is ", h("a", { href: "/files/openapi.yaml", download: true }, "openapi.yaml"), "."),
        doc.tags.map((t) => [t, ops.filter((o) => o.tags.includes(t.name))]).filter(([, of]) => of.length > 0).map(([t, of]) => [h("h2", {}, t.name), text(t.description),
          h("ul", { class: "operations" }, of.map((o) => h("li", {}, h("a", { href: address("reference", o.operationId) }, o.summary), h("br"), h("code", {}, `${o.method} ${o.path}`))))])),
    };
  }
  const o = ops.find((o) => o.operationId === id);
  if (!o) throw new Problem(404, { message: "The API has no such operation." });
  const notable = o.parameters.filter((p) => p.in !== "path" || p.description); // the others are only names
  const body = real(o.requestBody), replies = Object.entries(o.responses).map(([status, r]) => [status, real(r)]);
  const contents = (x, sending) => Object.entries(x?.content ?? {}).map(([type, { schema, example }]) => {
    const inside = fields(schema, real, sending);
    return [h("p", {}, "As ", h("code", {}, type), inside ? ":" : ".", !inside && real(schema)?.description && [" ", inline(real(schema).description, linkFrom("api"))]), inside, example !== undefined && h("pre", { tabindex: "0" }, h("code", {}, typeof example === "string" ? example : JSON.stringify(example, null, 2)))];
  });
  return {
    title: o.summary,
    content: around("reference", [], h("p", { class: "trail" }, h("a", { href: address("reference") }, "API reference"), `, ${o.tags[0]}`), h("h1", {}, o.summary),
      h("p", {}, h("code", { class: "operation" }, `${o.method} ${o.path}`)),
      o["x-panama-role"] && h("p", {}, `For: ${o["x-panama-role"]}.`),
      text(o.description),
      notable.length > 0 && [h("h2", {}, "Parameters"), h("div", { class: "scroll" }, h("table", {}, h("thead", {}, h("tr", {}, ["Name", "Where", "Meaning"].map((t) => h("th", { scope: "col" }, t)))),
        h("tbody", {}, notable.map((p) => h("tr", {}, h("td", {}, h("code", {}, p.name)), h("td", {}, { path: "In the address", query: "After the ?", header: "Header" }[p.in], p.required && p.in !== "path" && ", required"),
          h("td", {}, inline(p.description ?? "", linkFrom("api")), " ", h("span", { class: "soft" }, limits(real(p.schema)))))))))],
      body && [h("h2", {}, "What to send"), body.description && text(body.description), contents(body, true)],
      h("h2", {}, "Replies"),
      replies.map(([status, r]) => [h("h3", {}, status), text(r.description), status < "300" && contents(r)])),
  };
}

const planned = (x) => Object.keys(x).some((k) => k.startsWith("x-") && k.endsWith("planned") && x[k]);

const limits = (s) => [
  s?.enum && `One of ${s.enum.map((x) => x ?? "null").join(", ")}.`,
  s?.default !== undefined && s.default !== "" && `Without it: ${JSON.stringify(s.default)}.`,
].filter(Boolean).join(" ");

const kind = (s) => (s.type === "array" ? "list" : [s.type ?? "object"].flat().map((t) => (t === "null" ? "null" : t)).join(" or "));

// fields lists what an object has in it, or is null for anything else.
function fields(schema, real, sending, depth = 0) {
  let s = real(schema);
  if (s?.type === "array") s = real(s.items);
  const parts = [s, ...(s?.allOf ?? []).map(real)];
  const all = parts.flatMap((p) => Object.entries(p?.properties ?? {}).map(([name, x]) => [name, x, parts.some((q) => q?.required?.includes(name))])).filter(([, x]) => !planned(x));
  if (all.length === 0 || depth > 4) return null;
  return h("ul", { class: "fields" }, all.map(([name, x, required]) => {
    const is = real(x);
    return h("li", {}, h("code", {}, name), " ", h("span", { class: "soft" }, kind(is), sending && required && ", required"), (x.description ?? is.description) && [": ", inline(x.description ?? is.description, linkFrom("api"))], " ", h("span", { class: "soft" }, limits(is)), fields(x, real, sending, depth + 1));
  }));
}
