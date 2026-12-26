// Forms that create and change records.
import { h, get, call, Problem, form, field, choice, say } from "./lib.js";
import { go, goTo } from "./app.js";

const seg = encodeURIComponent;
const at = (record, name) => name.split(".").reduce((r, k) => r?.[k], record);

function put(out, name, value) {
  const keys = name.split("."), last = keys.pop();
  keys.reduce((o, k) => (o[k] ??= {}), out)[last] = value;
}

const wrong = (name, message) => Object.assign(new Problem(0, { message }), { field: name });

// A field of a record has a name, which is what the API calls it; make, which
// makes an input with a value; and read, which turns what was typed into a value.
// Several can be together under a title.

const words = (name, label, options) => ({
  name, make: (value) => field(name, label, { ...options, value: value ?? undefined }), read: (s) => (options?.empty === null && s.trim() === "" ? null : s.trim()),
});

// Numbers are typed as text, because browsers silently turn what they cannot read
// as a number into nothing.
const number = (name, label, { unit = 1, ...options } = {}) => ({
  name, make: (value) => field(name, label, { inputmode: "decimal", autocomplete: "off", ...options, value: value === null || value === undefined ? undefined : String(value / unit) }),
  read: (s) => {
    if (s.trim() === "") return null;
    const n = Number(s);
    if (!Number.isFinite(n)) throw wrong(name, "This must be a number, without any units.");
    return unit === 1 ? n : Math.round(n * unit);
  },
});

const day = (name, label, options) => ({ name, make: (value) => field(name, label, { type: "date", ...options, value: value ?? undefined }), read: (s) => s || null });
const pick = (name, label, options, more) => ({ name, make: (value) => choice(name, label, options, { ...more, value: value === undefined ? undefined : String(value) }), read: (s) => ({ true: true, false: false })[s] ?? s });

// accounts is a list of accounts, one to a line, so that many can be pasted.
const accounts = (label, group, known, more = "") => ({
  name: "accounts",
  make: (value) => {
    const list = field("accounts", label, { rows: 3, hint: `One on each line, such as isp-ops/site1.${more}`, value: value?.join("\n"), spellcheck: "false", autocapitalize: "none" });
    if (!known?.length) return list;
    const input = list.querySelector("textarea");
    const from = choice("", `Accounts of ${group}`, known.map((a) => [`${group}/${a.name}`, `${a.name}${a.title ? `: ${a.title}` : ""}${a.disabled ? " (disabled)" : ""}`]));
    const select = from.querySelector("select");
    select.removeAttribute("name"); // it is no part of the record
    return [list, h("div", { class: "beside" }, from, h("button", { type: "button", class: "quiet", onclick: () => {
      if (!split(input.value).includes(select.value)) input.value = [input.value.trimEnd(), select.value].filter(Boolean).join("\n");
    } }, "Add to the list"))];
  },
  read: split,
});

const split = (s) => s.split(/[\s,]+/).filter(Boolean);
const plain = { spellcheck: "false", autocapitalize: "none", autocomplete: "off" };
const name = (hint) => words("name", "Name", { ...plain, hint: `${hint} It can have letters, digits and _ . ~ - in it, and can never be changed.` });
const team = words("team", "Team", { hint: "Who looks after it." });
const contact = words("contact", "Contact", { hint: "A person, as a convenience. Teams last longer." });
const title = words("title", "Title", { hint: "If the name does not say enough." });

export const groupFields = (create) => [create && name("It begins the name of everything in the group."), title, team, contact];

export const accountFields = (create) => [
  create && name("Whoever or whatever this is, such as site1."),
  pick("kind", "What it is", [["system", "A system, such as a program or a machine"], ["person", "A person, who can also sign in here with a password"]]),
  title, team, contact,
  { title: "Go without a secret", fields: [
    { name: "believed_from", make: (value) => field("believed_from", "Where it is believed without proof", { ...plain, rows: 3, value: value?.join("\n"), hint: "One place on each line, such as 10.1.2.3, 10.1.4.0/24, 10.1.2.17-10.1.2.56, 2001:db8:5::/64, or 10.1.2.3 via 10.0.0.1 for what a proxy passes on. Whatever has such an address can pass for this account. Only for systems. Leave it empty if it has a secret or a certificate." }), read: (s) => s.split("\n").map((l) => l.trim()).filter(Boolean) },
  ] },
  number("staging_quota_bytes", "Most that it can have in staging, in MB", { unit: 1e6, hint: "Leave it empty for the server's usual limit." }),
];

export const channelFields = (create) => [
  create && name("What is published here, such as invoices."),
  words("purpose", "What it is for", { rows: 2, hint: "So that somebody can tell, years from now, whether it still matters." }),
  team, contact, title,
  words("content", "What is in the files", { rows: 3, hint: "Their format, and how to read them. If they are encrypted, say whom to ask for the key. Never write the key itself here." }),
  pick("access", "Who can subscribe", [["managed", "Those whom a channel manager signs up"], ["open", "Anybody who has an account here"]], { hint: "Either way, everybody who has an account can see that the channel is there, and who uses it." }),
  { title: "How long files are kept", fields: [
    number("retention.min_days", "Keep every file for at least, in days", { hint: "Nothing is deleted before then. With 0, files that have been collected can go as soon as space is needed. Leave it empty for the usual time." }),
    number("retention.max_days", "Delete files after, in days", { hint: "Even if nobody has collected them. Leave it empty to keep files until space is needed." }),
    number("retention.alert_after_days", "Alert when a file has waited, in days", { hint: "Leave it empty for half of the shortest time that files are kept." }),
  ] },
  { title: "What files can be called, and how large they can be", fields: [
    words("naming.pattern", "Names must match", { ...plain, empty: null, hint: "A regular expression for the whole name, such as [a-z]+\\.csv. Leave it empty to allow any name." }),
    words("naming.template", "Change names to", { ...plain, empty: null, hint: "It can have {name}, {publisher}, {date}, {time} and {seq} in it, such as {date}-{publisher}-{name}. Leave it empty to leave names alone." }),
    pick("naming.duplicates", "If a name was used before", [["allow", "Accept the file"], ["refuse", "Refuse the file"]], { hint: "Two files with the same name stay two files. The later one never replaces the earlier." }),
    words("naming.time_zone", "Time zone for {date} and {time}", { ...plain, empty: null, hint: "Such as Australia/Sydney. Leave it empty for UTC." }),
    number("max_file_bytes", "Largest file, in MB", { unit: 1e6, hint: "Leave it empty for the server's usual limit." }),
  ] },
];

export const stageFields = [
  pick("stage", "Stage", [["active", "Active"], ["deprecated", "Deprecated: it still works, but everybody who uses it is told to move"], ["closed", "Closed: it takes no more files, and what is there can still be collected"], ["archived", "Archived: whatever is waiting is given up, and only the record remains"]]),
  words("notice", "What to tell those who use it", { hint: "Such as where to go instead. It is sent to them with every reply." }),
];

export const publisherFields = (create, group, known) => [
  create && name("Such as the site or the program that sends the files."),
  words("purpose", "What it sends", { rows: 2, hint: "What the files have in them, and how often they come." }), team, contact, title,
  number("expected_gap_hours", "Longest time expected between files, in hours", { hint: "After that it is overdue, and there is an alert. For something daily, 30 leaves it some room. Leave it empty if there is no telling, but then nobody notices when it stops." }),
  accounts("Accounts that can publish", group, known),
];

// kinds is how files are collected. A new subscription can be a courtesy as well,
// and that is another field of the record.
const kinds = [["false", "As a list: every file is there until it is acknowledged"], ["true", "As a queue: several workers share the files, and each file goes to one of them"]];
const kindOfNew = {
  ...pick("how", "How files are collected", [...kinds, ["courtesy", "As a courtesy: only to look. No file is kept for it, and nobody is told if it stops"]], { hint: "A list can become a queue later, or the other way round. A courtesy always stays one." }),
  put: (out, how) => Object.assign(out, { true: { queue: true }, courtesy: { courtesy: true } }[how]),
};

export const subscriptionFields = (create, group, known, { self, courtesy } = {}) => [
  create && name("Whoever wants the files, such as billing."),
  words("purpose", "What it is for", { rows: 2, hint: "What they do with the files." }),
  !courtesy && words("depends", "What depends on it", { rows: 2, hint: "What would go wrong without the files." }),
  team, contact, title,
  create ? kindOfNew : !courtesy && pick("queue", "How files are collected", kinds, { hint: "Tell whoever collects before you change it, because their commands have to change too." }),
  create && pick("backlog", "Which files it begins with", [["false", "None: only what is published from now on"], ["true", "Every file that the channel still has"]], { hint: "This can never be changed. Old files are not kept for any longer because of it." }),
  day("review_by", "Ask whether it is still needed on", { hint: create ? "Leave it empty for the usual time. For a courtesy, that is never." : "Leave it empty never to ask." }),
  !self && accounts("Accounts that can collect", group, known, courtesy ? "" : " They share one view: as soon as one of them has confirmed a file, it is gone for the others. For each to have every file, make a subscription for each."),
];

const flat = (fields) => fields.filter(Boolean).flatMap((f) => (f.fields ? f.fields : [f]));

// editor is a form for a record, or for a new one if record is null.
function editor(fields, record, button, send, options) {
  const make = (f) => (f.fields ? h("details", { class: "more" }, h("summary", {}, f.title), f.fields.map(make)) : f.make(at(record, f.name)));
  let before;
  const e = form(async (v) => {
    const out = {};
    for (const f of flat(fields)) {
      if (v[f.name] === (record ? before[f.name] : "")) continue;
      if (f.put) f.put(out, v[f.name]);
      else put(out, f.name, f.read(v[f.name]));
    }
    await send(out);
  }, button, fields.filter(Boolean).map(make), options);
  // Only what somebody changes is sent, and so recorded as changed. This is as the
  // browser has it, which can differ from the record in such things as line ends.
  before = e.values();
  return e;
}

// change lets somebody change a record. etag is of the version that they see, so
// that they cannot undo what somebody else did in the meantime.
export function change(summary, path, { body, etag }, fields, button, said, options) {
  return h("details", {}, h("summary", {}, summary), options?.warning && h("p", {}, options.warning), editor(fields, body, button, async (out) => {
    if (Object.keys(out).length === 0) throw new Problem(0, { message: "Nothing here has changed." });
    await call("PATCH", path, out, etag);
    await go();
    say(said);
  }, options));
}

// create lets somebody make a record. where turns its name into the address of
// its page.
export function create(summary, path, fields, button, where, more = {}) {
  return h("details", {}, h("summary", {}, summary), editor(fields, null, button, async (out) => {
    const { body } = await call("POST", path, { ...out, ...more });
    goTo(where(body), `${body.name} was created.`);
  }));
}

// accountsOf returns a group's accounts, for those who may see them.
export async function accountsOf(group) {
  return (await get(`/v1/${seg(group)}/-/accounts?limit=1000`)).items;
}
