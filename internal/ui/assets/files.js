// Files: sending them, publishing them, and collecting them.
import { h, get, call, send, Problem, form, field, time, date, count, size, say, sure, busy, tabled, sentence } from "./lib.js";
import { can, who, go } from "./app.js";
import { meanings } from "./help.js";

const seg = encodeURIComponent;
export const lengthOf = (fingerprint) => Number(fingerprint.split("-")[2]);
const staging = (fingerprint) => `/v1/~/staging/${fingerprint}`;

// fingerprint reads a whole file to work out what the server calls it.
export function fingerprint(file, progress, signal) {
  return new Promise((done, fail) => {
    const worker = new Worker("hash.js");
    const end = (settle, value) => {
      worker.terminate();
      settle(value);
    };
    signal?.addEventListener("abort", () => end(fail, new DOMException("stopped", "AbortError")));
    worker.onmessage = ({ data }) => {
      if (data.error) end(fail, unreadable());
      else if (data.hash) end(done, `sha256-${data.hash}-${file.size}`);
      else progress?.(data.done);
    };
    worker.onerror = () => end(fail, new Problem(0, { code: "unloaded", message: "The file could not be checked, because what checks it could not be loaded." }));
    worker.postMessage(file);
  });
}

const unreadable = () => new Problem(0, { code: "unreadable", message: "This file can no longer be read. If it has changed since you chose it, choose it again." });

// Uploads. They belong to the tab and not to a page, so they go on while
// somebody looks at other pages.

let uploads = [], owner = null, working = false;

// belong says who is signed in. Nobody's uploads carry on for somebody else.
export function belong(account) {
  if (account === owner) return;
  owner = account;
  for (const u of uploads) u.stop.abort();
  uploads = [];
  tell();
}

const unfinished = (u) => ["waiting", "checking", "sending", "lost", "publishing"].includes(u.state);

window.addEventListener("beforeunload", (event) => {
  if (uploads.some(unfinished)) event.preventDefault(); // so the browser asks
});

// tell puts how far uploads have got at the top of every page.
export function tell() {
  const e = document.getElementById("sending"), some = uploads.filter(unfinished);
  if (!e) return;
  const all = some.reduce((n, u) => n + u.file.size, 0), done = some.reduce((n, u) => n + (u.state === "sending" || u.state === "lost" ? u.done : 0), 0);
  e.textContent = some.length > 0 ? ` ${percent(done, all)}` : "";
}

const percent = (n, all) => `${all === 0 ? 100 : Math.floor((n / all) * 100)}%`;

// forget takes away what is published, once somebody has seen it and moved on.
export function forget() {
  uploads = uploads.filter((u) => u.state !== "published");
}

// work deals with one file at a time, because several at once are no quicker.
async function work() {
  if (working) return;
  working = true;
  for (let u; (u = uploads.find((u) => u.state === "waiting"));) await u.run();
  working = false;
}

class Upload {
  // place is the channel that it is for, or null if it only goes to the staging area.
  constructor(file, place, changed) {
    Object.assign(this, { file, place, changed, stop: new AbortController(), done: 0, wanted: null });
    this.bar = h("progress", { max: Math.max(file.size, 1), value: 0, "aria-label": `Progress of ${file.name}` });
    this.far = h("span", { class: "soft" });
    this.text = h("span", { role: "status" });
    this.wrong = h("p", { class: "wrong", role: "alert" });
    this.again = h("button", { type: "button", class: "quiet", onclick: () => this.retry() }, "Try again");
    this.remove = h("button", { type: "button", class: "quiet", onclick: () => this.drop() }, "Remove");
    this.name = field("name", place ? "Name in the channel" : "Name", { hint: "Letters, digits and . _ ~ - only.", spellcheck: "false", autocapitalize: "none", autocomplete: "off" });
    this.input = this.name.querySelector("input");
    this.final = h("p", { class: "soft final" });
    this.input.addEventListener("input", () => {
      this.wrong.textContent = "";
      clearTimeout(this.soon);
      this.soon = setTimeout(() => this.preview(), 300);
    });
    this.element = h("li", {}, h("p", {}, h("strong", {}, file.name), ` ${size(file.size)}`), place && [this.name, this.final], this.bar, h("p", {}, this.text, " ", this.far), this.wrong, h("div", { class: "buttons" }, this.again, this.remove));
    this.at("waiting");
    this.named = this.suggest();
  }

  // suggest offers a name that the server accepts, as like the file's own as can be.
  async suggest() {
    try {
      const { name } = await get(`/v1/-/util/filename?text=${seg(this.file.name.slice(0, 250))}`);
      if (this.input.value === "") this.input.value = name;
    } catch {
      if (this.input.value === "") this.input.value = this.file.name; // and if it is no good, the server says why
    }
    await this.preview();
  }

  // preview says what the channel will call it, or why it will not take it.
  async preview() {
    if (!this.place || this.wanted) return;
    const name = this.input.value.trim();
    let text;
    try {
      const out = await get(`/v1/-/util/preview?channel=${seg(this.as())}&name=${seg(name)}`);
      text = out.name === name ? "" : `The channel will call it ${out.name}.`;
    } catch (err) {
      text = err.status === 0 ? "" : sentence(err.message);
    }
    if (name === this.input.value.trim()) this.final.textContent = text;
  }

  at(state, text) {
    this.state = state;
    const then = this.wanted ? " It will be published as soon as it has arrived." : "";
    this.text.textContent = text ?? {
      waiting: `Waiting for the one before it.${then}`, checking: `Checking it, so that what arrives can be compared.${then}`, sending: `Sending.${then}`,
      lost: "The connection was lost. It will carry on by itself.", publishing: "Publishing.", published: "", failed: "",
      staged: this.place ? "It has arrived. Nobody else can see it until you publish it." : "It is in your staging area.",
    }[state];
    this.bar.hidden = !["checking", "sending", "lost"].includes(state);
    this.again.hidden = state !== "failed";
    this.remove.hidden = state === "published" || state === "publishing";
    this.input.readOnly = Boolean(this.wanted);
    if (state !== "sending") this.far.textContent = "";
    tell();
  }

  progress(n) {
    this.done = n;
    this.bar.value = this.file.size === 0 ? 1 : n;
    this.far.textContent = this.state === "sending" ? `${size(n)} of ${size(this.file.size)}, ${percent(n, this.file.size)}` : percent(n, this.file.size);
    tell();
  }

  async run() {
    this.wrong.textContent = "";
    try {
      for (let tries = 0; !this.fingerprint; tries++) {
        this.at("checking");
        try {
          this.fingerprint = await fingerprint(this.file, (n) => this.progress(n), this.stop.signal);
        } catch (err) {
          if (err.code !== "unloaded" || tries >= 5) throw err;
          this.at("lost"); // most likely
          await pause(2 ** tries, this.stop.signal);
        }
      }
      // If the page lists it already, as something that had only partly arrived, this
      // takes its place.
      document.querySelector(`[data-fingerprint="${this.fingerprint}"]`)?.remove();
      await this.named;
      await this.deliver();
      this.at("staged");
      if (this.wanted) await this.publish();
      else this.changed?.(this);
    } catch (err) {
      this.fail(err);
    }
  }

  // deliver sends whatever the server does not have yet. If the connection is
  // lost, it goes on from there, for as long as it takes.
  async deliver() {
    const signal = this.stop.signal, all = this.file.size, path = `${staging(this.fingerprint)}?name=${seg(this.input.value.trim())}`;
    for (let tries = 0; ; tries++) {
      try {
        this.at("sending");
        // Ask first. Not every browser hears why it is refused while it is sending.
        const { state, held } = await send("PUT", path, null, { "Content-Range": `bytes */${all}` }, null, signal);
        if (state === "staged") return;
        this.progress(held);
        if (held > this.furthest) tries = 0;
        this.furthest = held;
        const part = held > 0 && held < all ? { "Content-Range": `bytes ${held}-${all - 1}/${all}` } : {};
        await send("PUT", path, this.file.slice(held), part, (n) => this.progress(held + n), signal);
        return;
      } catch (err) {
        if (![0, 502, 504].includes(err.status)) throw err;
        // A file that can no longer be read looks like a lost connection too.
        await this.file.slice(0, 1).arrayBuffer().catch(() => { throw unreadable(); });
        this.at("lost");
        await pause(Math.min(60, 2 ** tries), signal);
      }
    }
  }

  furthest = 0;

  // as is where to publish it, and as which publisher.
  as() {
    return this.wanted?.as ?? `${this.place.channel}:${this.place.publisher()}`;
  }

  async publish() {
    this.at("publishing");
    const q = new URLSearchParams({ channel: this.as(), name: this.input.value.trim() });
    for (let tries = 0; ; tries++) {
      try {
        // It is safe to ask again: the server knows that it is the same request.
        const [m] = (await call("POST", `${staging(this.fingerprint)}/publish?${q}`, this.wanted.description)).body;
        this.at("published");
        this.text.replaceChildren("Published as ", h("a", { href: `#/${m.channel}/messages/${m.message}` }, m.name), ".");
        this.name.hidden = this.final.hidden = true;
        this.changed?.(this);
        return;
      } catch (err) {
        if (err.status !== 0 || tries >= 5) throw err;
        await pause(2 ** tries, this.stop.signal);
      }
    }
  }

  fail(err) {
    if (err.name === "AbortError") return;
    if (!(err instanceof Problem)) console.error(err);
    // Once it has arrived, whatever is wrong can be put right without sending it again.
    // Unless it is gone from the staging area, because its time was up.
    const arrived = this.state === "publishing" && err.status !== 404;
    if (err.status === 422 && !arrived) this.fingerprint = null; // it is not the file that it was
    this.wanted = null;
    this.at(arrived ? "staged" : "failed");
    this.wrong.textContent = sentence(err.message);
    this.final.textContent = ""; // or it might say the same
    if (err.status === 401) go(); // to sign in again
    this.changed?.(this);
  }

  retry() {
    this.at("waiting");
    work();
  }

  // drop forgets a file, and what has arrived of it.
  async drop() {
    this.stop.abort();
    uploads = uploads.filter((u) => u !== this);
    const list = this.element.parentElement;
    this.element.remove();
    list?.closest("section")?.querySelector("input[type=file]")?.focus();
    tell();
    this.changed?.(this);
    if (this.fingerprint) await call("DELETE", staging(this.fingerprint)).catch(() => {}); // it goes by itself in time
  }
}

function pause(seconds, signal) {
  return new Promise((done, fail) => {
    const timer = setTimeout(done, seconds * 1000);
    window.addEventListener("online", done, { once: true });
    signal.addEventListener("abort", () => {
      clearTimeout(timer);
      fail(new DOMException("stopped", "AbortError"));
    });
  });
}

// chooser lets somebody choose files, or drop them.
function chooser(label, hint, chosen) {
  const wrong = h("p", { class: "wrong", role: "alert" });
  const take = (files, folders) => {
    wrong.textContent = folders.length > 0 ? `${folders.join(", ")} is a folder. Choose the files that are in it, or pack it into one file first.` : "";
    if (files.length > 0) chosen(files);
  };
  const box = field("files", label, { type: "file", multiple: true, hint });
  const input = box.querySelector("input");
  input.addEventListener("change", () => {
    const files = [...input.files];
    input.value = ""; // so that the same one can be chosen again
    take(files, []);
  });
  box.classList.add("drop");
  box.append(wrong);
  box.addEventListener("dragover", (event) => {
    event.preventDefault();
    box.classList.add("over");
  });
  box.addEventListener("dragleave", () => box.classList.remove("over"));
  box.addEventListener("drop", (event) => {
    event.preventDefault();
    box.classList.remove("over");
    const files = [], folders = [];
    for (const item of event.dataTransfer.items) {
      if (item.kind !== "file") continue;
      const file = item.getAsFile();
      if (item.webkitGetAsEntry?.()?.isDirectory) folders.push(file?.name ?? "That");
      else if (file) files.push(file);
    }
    take(files, folders);
  });
  return box;
}

// A file that is dropped beside the place for it would replace the whole page.
for (const what of ["dragover", "drop"]) {
  window.addEventListener(what, (event) => {
    if (event.defaultPrevented || !event.dataTransfer?.types.includes("Files")) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = "none";
  });
}

// add starts on some files, unless they are being dealt with already.
function add(files, place, list, changed) {
  for (const file of files) {
    const same = uploads.some((u) => u.state !== "published" && u.place?.channel === place?.channel && u.file.name === file.name && u.file.size === file.size && u.file.lastModified === file.lastModified);
    if (same) continue;
    const u = new Upload(file, place, changed);
    uploads.push(u);
    list.append(u.element);
  }
  work();
}

// publishing is for publishing to one channel. mine are the names of whoever's
// publishers this account belongs to there. changed is called when there is
// something new in the channel.
export function publishing(channel, mine, limit, changed) {
  const as = mine.length > 1 ? h("select", { id: "publish-as" }, mine.map((p) => h("option", { value: p }, p))) : null;
  const place = { channel, publisher: () => as?.value ?? mine[0] };
  const list = h("ul", { class: "uploads" });
  const wrong = h("p", { class: "wrong", role: "alert" });
  const about = field("description", "Description", { rows: 2, hint: "It goes with each of these files. You can leave it empty." });
  const ready = () => uploads.filter((u) => u.place?.channel === channel && u.state !== "published" && u.state !== "publishing" && !u.wanted);
  const button = h("button", { type: "button", onclick: () => {
    wrong.textContent = "";
    for (const u of ready()) {
      u.wrong.textContent = "";
      u.wanted = { as: u.as(), description: about.querySelector("textarea").value.trim() };
      if (u.state === "staged") u.publish().catch((err) => u.fail(err));
      else if (u.state === "failed") u.retry();
      else u.at(u.state);
    }
    show();
  } }, "Publish");
  const rest = h("div", {}, as && h("div", { class: "field" }, h("label", { for: "publish-as" }, "Publish as"), as), about, button);
  const show = () => {
    const n = ready().length;
    rest.hidden = n === 0;
    button.textContent = n > 1 ? `Publish ${n} files` : "Publish";
  };
  const news = (u) => {
    if (u.state === "published") {
      say(`${u.file.name} was published.`);
      changed(u);
    }
    if (rest.isConnected) show();
  };
  as?.addEventListener("change", () => ready().forEach((u) => u.preview()));
  for (const u of uploads.filter((u) => u.place?.channel === channel)) {
    Object.assign(u, { place, changed: news });
    list.append(u.element);
  }
  show();
  return h("section", { class: "publishing" },
    chooser("Files to publish", `Choose them, or drop them here.${limit === null ? "" : ` Each can have up to ${size(limit)}.`} They are sent at once, but nobody else sees them until you publish them.`, (files) => {
      const large = files.filter((f) => limit !== null && f.size > limit);
      wrong.textContent = large.length > 0 ? `${large.map((f) => f.name).join(", ")} ${large.length === 1 ? "is" : "are"} larger than ${size(limit)}, which is the most that is accepted here.` : "";
      add(files.filter((f) => !large.includes(f)), place, list, news);
      show();
    }), wrong, list, rest);
}

// limitOf is the size of the largest file that a channel accepts, or null.
export async function limitOf(channel) {
  const all = [channel.max_file_bytes, (await get("/v1/-/util/policy")).max_file_bytes].filter((n) => n !== null && n !== undefined);
  return all.length > 0 ? Math.min(...all) : null;
}

// The page about your own files

export const hasFiles = () => who().roles.some((r) => r.role === "publisher" || r.role === "subscriber");

export async function files() {
  const me = who(), channels = me.roles.filter((r) => r.role === "publisher").map((r) => r.on), publishes = channels.length > 0;
  const [staged, subs, work] = await Promise.all([publishes ? get("/v1/~/staging") : { items: [] }, everySubscription(), get("/v1/~/work")]);
  const owed = subs.filter((s) => !s.courtesy), shown = subs.filter((s) => s.courtesy);
  uploads = uploads.filter((u) => u.place || u.state !== "staged"); // those are listed as what is there
  const list = h("ul", { class: "uploads" }, uploads.filter((u) => !u.place).map((u) => u.element));
  const elsewhere = new Map();
  for (const u of uploads) if (u.place && u.state !== "published") elsewhere.set(u.place.channel, [...(elsewhere.get(u.place.channel) ?? []), u]);
  const known = new Set(uploads.map((u) => u.fingerprint));
  const kept = staged.items.filter((f) => f.state !== "published" && !known.has(f.fingerprint));
  const news = async (u) => {
    if (u.place || !list.isConnected || u.state !== "staged") return;
    uploads = uploads.filter((x) => x !== u); // it is in the list below from now on
    if (!uploads.some(unfinished)) await go();
  };
  for (const u of uploads) if (!u.place) u.changed = news;
  return {
    title: "Your files",
    content: [
      h("h1", {}, "Your files"),
      !publishes && subs.length === 0 && h("p", {}, "You neither publish files nor collect them. A channel manager can arrange that."),

      owed.length > 0 && [h("h2", {}, "To collect"), tabled(["Subscription", "What it is for", "Oldest", "#Waiting"], owed.map((s) => {
        const waiting = s.pending_messages - (s.claimed_messages ?? 0); // what somebody has taken is not there to collect
        return h("tr", {}, h("td", { class: "name" }, h("a", { href: `#/${s.channel}/subscriptions/${s.name}` }, `${s.name} on ${s.channel}`)), h("td", {}, s.purpose),
          h("td", {}, waiting > 0 && time(s.oldest_pending)), h("td", { class: "number" }, waiting.toLocaleString("en-AU")));
      }))],

      shown.length > 0 && [h("h2", {}, "To look at"), tabled(["Subscription", "What it is for", "Last looked"], shown.map((s) =>
        h("tr", {}, h("td", { class: "name" }, h("a", { href: `#/${s.channel}/subscriptions/${s.name}` }, `${s.name} on ${s.channel}`)), h("td", {}, s.purpose), h("td", {}, time(s.last_seen)))))],

      work.length > 0 && [h("h2", {}, "Taken from queues"), h("p", {}, "You have taken these, and nobody else gets them."), workTable(work)],

      publishes && [
        h("h2", {}, "To publish"),
        h("p", {}, "To publish to one channel, go to it: ", channels.map((c, i) => [i > 0 && ", ", h("a", { href: `#/${c}` }, c)]), "."),
        [...elsewhere].map(([c, us]) => h("p", {}, `${count(us.length, "file")} for `, h("a", { href: `#/${c}` }, c), us.some(unfinished) ? ": still on the way." : ": waiting for you to publish.")),
        h("h3", {}, "Your staging area"),
        list,
        kept.length === 0 ? h("p", {}, "It is empty.") : h("ul", { class: "uploads" }, kept.map((f) => stagedFile(f, channels))),
        h("section", {}, chooser("Put files in your staging area", "Choose them, or drop them here. From there you can publish a file to several channels at once.", (chosen) => add(chosen, null, list, news))),
      ],
    ],
  };
}

async function everySubscription() {
  const { items } = await get("/v1/~/subscriptions?limit=1000");
  return items;
}

const short = (fingerprint) => `${fingerprint.slice(7, 19)}\u2026`;

function stagedFile(f, channels) {
  const all = lengthOf(f.fingerprint), name = f.name || short(f.fingerprint);
  const discard = sure("Discard", `Discard ${name}?`, "Discard it", async () => {
    await call("DELETE", staging(f.fingerprint));
    await go();
    say(`${name} was discarded.`);
  });
  if (f.state === "partial") {
    return h("li", { "data-fingerprint": f.fingerprint }, h("p", {}, h("strong", {}, name), ` ${size(all)}`),
      h("p", {}, `Only ${percent(f.held, all)} of it has arrived. Choose the same file again, and it goes on from there. What there is stays until `, time(f.expires), "."), discard);
  }
  const places = h("fieldset", {}, h("legend", {}, "Where to publish it"), h("p", { class: "soft" }, "Looking for where you can publish."));
  const publish = h("details", {}, h("summary", {}, "Publish it"), form(async (v) => {
    const q = new URLSearchParams({ name: v.name.trim() });
    for (const box of places.querySelectorAll("input:checked")) q.append("channel", box.value);
    if (!q.has("channel")) throw new Problem(0, { message: "Choose at least one channel." });
    const { body } = await call("POST", `${staging(f.fingerprint)}/publish?${q}`, v.description.trim());
    await go();
    say(`Published to ${body.map((m) => `${m.channel} as ${m.name}`).join(", and to ")}.`);
  }, "Publish", [
    places,
    field("name", "Name", { value: f.name, spellcheck: "false", autocapitalize: "none", hint: "A channel may change it, by its own rules." }),
    field("description", "Description", { rows: 2, hint: "It goes with the file. You can leave it empty." }),
  ]));
  publish.addEventListener("toggle", async () => {
    try {
      const found = await Promise.all(channels.map(async (c) => (await publishersOf(c)).map((p, _, ps) => [`${c}:${p}`, ps.length > 1 ? `${c} as ${p}` : c])));
      places.replaceChildren(places.firstChild, ...found.flat().map(([value, text]) => h("label", { class: "tick" }, h("input", { type: "checkbox", value }), text)));
    } catch (err) {
      places.replaceChildren(places.firstChild, h("p", { class: "wrong" }, sentence(err.message)));
    }
  }, { once: true });
  return h("li", {}, h("p", {}, h("strong", {}, name), ` ${size(all)}`), h("p", {}, "It has arrived, and nobody else can see it. It is deleted ", time(f.expires), " if it is not published."), publish, discard);
}

// publishersOf returns the names under which this account can publish to a channel.
export async function publishersOf(channel) {
  const { items } = await get(`/v1/${channel}/publishers?limit=1000`);
  return items.filter((p) => !p.ended && p.accounts.includes(who().account)).map((p) => p.name);
}

// Collecting

const download = (path, text = "Download") => h("a", { href: path, download: true }, text);

// looking is for a courtesy subscription, which shows what there is.
export async function looking(path) {
  const most = 1000; // in one reply
  const rows = (files) => files.map((m) => h("tr", {}, h("td", { class: "name" }, m.name, m.description && h("div", { class: "soft" }, m.description)),
    h("td", {}, time(m.published), h("div", { class: "soft" }, `by ${m.publisher}`)), h("td", { class: "number" }, size(lengthOf(m.fingerprint))),
    h("td", {}, download(`${path}/messages/${seg(m.message)}/content`))));
  let files = await get(`${path}/messages`);
  const table = tabled(["File", "Published", "#Size", ""], rows(files));
  const more = h("button", { type: "button", class: "quiet", onclick: async () => {
    if (busy(more, true)) return;
    try {
      files = await get(`${path}/messages?after=${seg(files.at(-1).message)}`);
      table.querySelector("tbody").append(...rows(files));
      more.hidden = files.length < most;
    } catch (err) {
      say(sentence(err.message));
    }
    busy(more, false);
  } }, "Show more");
  more.hidden = files.length < most;
  return [h("h2", {}, "What there is"), files.length === 0 ? h("p", {}, "Nothing at the moment.") : [table, more]];
}

// collecting is for those who collect files by hand. What a browser downloads, a
// page cannot see, so they give back what they saved. That is how Panama knows that
// it arrived whole, and is not left with somebody's word for it.
export async function collecting(path) {
  const waiting = await get(`${path}/messages`);
  const cells = new Map(waiting.map((m) => [m.message, h("td", {})]));
  const results = h("ul", { class: "results" });
  const check = async (chosen) => {
    let good = 0;
    results.replaceChildren();
    for (const file of chosen) {
      const line = h("li", {}, `Checking ${file.name}.`);
      results.append(line);
      try {
        // Its name is no guide, because browsers change names to avoid others.
        const could = waiting.filter((m) => lengthOf(m.fingerprint) === file.size);
        const fp = could.length > 0 && await fingerprint(file, (n) => (line.textContent = `Checking ${file.name}: ${percent(n, file.size)}.`));
        const same = could.filter((m) => m.fingerprint === fp);
        for (const m of same) {
          await call("POST", `${path}/messages/${seg(m.message)}/ack?fingerprint=${fp}`);
          cells.get(m.message).replaceChildren(h("span", { class: "well-text" }, "Collected"));
        }
        if (same.length > 0) good++;
        line.setAttribute("role", "status"); // so that only the result is read out
        line.className = same.length > 0 ? "well-text" : "lost-text";
        line.textContent = same.length > 0 ? `${file.name} is whole, and is marked as collected.`
          : `${file.name} is not the same as any file that is waiting. If it is one of them, it did not arrive whole: download it again.`;
      } catch (err) {
        line.className = "lost-text";
        line.textContent = `${file.name}: ${sentence(err.message)}`;
      }
    }
    if (good === chosen.length) {
      await go();
      say(`${count(good, "file is", "files are")} whole, and marked as collected.`);
    }
  };
  return [
    h("h2", {}, "Files to collect"),
    waiting.length === 0 ? h("p", {}, "Nothing is waiting.") : [
      tabled(["File", "Published", "#Size", ""], waiting.map((m) => {
        const cell = cells.get(m.message);
        cell.append(download(`${path}/messages/${seg(m.message)}/content`));
        return h("tr", {}, h("td", { class: "name" }, m.name, m.description && h("div", { class: "soft" }, m.description)),
          h("td", {}, time(m.published), h("div", { class: "soft" }, `by ${m.publisher}`)), h("td", { class: "number" }, size(lengthOf(m.fingerprint))), cell);
      })),
      waiting.length === 1000 && h("p", {}, "These are the first 1,000."),
      h("section", {}, chooser("Say that you have them", "Choose the files that you saved, or drop them here. They are not sent anywhere: your browser checks that each is whole, and then it is marked as collected.", check), results),
    ],
  ];
}

// queue is for a subscription that shares files among workers.
export async function queue(path, name, subscriber) {
  const work = await get(`${path}/work`);
  return [
    h("h2", {}, "Work"),
    subscriber && h("div", { class: "making" }, h("button", { type: "button", onclick: async (event) => {
      if (busy(event.target, true)) return;
      try {
        const { body } = await call("POST", `${path}/claim`);
        await go();
        say(body ? `You have taken ${body.name}.` : "Nothing is waiting in the queue.");
      } catch (err) {
        say(sentence(err.message));
      } finally {
        busy(event.target, false);
      }
    } }, "Take the next file"), h("span", { class: "soft" }, "Nobody else gets it then, unless you put it back.")),
    work.length === 0 ? h("p", {}, "Nobody is working on anything.") : workTable(work),
  ];
}

function workTable(work) {
  return tabled(["File", "Who has it", "Since", ""], work.map((w) => {
    const mine = w.account === who().account, path = `/v1/${w.subscription.replace(/\/([^/]+)$/, "/subscriptions/$1")}`;
    const back = sure("Put it back", mine ? "Put it back in the queue, for anybody to take?" : `Take it from ${w.account}, and put it back in the queue?`, "Put it back", async () => {
      await call("POST", `${path}/messages/${seg(w.message)}/requeue`);
      await go();
      say(`${w.name} is back in the queue.`);
    });
    return h("tr", {}, h("td", { class: "name" }, w.name, w.description && h("div", { class: "soft" }, w.description)),
      h("td", {}, mine ? "You" : w.account, w.worker && h("div", { class: "soft" }, w.worker), w.claims > 1 && h("div", { class: "soft" }, `Taken ${w.claims} times`)), h("td", {}, time(w.claimed)),
      h("td", {}, h("div", { class: "actions" }, mine && [download(`/v1/~/work/${seg(w.item)}/content`),
        sure("Done", "Is the work on it finished?", "It is done", async () => {
          await call("DELETE", `/v1/~/work/${seg(w.item)}`);
          await go();
          say(`${w.name} is done.`);
        })], back)));
  }));
}

// What became of one file

const states = {
  pending: (d) => (d.first_fetched ? h("span", { class: "late-text" }, "Fetched, but never confirmed") : "Waiting"),
  claimed: () => "Being worked on",
  acknowledged: () => h("span", { class: "well-text" }, "Collected"),
  missed: () => h("span", { class: "lost-text" }, "Deleted before it was collected"),
  cancelled: () => "No longer owed",
};

export async function message(g, c, id) {
  const channel = `${g}/${c}`, path = `/v1/${seg(g)}/${seg(c)}/messages/${seg(id)}`, me = who();
  const [m, mine] = await Promise.all([get(path), publishersOf(channel)]);
  const subscriptions = m.deliveries.filter((d) => ["pending", "acknowledged"].includes(d.state) && can.subscribe(`${channel}/${d.subscription}`));
  // What is in a queue has to be taken before it can be fetched.
  const shown = m.content_available && me.roles.some((r) => r.role === "subscriber" && r.on.startsWith(`${channel}/`))
    ? (await everySubscription()).filter((s) => s.courtesy && s.channel === channel && (s.backlog || m.published >= s.created)) : [];
  const lists = m.content_available ? (await Promise.all(subscriptions.map((d) => get(`/v1/${channel}/subscriptions/${d.subscription}`)))).filter((s) => !s.queue) : [];
  return {
    title: m.name,
    content: [
      h("p", { class: "trail" }, "File in ", h("a", { href: `#/${channel}` }, channel)),
      h("h1", {}, m.name),
      m.withdrawn ? h("p", {}, h("span", { class: "late-text" }, "It was withdrawn "), time(m.withdrawn), ` by ${m.withdrawn_by}. ${sentence(m.withdrawal_reason)}`)
        : m.content_missing ? h("p", { class: "lost-text" }, "The file is damaged or missing. Uploading the same file again repairs it.")
          : !m.content_available && h("p", {}, "The file is no longer kept. This is the record of it."),
      h("dl", { class: "facts" }, [["Description", m.description], ["Published", [time(m.published), " by ", h("a", { href: `#/${channel}/publishers/${m.publisher}` }, m.publisher)]],
        ["Size", m.fingerprint && size(lengthOf(m.fingerprint))], ["Fingerprint", m.fingerprint && h("code", {}, m.fingerprint)],
        ["Note", m.declared_only && "Its publisher did not send the file, because the server had it already."]].filter(([, v]) => v).map(([k, v]) => [h("dt", {}, k), h("dd", {}, v)])),
      [...lists, ...shown].map((s) => h("p", {}, download(`/v1/${channel}/subscriptions/${s.name}/messages/${seg(id)}/content`, `Download it for ${s.name}`))),
      m.content_available && me.administrator && h("p", {}, download(`${path}/content`, "Download it as an administrator"), h("span", { class: "soft" }, " The history will show that you did.")),

      h("h2", {}, "Who was to have it"),
      m.deliveries.length === 0 ? h("p", {}, "Nobody. No subscription was owed it when it was published.") : tabled(["Subscription", "What became of it", "First fetched", "Last fetched", "Settled"], m.deliveries.map((d) => h("tr", {},
        h("td", { class: "name" }, h("a", { href: `#/${channel}/subscriptions/${d.subscription}` }, d.subscription)), h("td", {}, (states[d.state] ?? (() => d.state))(d)),
        h("td", {}, time(d.first_fetched)), h("td", {}, time(d.last_fetched)), h("td", {}, time(d.settled, "not yet"))))),
      m.deliveries.length > 0 && meanings("Waiting", "Fetched, but never confirmed", "Being worked on", "Collected", "Deleted before it was collected", "No longer owed"),

      !m.withdrawn && (can.manage(g) || mine.includes(m.publisher)) && h("details", {}, h("summary", {}, "It should not have been published"),
        form(async (v) => {
          await call("POST", `${path}/withdraw`, { reason: v.reason });
          await go();
          say("The file was withdrawn.");
        }, "Withdraw it", [
          h("p", {}, "Nobody can collect it any more, and it is deleted. Those who have it already keep it, so tell them. This cannot be undone."),
          field("reason", "Why", { rows: 3, hint: "It becomes a note on the channel." })], { grave: true })),
    ],
  };
}
