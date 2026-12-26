// The pages. Each is a function that gets what it needs, and returns a title and
// content.
import { h, get, all, call, form, field, time, date, shortTime, ago, span, count, size, say, copy, facts, tabled } from "./lib.js";
import { can, who, go, passwordForm, signOut } from "./app.js";
import { change, create, accountsOf, groupFields, channelFields, stageFields, publisherFields, subscriptionFields } from "./records.js";
import { credentials, parts } from "./manage.js";
import { script, meanings } from "./help.js";
import { publishing, publishersOf, limitOf, collecting, looking, queue, lengthOf } from "./files.js";

const seg = encodeURIComponent;
const channelPath = (g, c) => `/v1/${seg(g)}/${seg(c)}`;
const channelLink = (name) => h("a", { href: `#/${name}` }, name);
const minute = 60 * 1000, day = 1440 * minute;

const list = (first, ...rest) => rest.filter(Boolean).reduce((all, x) => [...all, ", ", x], [first]);

// ask says whom to ask about something.
function ask(x) {
  if (!x.team && !x.contact) return null;
  return [" Ask ", x.team || x.contact, x.team && x.contact ? ` (${x.contact})` : "", "."];
}

// What needs attention

const concern = {
  clock_jumped: (x) => ["lost", [h("span", { class: "subject" }, "The server's clock jumped"), `, ${ago(x.since)}.`,
    " Files are not deleted on account of it until an administrator accepts the clock, or 72 hours have passed.",
    who().administrator && [" ", h("a", { href: "#/-/settings" }, "Check the clock"), "."]]],
  files_damaged: (x) => ["lost", [h("span", { class: "subject" }, `${count(x.files, "stored file is", "stored files are")} damaged or missing.`),
    " Suspect the disk. The server's log says which they are. Uploading them again repairs them."]],
  missing_data: (x) => ["lost", [subject(x), " has lost files that it never collected, most recently ", ago(x.since), ".",
    x.files > 0 && ` ${count(x.files, "more is", "more are")} waiting.`]],
  late: (x) => ["late", [subject(x), ` has ${count(x.files, "file")} waiting, the oldest since `, time(x.since), ".",
    x.deadline && (new Date(x.deadline) > new Date() ? [" They are safe until ", time(x.deadline), "."] : " They can now be deleted when space is needed.")]],
  overdue: (x) => ["late", [subject(x, "publishers"), x.since ? [" has published nothing since ", time(x.since), ", which is longer than expected."] : " has never published anything, and was expected to."]],
  certificate_expiring: (x) => ["late", ["The certificate of ", h("span", { class: "subject" }, x.account), new Date(x.deadline) > new Date() ? " expires on " : " expired on ", time(x.deadline), ". After that it cannot sign in."]],
  no_readers: (x) => ["", [channelLink(`${x.group}/${x.channel}`), " has no subscription that is owed its files, so they are published for nobody."]],
  review_due: (x) => ["", ["It is time to ask whether ", subject(x), " is still needed."]],
};

function subject(x, kind = "subscriptions") {
  const name = kind === "subscriptions" ? x.subscription : x.publisher;
  return h("a", { class: "subject", href: `#/${x.group}/${x.channel}/${kind}/${name}` }, `${name} on ${x.group}/${x.channel}`);
}

function watch(items) {
  return h("ul", { class: "watch" }, items.map((x) => {
    const [how, text] = (concern[x.kind] ?? (() => ["", `${x.kind} ${x.group ?? ""}/${x.channel ?? ""}`]))(x);
    return h("li", { class: how || undefined }, h("p", {}, text, ask(x), x.silenced_until && [" Silenced until ", time(x.silenced_until), "."]));
  }));
}

// waitingForMe lists what somebody could collect now, or is null if there is
// nothing.
async function waitingForMe() {
  if (!who().roles.some((r) => r.role === "subscriber")) return null;
  const subs = (await all("/v1/~/subscriptions")).map((s) => [s, s.pending_messages - s.claimed_messages]).filter(([, n]) => n > 0);
  return subs.length === 0 ? null : h("ul", { class: "watch" }, subs.map(([s, n]) => h("li", {}, h("p", {},
    count(n, "file"), s.queue ? " in the queue " : " in ", h("a", { class: "subject", href: `#/${s.channel}/subscriptions/${s.name}` }, `${s.name} on ${s.channel}`), "."))));
}

export async function attention() {
  const { items } = await get("/v1/-/attention");
  const open = items.filter((x) => !x.silenced_until), silenced = items.filter((x) => x.silenced_until);
  const mine = await waitingForMe();
  const title = open.length > 0 ? count(open.length, "thing needs", "things need") + " attention" : mine ? "Files are waiting for you" : "Nothing needs attention";
  return {
    title, again: minute,
    content: [
      h("h1", {}, title),
      mine && [open.length > 0 && h("h2", {}, "Waiting for you"), mine, h("h2", {}, "Everything else")],
      open.length === 0 ? h("p", {}, "No files have waited for too long, and every publisher is on time. This page keeps itself up to date.")
        : h("p", { class: "soft" }, "The most urgent comes first. This page keeps itself up to date."),
      watch(open),
      silenced.length > 0 && [h("h2", {}, "Silenced"), h("p", { class: "soft" }, "Somebody is dealing with these, and has said when to ask again."), watch(silenced)],
    ],
  };
}

// Channels

const stages = {
  active: null, deprecated: "It is on its way out.", closed: "It takes no more files.", archived: "It is no longer in use.",
};

export async function channels() {
  const groups = await all("/v1/-/groups");
  const lists = await Promise.all(groups.map((g) => all(`/v1/${seg(g.name)}/-/channels`)));
  return {
    title: "Channels",
    content: [
      h("h1", {}, "Channels"),
      groups.map((g, i) => [
        h("h2", {}, h("a", { href: `#/${g.name}/-` }, g.title ? `${g.title} (${g.name})` : g.name)),
        channelTable(g.name, lists[i]),
      ]),
      who().administrator && [h("h2", {}, "Another group"), h("p", {}, "A group is an organisation, or a part of one. It has channels and accounts of its own."),
        create("Add a group", "/v1/-/groups", groupFields(true), "Create group", (g) => `#/${g.name}/-`)],
    ],
  };
}

export function channelTable(group, items) {
  if (items.length === 0) return h("p", {}, "It has no channels yet.");
  return [tabled(["Channel", "What it is for", "Team", "#Subscriptions"], items.map((c) => h("tr", {},
    h("td", { class: "name" }, h("a", { href: `#/${group}/${c.name}` }, c.name), c.stage !== "active" && h("div", { class: "late-text" }, c.stage)),
    h("td", {}, c.purpose), h("td", {}, c.team),
    h("td", { class: "number" }, c.readers === 0 ? h("span", { class: "late-text" }, "none") : c.readers)))), meanings("Subscriptions (number)", "Deprecated", "Closed", "Archived")];
}

const contact = (x) => list(x.team, x.contact);
const days = (n) => count(n, "day");

function retention(r) {
  const least = r.min_days === 0 ? "Files can be deleted as soon as space is needed" : `Every file is kept for at least ${days(r.min_days)}`;
  return `${least}${r.max_days === null ? ", and then until its space is needed." : `, and deleted after ${days(r.max_days)} at the latest.`}`;
}

function naming(n) {
  const all = [];
  if (n.pattern) all.push("Names must match ", h("code", {}, n.pattern), ". ");
  if (n.template) all.push("The final name is ", h("code", {}, n.template), ". ");
  if (n.duplicates === "refuse") all.push("No name can be used twice.");
  return all.length > 0 ? all : null;
}

export function health(x) {
  if (x.courtesy) return "Only looks";
  return {
    current: x.last_acknowledged ? h("span", { class: "well-text" }, "Current") : "Nothing yet",
    late: h("span", { class: "late-text" }, "Late"),
    missing_data: h("span", { class: "lost-text" }, "Missing data"),
  }[x.health] ?? x.health;
}

// lastCollected is when somebody was last known to have a file. For a courtesy
// subscription, nobody says that they received it.
const lastCollected = (s) => (s.courtesy ? s.last_fetched : s.last_acknowledged);

export async function channel(g, c) {
  const path = channelPath(g, c), manage = can.manage(g);
  const [impact, record, notes, messages, known] = await Promise.all([get(`${path}/impact`), call("GET", path), get(`${path}/notes?limit=20`), get(`${path}/messages?limit=10`), manage && accountsOf(g)]);
  const ch = record.body, name = `${g}/${c}`, open = ch.access === "open", over = ch.stage === "closed" || ch.stage === "archived";
  const readers = impact.subscriptions.filter((s) => !s.courtesy), courtesies = impact.subscriptions.filter((s) => s.courtesy);
  const mine = !over && can.publish(name) ? await publishersOf(name) : [];
  const latest = latestFiles(name, path, messages);
  const subscriptionPage = (s) => `#/${name}/subscriptions/${s.name}`, publisherPage = (p) => `#/${name}/publishers/${p.name}`;
  return {
    title: name,
    content: [
      h("p", { class: "trail" }, "Channel in ", h("a", { href: `#/${g}/-` }, g)),
      h("h1", {}, name), ch.title && h("p", {}, ch.title),
      ch.stage !== "active" && h("p", {}, h("span", { class: "late-text" }, `This channel is ${ch.stage}. `), stages[ch.stage], " ", ch.notice),
      facts([["What it is for", ch.purpose], ["What is in the files", ch.content], ["Team", contact(ch)], ["Keeping files", retention(ch.retention)],
        ["Names", naming(ch.naming)], ["Largest file", ch.max_file_bytes && size(ch.max_file_bytes)],
        ["Who can subscribe", open && "Anybody who has an account here."], ["Created", [time(ch.created), ` by ${ch.created_by}`]]]),
      manage && [
        change("Change this channel", path, record, channelFields(), "Save changes", "The channel was changed. How it was before is in the notes."),
        change("Close it down, or open it again", path, record, stageFields, "Change stage", "The stage was changed.",
          { warning: [readers.length === 0 ? "Nobody is owed its files." : `${count(readers.length, "subscription depends", "subscriptions depend")} on it. Below is whom to ask first.`,
            courtesies.length > 0 && ` ${count(courtesies.length, "other only looks", "others only look")} at it.`] }),
      ],

      h("h2", {}, "Who publishes to it"),
      impact.publishers.length === 0 ? h("p", {}, "Nobody can. It has no publishers.") : tabled(["Publisher", "What it sends", "Team", "Last published"], impact.publishers.map((p) => h("tr", {},
        h("td", { class: "name" }, h("a", { href: publisherPage(p) }, p.name)), h("td", {}, p.purpose), h("td", {}, contact(p)),
        h("td", {}, time(p.last_published), p.overdue && h("div", { class: "late-text" }, "Overdue"))))),
      impact.publishers.length > 0 && meanings("Overdue"),
      manage && !over && create("Add a publisher", `${path}/publishers`, publisherFields(true, g, known), "Create publisher", publisherPage),

      h("h2", {}, "Who would miss it"),
      readers.length === 0 && h("p", {}, courtesies.length === 0 ? "Nobody. It has no subscriptions." : "Nobody is owed its files. These only look at them."),
      impact.subscriptions.length > 0 && tabled(["Subscription", "What it is for", "Team", "Collecting", "Last collected", "#Waiting"], [...readers, ...courtesies].map((s) => h("tr", {},
        h("td", { class: "name" }, h("a", { href: subscriptionPage(s) }, s.name)),
        h("td", {}, s.purpose, s.depends && h("div", { class: "soft" }, `Depends on it: ${s.depends}`)), h("td", {}, contact(s)),
        h("td", {}, health(s), s.silenced_until && h("div", { class: "soft" }, "silenced")), h("td", {}, time(lastCollected(s))),
        h("td", { class: "number" }, !s.courtesy && s.pending_messages.toLocaleString("en-AU"))))),
      impact.subscriptions.length > 0 && meanings("Current", "Nothing yet", "Late", "Missing data", "Only looks", "Silenced", "Last collected", "Waiting (number)"),
      !over && manage && create("Add a subscription", `${path}/subscriptions`, subscriptionFields(true, g, known), "Create subscription", subscriptionPage),
      !over && !manage && open && create("Subscribe to this channel", `${path}/subscriptions`, subscriptionFields(true, g, null, { self: true }), "Subscribe", subscriptionPage, { accounts: [who().account] }),

      mine.length > 0 && [h("h2", {}, "Publish something"), publishing(name, mine, await limitOf(ch), () => latest.reload())],
      latest,
      notesOf(path, notes),
    ],
  };
}

// latestFiles lists what was published. Its reload gets the list again, without
// disturbing the rest of the page.
function latestFiles(name, path, first) {
  const box = h("div", {});
  const row = (m) => h("tr", {},
    h("td", { class: "name" }, h("a", { href: `#/${name}/messages/${m.message}` }, m.name), m.description && h("div", { class: "soft" }, m.description)),
    h("td", {}, time(m.published)), h("td", {}, m.publisher), h("td", { class: "number" }, m.fingerprint && size(lengthOf(m.fingerprint))), h("td", {}, progress(m)));
  const fill = ({ items, next }) => {
    const table = items.length === 0 ? h("p", {}, "Nothing has been published yet.") : tabled(["File", "Published", "By", "#Size", "Where it is up to"], items.map(row));
    const wrong = h("p", { class: "wrong", role: "alert" });
    const more = next && h("button", { type: "button", class: "quiet", onclick: async () => {
      wrong.textContent = "";
      try {
        const page = await get(`${path}/messages?limit=50&after=${seg(next)}`);
        table.querySelector("tbody").append(...page.items.map(row));
        if (!(next = page.next)) more.remove();
      } catch (err) {
        wrong.textContent = err.message;
      }
    } }, "Show older files");
    box.replaceChildren(h("h2", {}, "Latest files"), table, ...(more ? [more, wrong] : []));
  };
  fill(first);
  box.reload = async () => {
    if (box.isConnected) fill(await get(`${path}/messages?limit=10`));
  };
  return box;
}

// progress says what became of a file.
function progress(m) {
  if (m.withdrawn) return `Withdrawn: ${m.withdrawal_reason}`;
  const n = (...states) => m.deliveries.filter((d) => states.includes(d.state)).length;
  const done = n("acknowledged"), missed = n("missed");
  const parts = [`Collected by ${done} of ${m.deliveries.length}`];
  if (m.deliveries.length === 0) parts[0] = "Nobody was subscribed";
  if (missed > 0) parts.push(h("div", { class: "lost-text" }, `Missed by ${missed}`));
  if (m.content_missing) parts.push(h("div", { class: "lost-text" }, "The file is damaged or missing"));
  else if (!m.content_available) parts.push(h("div", { class: "soft" }, "The file is no longer kept"));
  return parts;
}

// Notes, which anybody can add

function notesOf(path, first) {
  const items = (ns) => ns.map((n) => h("li", {}, time(n.time), ` ${n.author}`, h("p", {}, n.text)));
  const ul = h("ul", { class: "notes" }, items(first.items));
  let next = first.next;
  const more = next && h("button", {
    type: "button", class: "quiet", onclick: async () => {
      const page = await get(`${path}/notes?limit=50&after=${seg(next)}`);
      ul.append(...items(page.items));
      if (!(next = page.next)) more.remove();
    },
  }, "Show older notes");
  return [
    h("h2", {}, "Notes"),
    first.items.length === 0 ? h("p", {}, "There are none yet. Write down what the next person will want to know.") : ul, more,
    h("details", {}, h("summary", {}, "Add a note"),
      form(async (v) => {
        await call("POST", `${path}/notes`, { text: v.text });
        await go();
        say("The note was added.");
      }, "Add note", field("text", "Note", { rows: 3, hint: "It cannot be changed or deleted afterwards." }))),
  ];
}

// Following up a subscription

// course draws when things happened, and when they will, to scale.
function course(stops) {
  stops = stops.filter(([t]) => t).map(([t, how, label]) => ({ at: new Date(t).getTime(), how, label })).sort((a, b) => a.at - b.at);
  const from = stops[0].at, to = stops.at(-1).at;
  const place = (at) => (to === from ? 50 : ((at - from) / (to - from)) * 100);
  const track = h("div", { class: "track", "aria-hidden": "true" });
  const put = (css, at, until) => {
    const e = h("div", { class: css });
    e.style.left = `${place(at)}%`;
    if (until) e.style.width = `${place(until) - place(at)}%`;
    track.append(e);
  };
  const oldest = stops.find((s) => s.how === "late"), now = stops.find((s) => s.how === "now");
  if (oldest && now.at > oldest.at) put("waiting", oldest.at, now.at);
  for (const s of stops) put(`stop ${s.how}`, s.at);
  return h("div", { class: "course" }, track, h("ol", {}, stops.map((s) => h("li", { class: s.how },
    h("span", { class: "soft" }, s.label), h("span", {}, s.how === "now" ? shortTime(s.at) : [time(new Date(s.at).toISOString()), h("span", { class: "soft" }, ago(s.at))])))));
}

// changed says what is different about a subscription, if anything is.
function changed(was, is) {
  if (["pending_messages", "claimed_messages", "oldest_pending", "last_acknowledged", "ended"].every((k) => is[k] === was[k])) return null;
  const n = is.pending_messages - is.claimed_messages;
  return `This has changed since you opened it. ${n === 0 ? "Nothing is waiting now." : `${count(n, "file is", "files are")} waiting now.`}`;
}

// news says so when a subscription is no longer as it is shown. look finds out, and
// returns what to say. It does not show the page again by itself, because somebody
// may be writing in it. Nor may look ask for the files: that goes on record as a
// sign that somebody is there.
function news(look) {
  const box = h("div", { role: "status" });
  const again = async () => {
    if (!box.isConnected) return;
    const text = !document.hidden && await look().catch(() => null); // and try again next time
    if (text) box.replaceChildren(h("div", { class: "news" }, h("p", {}, text), h("button", { type: "button", onclick: go }, "Show it as it is")));
    else setTimeout(again, minute);
  };
  setTimeout(again, minute);
  return box;
}

// commandsFor are the commands for a script that collects for a subscription.
function commandsFor(x, channel) {
  const me = who().account, account = x.accounts.includes(me) ? me : x.accounts[0], full = `${channel}/${x.name}`;
  if (x.queue) return script("collecting", account, { "lab/jobs/workers": full }, [["Then take files, one at a time, until there have been none for a minute:", "queue"]], ["collecting", "Sharing work", "sharing-work"]);
  if (x.courtesy) return script("collecting", account, { "lab/results/look": full }, [["Then fetch what is new since the last time:", "look"]], ["collecting", "Only looking", "only-looking"]);
  return script("collecting", account, { "lab/results/eli": full, "lab/results/subscriptions/eli": `${channel}/subscriptions/${x.name}` },
    [["Then collect whatever is waiting:", "collect"], ["Or do the same with curl alone:", "collect-curl"]], ["collecting", "From a script", "from-a-script"]);
}

export async function subscription(g, c, s) {
  const path = `${channelPath(g, c)}/subscriptions/${seg(s)}`, name = `${g}/${c}`;
  const manage = can.manage(g), mine = manage || can.subscribe(`${name}/${s}`);
  const [notes, record, known] = await Promise.all([get(`${path}/notes?limit=20`), call("GET", path), manage && accountsOf(g)]);
  const x = record.body, ended = Boolean(x.ended);
  const f = ended ? {} : await get(`${path}/follow-up`); // nothing follows once it has ended
  const newest = () => get(`${channelPath(g, c)}/messages?limit=1`).then(({ items }) => items[0]?.message);
  const latest = !ended && x.courtesy && (await newest());
  const collect = !ended && (x.courtesy ? can.subscribe(`${name}/${s}`) && await looking(path) : x.queue ? mine && await queue(path, `${name}/${s}`, can.subscribe(`${name}/${s}`)) : can.subscribe(`${name}/${s}`) && await collecting(path));
  const waiting = x.pending_messages > 0;
  const troubled = x.health !== "current";
  const how = f.usual_interval_hours;

  let state;
  if (ended) state = [`This subscription ended `, time(x.ended), "."];
  else if (x.courtesy) state = "It is a courtesy: it only shows what the channel has. Nothing is kept for it, and nobody is told if it stops.";
  else if (x.health === "current") state = [x.last_acknowledged ? h("span", { class: "well-text" }, "It is being collected.") : "Nothing has been collected yet.", waiting ? ` ${count(x.pending_messages, "file is", "files are")} waiting, ${size(x.pending_bytes)} in all.` : " Nothing is waiting."];
  else {
    state = [x.health === "late" ? h("span", { class: "late-text" }, "Files have waited too long.") : h("span", { class: "lost-text" }, `It has lost ${count(x.missed_messages, "file")} that nobody collected.`),
      waiting ? ` ${count(x.pending_messages, "is", "are")} waiting, ${size(x.pending_bytes)} in all.` : " Nothing is waiting now."];
  }

  const draft = !ended && h("div", { class: "draft", tabindex: "0", role: "group", "aria-label": "Draft message" }, f.draft);
  return {
    title: `${s} on ${name}`,
    content: [
      h("p", { class: "trail" }, "Subscription to ", channelLink(name)),
      h("h1", {}, s), x.title && h("p", {}, x.title),
      !ended && (x.courtesy ? news(async () => (await newest()) !== latest && "Something was published since you opened this.") : news(async () => changed(x, await get(path)))),
      h("p", {}, state, x.silenced_until && [" Alerts are silenced until ", time(x.silenced_until), "."]),
      !ended && !x.courtesy && course([
        [x.last_acknowledged, "well", "Last collected"], [x.last_missed, "lost", "Last lost files"],
        [x.oldest_pending, "late", "Oldest waiting since"], [new Date().toISOString(), "now", "Now"],
        [f.first_loss, "lost", new Date(f.first_loss) > new Date() ? "Safe until" : "No longer safe since"]]),
      facts([["What it is for", x.purpose], ["What depends on it", x.depends], ["Team", contact(x)], ["The channel is for", f.channel_purpose],
        ["Last asked for files", [time(x.last_seen), x.last_seen ? ` (${ago(x.last_seen)})` : ""]],
        x.courtesy && ["Last fetched a file", time(x.last_fetched)],
        ["Usually collects", how && `every ${span(how * 3600000)}`],
        x.queue && ["Queue", `Its subscribers share the work. ${count(x.claimed_messages, "file is", "files are")} being worked on.`],
        ["Accounts", [x.accounts.join(", "), !x.queue && !x.courtesy && x.accounts.length > 1 && h("div", { class: "soft" }, "They share one view: as soon as one of them has confirmed a file, it is gone for the others.")]],
        x.courtesy ? ["Shows", x.backlog ? "Every file that the channel has" : "Every file that the channel has, and that was published since this was created"] : ["Began with", x.backlog && "Every file that the channel still had"], ["Next review", x.review_by && date(x.review_by)], ["Created", [time(x.created), ` by ${x.created_by}`]]]),
      manage && !ended && change("Change this subscription", path, record, subscriptionFields(false, g, known, { courtesy: x.courtesy }), "Save changes", "The subscription was changed. How it was before is in the notes."),

      collect,
      !ended && x.accounts.length > 0 && commandsFor(x, name),

      !ended && [h("h2", {}, "Ask about it"),
        h("p", {}, troubled ? "This has what they need to know. Copy it, and send it however you usually reach them." : x.courtesy ? "Nothing depends on it, so there is seldom any need. This is for when you want to ask anyway." : "No files have waited for too long. This is for when you want to ask anyway."),
        draft,
        h("button", { type: "button", onclick: () => copy(f.draft, draft) }, "Copy message"),

        h("h2", {}, "Record the answer"),
        !mine && h("p", {}, `Only a channel manager of ${g}, or an administrator, can do most of this. You can add a note.`),
        manage && !x.courtesy && h("details", {}, h("summary", {}, "It is broken, and will be fixed"),
          form(async (v) => {
            await call("POST", `${path}/silence`, { until: v.until ? new Date(`${v.until}T09:00:00`).toISOString() : "", note: v.note });
            await go();
            say("Alerts are silenced.");
          }, "Silence alerts", [
            field("until", "Ask again on", { type: "date", value: localDate(new Date(Date.now() + 7 * day)), hint: "Until then there are no alerts about it. Files are still deleted when their time is up." }),
            field("note", "What is wrong, and who is dealing with it", { rows: 3, hint: "It becomes a note, for whoever looks next." })])),
        x.silenced_until && manage && h("details", {}, h("summary", {}, "It works again"),
          form(async (v) => {
            await call("POST", `${path}/silence`, { until: null, note: v.note });
            await go();
            say("Alerts are on again.");
          }, "Turn alerts on", field("note", "What happened", { rows: 2, hint: "It becomes a note, in case it happens again." }))),
        mine && h("details", {}, h("summary", {}, "It is not needed any more"),
          form(async (v) => {
            await call("POST", `${path}/end`, { reason: v.reason });
            await go();
            say("The subscription has ended.");
          }, "End subscription", [
            h("p", {}, x.courtesy ? "Nobody can look at files with it after that." : waiting ? `${count(x.pending_messages, "file is", "files are")} waiting, and will not be kept for it.` : "Nothing is waiting.", " This cannot be undone, and the name cannot be used again."),
            field("reason", "Why, and who said so", { rows: 3, hint: "It stays on record, for whoever wonders about it later." })], { grave: true })),
        manage && h("details", {}, h("summary", {}, "We are asking the wrong people"),
          form(async (v) => {
            await call("PATCH", path, { team: v.team, contact: v.contact }, record.etag);
            await go();
            say("The contact was changed. The old one is in the notes.");
          }, "Change contact", [field("team", "Team", { value: x.team, hint: "Who looks after it." }), field("contact", "Contact", { value: x.contact, hint: "A person, as a convenience. Teams last longer." })])),
        mine && x.review_by && h("details", {}, h("summary", {}, "It is still needed"),
          form(async (v) => {
            await call("POST", `${path}/reconfirm`, v.note ? { note: v.note } : {});
            await go();
            say("Confirmed.");
          }, "Confirm that it is needed", field("note", "Anything to add", { rows: 2, hint: "Such as who confirmed it. You can leave it empty." }))),
      ],
      notesOf(path, notes),
    ],
  };
}

function localDate(d) {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
}

export async function publisher(g, c, p) {
  const path = `${channelPath(g, c)}/publishers/${seg(p)}`, name = `${g}/${c}`;
  const manage = can.manage(g);
  const [record, notes, known] = await Promise.all([call("GET", path), get(`${path}/notes?limit=20`), manage && accountsOf(g)]);
  const x = record.body;
  return {
    title: `${p} on ${name}`,
    content: [
      h("p", { class: "trail" }, "Publisher to ", channelLink(name)),
      h("h1", {}, p), x.title && h("p", {}, x.title),
      h("p", {}, x.ended ? ["It ended ", time(x.ended), "."] : x.overdue ? h("span", { class: "late-text" }, "Nothing has arrived for longer than expected.")
        : x.expected_gap_hours ? h("span", { class: "well-text" }, "It is on time.") : "Nobody has said how often to expect files, so silence goes unnoticed."),
      facts([["What it sends", x.purpose], ["Team", contact(x)], ["Last published", [time(x.last_published), x.last_published ? ` (${ago(x.last_published)})` : ""]],
        ["Longest gap expected", x.expected_gap_hours && span(x.expected_gap_hours * 3600000)], ["Accounts", x.accounts.join(", ")], ["Created", [time(x.created), ` by ${x.created_by}`]]]),
      manage && !x.ended && [
        change("Change this publisher", path, record, publisherFields(false, g, known), "Save changes", "The publisher was changed. How it was before is in the notes."),
        h("details", {}, h("summary", {}, "It will publish nothing more"),
          form(async (v) => {
            await call("POST", `${path}/end`, { reason: v.reason });
            await go();
            say("The publisher has ended.");
          }, "End publisher", [
            h("p", {}, "Files that it has published stay. This cannot be undone, and the name cannot be used again."),
            field("reason", "Why, and who said so", { rows: 3, hint: "It stays on record, for whoever wonders about it later." })], { grave: true })),
      ],
      !x.ended && x.accounts.length > 0 && script("publishing", x.accounts.includes(who().account) ? who().account : x.accounts[0], { "lab/results:maker": `${name}:${p}` },
        [["Then send a file:", "publish"], ["Or do the same with curl alone:", "publish-curl"]], ["publishing", "From a script", "from-a-script"]),
      notesOf(path, notes),
    ],
  };
}

// You

export async function account() {
  const me = who();
  const subs = await all("/v1/~/subscriptions");
  return {
    title: me.account,
    content: [
      h("h1", {}, me.account),
      h("p", {}, me.administrator ? "You are an administrator, so you can do anything." : me.roles.length === 0 ? "You have no part in anything yet. You can see every channel, and add notes." : "You have a part in these. You can see every other channel too, and add notes."),
      parts(me.roles),
      subs.length > 0 && [h("h2", {}, "Your subscriptions"), h("div", { class: "scroll" }, h("table", {},
        h("thead", {}, h("tr", {}, ["Subscription", "Collecting", "Last collected"].map((t) => h("th", { scope: "col" }, t)))),
        h("tbody", {}, subs.map((s) => h("tr", {}, h("td", { class: "name" }, h("a", { href: `#/${s.channel}/subscriptions/${s.name}` }, `${s.name} on ${s.channel}`)), h("td", {}, health(s)), h("td", {}, time(lastCollected(s)))))))), meanings("Current", "Nothing yet", "Late", "Missing data", "Only looks", "Last collected")],
      await credentials("/v1/~/credentials", me.account, false),
      me.method === "session" ? [
        h("h2", {}, "Your password"),
        h("details", {}, h("summary", {}, "Change your password"), passwordForm("Current password", async () => {
          await go();
          say("Your password was changed. You were signed out everywhere else.");
        })),
        h("button", { type: "button", class: "quiet", onclick: signOut }, "Sign out"),
      ] : h("p", { class: "soft" }, `Your browser identifies you with a ${me.method === "certificate" ? "certificate" : "secret"}, so there is nothing to sign out of.`),
    ],
  };
}
