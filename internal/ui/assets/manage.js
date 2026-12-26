// The pages for looking after groups, accounts and the server, and for seeing who
// did what.
import { h, get, all, call, Problem, form, field, choice, time, ago, span, count, say, sure, busy, copy, facts, tabled } from "./lib.js";
import { can, who, go } from "./app.js";
import { change, create, accountsOf, groupFields, accountFields, channelFields } from "./records.js";
import { channelTable } from "./pages.js";
import { meanings, about as helpAbout } from "./help.js";

const seg = encodeURIComponent;
const accountLink = (name) => h("a", { href: `#/${name.replace("/", "/-/accounts/")}` }, name);

// Groups

export async function group(g) {
  const path = `/v1/${seg(g)}/-`, manage = can.manage(g), admin = who().administrator;
  const [record, channels, accounts, grants] = await Promise.all([call("GET", path), all(`${path}/channels`), manage && all(`${path}/accounts`), manage && get(`${path}/roles`)]);
  const x = record.body;
  return {
    title: x.title || g,
    content: [
      h("p", { class: "trail" }, "Group"),
      h("h1", {}, g), x.title && h("p", {}, x.title),
      facts([["Team", [x.team, x.contact].filter(Boolean).join(", ")], ["Created", [time(x.created), ` by ${x.created_by}`]]]),
      admin && change("Change this group", path, record, groupFields(), "Save changes", "The group was changed."),

      h("h2", {}, "Channels"),
      channelTable(g, channels),
      manage && create("Add a channel", `${path}/channels`, channelFields(true), "Create channel", (c) => `#/${g}/${c.name}`),

      !manage && h("p", { class: "soft" }, "Only a channel manager of this group, or an administrator, can see its accounts and its history."),
      manage && [
        h("h2", {}, "Accounts"),
        h("p", {}, "These are the people and systems that belong to this group. Each can have a part in channels of any group."),
        accounts.length === 0 ? h("p", {}, "There are none yet.") : tabled(["Account", "What it is", "Team", "Last seen"], accounts.map((a) => h("tr", {},
          h("td", { class: "name" }, h("a", { href: `#/${g}/-/accounts/${a.name}` }, a.name), a.title && h("div", { class: "soft" }, a.title)),
          h("td", {}, a.kind === "person" ? "Person" : "System", a.administrator && ", administrator", a.believed_from.length > 0 && h("div", { class: "soft" }, "Needs no proof from some places"), a.disabled && h("div", { class: "late-text" }, "Disabled")),
          h("td", {}, [a.team, a.contact].filter(Boolean).join(", ")), h("td", {}, time(a.last_seen))))),
        accounts.length > 0 && meanings("Last seen"),
        admin && create("Add an account", `${path}/accounts`, accountFields(true), "Create account", (a) => `#/${g}/-/accounts/${a.name}`),

        h("h2", {}, "Who manages its channels"),
        grants.length === 0 ? h("p", {}, "Only administrators.") : tabled(["Account", "Since", ""], grants.map((r) => h("tr", {},
          h("td", { class: "name" }, r.account), h("td", {}, time(r.granted), ` by ${r.granted_by}`),
          h("td", {}, admin && sure("Take this away", `Shall ${r.account} no longer manage channels here?`, "Take it away", async () => {
            await call("DELETE", `${path}/roles/${seg(r.id)}`);
            await go();
            say(`${r.account} no longer manages channels here.`);
          }))))),
        admin && h("details", {}, h("summary", {}, "Let somebody manage them"),
          form(async (v) => {
            await call("POST", `${path}/roles`, { account: v.account.trim(), role: "channel_manager" });
            await go();
            say(`${v.account.trim()} now manages channels here.`);
          }, "Make channel manager", [
            h("p", {}, "They can create, change and close channels in this group, decide who publishes and subscribes, and see its accounts and history."),
            accountField(g)])),

        h("h2", {}, "History"),
        h("p", {}, h("a", { href: `#/${g}/-/audit` }, "See who changed what in this group")),
      ],
    ],
  };
}

const accountField = (g) => field("account", "Account", { hint: `In full, such as ${g}/bob. It can belong to any group.`, spellcheck: "false", autocapitalize: "none", autocomplete: "off" });

// Accounts

// parts lists what an account has a part in, given its roles.
export function parts(roles) {
  if (roles.length === 0) return null;
  return h("ul", {}, roles.map(({ role, on }) => {
    const link = (address, text) => h("a", { href: `#/${address}` }, text);
    const [g, c, s] = on.split("/");
    return h("li", {}, {
      channel_manager: () => ["Manages the channels of ", link(`${g}/-`, g)],
      publisher: () => ["Publishes to ", link(on, on)],
      subscriber: () => ["Collects from ", link(`${g}/${c}`, `${g}/${c}`), " as ", link(`${g}/${c}/subscriptions/${s}`, s)],
    }[role]?.() ?? `${role} on ${on}`);
  }));
}

export async function groupAccount(g, a) {
  const path = `/v1/${seg(g)}/-/accounts/${seg(a)}`, name = `${g}/${a}`, admin = who().administrator;
  const [record, roles] = await Promise.all([call("GET", path), get(`${path}/roles`)]);
  const x = record.body, person = x.kind === "person", self = who().account === name;
  const set = (disabled, said) => async () => {
    await call("PATCH", path, { disabled }, record.etag);
    await go();
    say(said);
  };
  return {
    title: name,
    content: [
      h("p", { class: "trail" }, "Account in ", h("a", { href: `#/${g}/-` }, g)),
      h("h1", {}, name), x.title && h("p", {}, x.title),
      x.disabled ? h("p", {}, h("span", { class: "late-text" }, "It is disabled,"), " so it can do nothing.") : h("p", {}, x.last_seen ? ["It was last seen ", time(x.last_seen), `, ${ago(x.last_seen)}.`] : "It has never been seen."),
      facts([["What it is", person ? "A person" : "A system"], ["Believed without proof", x.believed_from.length > 0 && [x.believed_from.map((p) => h("div", {}, h("code", {}, p))), h("div", { class: "soft" }, x.administrator ? "Not while it is an administrator." : "Whatever has one of these addresses can pass for it.")]],
        ["Team", [x.team, x.contact].filter(Boolean).join(", ")],
        ["Most in staging", x.staging_quota_bytes !== null && `${(x.staging_quota_bytes / 1e6).toLocaleString("en-AU")} MB`], ["Created", [time(x.created), ` by ${x.created_by}`]]]),

      h("h2", {}, "What it has a part in"),
      x.administrator && h("p", {}, "It is an administrator, so it can do anything."),
      parts(roles) ?? (!x.administrator && h("p", {}, "Nothing. No channel would notice if it went away.")),

      admin && [
        await credentials(`${path}/credentials`, name, true, x.believed_from.length > 0 && !x.administrator),
        h("h2", {}, "Change it"),
        change("Change this account", path, record, accountFields(), "Save changes", "The account was changed."),
        person && h("details", {}, h("summary", {}, "Give a temporary password"),
          h("p", {}, "It replaces any password that they have, and signs them out everywhere. It lasts 7 days, and the first thing that it asks of them is to choose their own."),
          making("Make a temporary password", async () => {
            const { body } = await call("POST", `${path}/password`);
            return ["The temporary password", body.password, h("p", {}, "It works until ", time(body.expires), ". Give it to nobody else, and not with the name of the account.")];
          })),
        h("details", {}, h("summary", {}, x.administrator ? "Take away that it is an administrator" : "Make it an administrator"),
          x.administrator
            ? [h("p", {}, self ? "This is you. You will not be able to undo it." : "It keeps whatever other part it has in things."),
              sure("Take it away", `Shall ${name} no longer be an administrator?`, "Take it away", async () => {
                await call("DELETE", `/v1/-/administrators/${seg(g)}/${seg(a)}`);
                await go();
                say(`${name} is no longer an administrator.`);
              })]
            : [h("p", {}, "Administrators can do anything on this server, in every group. To look after the channels of one group, a channel manager is enough.", x.believed_from.length > 0 && " From then on it has to prove who it is, so make it a secret first."),
              sure("Make it an administrator", `Shall ${name} be able to do anything?`, "Make it an administrator", async () => {
                await call("POST", "/v1/-/administrators", { account: name });
                await go();
                say(`${name} is an administrator.`);
              })]),
        h("details", {}, h("summary", {}, x.disabled ? "Let it work again" : "Disable this account"),
          x.disabled ? [h("p", {}, "Its secrets, certificates and password work as they did before."), sure("Enable it", `Shall ${name} work again?`, "Enable it", set(false, `${name} works again.`))]
            : [h("p", {}, self && "This is you. ", "It can no longer sign in, publish or collect, from now on. Nothing is deleted, and you can enable it again. ",
              roles.length > 0 && `It has a part in ${count(roles.length, "thing")}, listed above. Whatever nobody else does there will stop.`),
            sure("Disable it", `Shall ${name} stop working now?`, "Disable it", set(true, `${name} is disabled.`))]),
      ],
    ],
  };
}

// making is a button that makes something that is shown only once. It stays there
// until whoever asked for it says that they have it, or goes elsewhere.
function making(label, make) {
  const box = h("div", { class: "making" });
  const wrong = h("p", { class: "wrong", role: "alert" });
  box.append(h("button", { type: "button", onclick: async (event) => {
    if (busy(event.target, true)) return;
    wrong.textContent = "";
    try {
      box.replaceChildren(once(...await make()));
      box.firstChild.focus();
    } catch (err) {
      if (!(err instanceof Problem)) console.error(err);
      wrong.textContent = err.message;
      busy(event.target, false);
    }
  } }, label), wrong);
  return box;
}

// once shows something that nobody will see again.
function once(title, text, ...more) {
  const shown = h("p", { class: "code" }, text);
  return h("div", { class: "once", tabindex: "-1" }, h("p", {}, `${title} is shown only once. Copy it now.`), shown,
    h("button", { type: "button", onclick: () => copy(text, shown) }, "Copy"), ...more, h("div", {}, h("button", { type: "button", class: "quiet", onclick: go }, "I have it")));
}

// Secrets and certificates

// credentials shows what an account can identify itself with. certificates is
// whether they can be registered here, which only administrators do. stated is whether
// the account can do without any of them.
export async function credentials(path, account, certificates, stated) {
  const [items, settings] = await Promise.all([get(path), certificates && get("/v1/-/settings")]);
  const own = !certificates;
  const place = h("div", {});
  const maker = h("details", {}, h("summary", {}, "Make a secret"), form(async (v) => {
    const { body } = await call("POST", path, { type: "secret", title: v.title });
    const config = `user = "${account}:${body.secret}"\n`;
    place.replaceChildren(once("The secret", body.secret,
      h("button", { type: "button", class: "quiet", onclick: () => save(`${account.replace("/", "-")}.curlrc`, config) }, "Save as a file for curl"),
      h("p", {}, "The file is for ", h("code", {}, "curl -K"), " and ", h("code", {}, "panama.sh"), ". Keep it where only that program can read it."),
      helpAbout(["accounts", "Secrets", "secrets"])));
    maker.remove(); // or a second one might take its place, unseen
    place.firstChild.focus();
    place.scrollIntoView({ block: "center" });
  }, "Make secret", field("title", "Title", { hint: "What will use it, and where, so that you know which one to revoke." })));
  return [
    h("h2", {}, certificates ? "Secrets and certificates" : "Your secrets"),
    own && h("p", {}, "A secret lets a program do what you can do. Make one for each program, so that you can revoke it by itself."),
    stated && h("p", {}, "It needs none of these from the places listed above."),
    place,
    items.length === 0 ? h("p", {}, own ? "You have none." : stated ? "It has none." : "It has none, so no program can use it.") : tabled(["Title", "What it is", "Created", "Last used", ""], items.map((c) => h("tr", {},
      h("td", { class: "name" }, c.title, h("div", { class: "soft" }, c.id)),
      h("td", {}, kindOf(c)), h("td", {}, time(c.created), ` by ${c.created_by}`), h("td", {}, time(c.last_used)),
      h("td", {}, sure("Revoke", `Revoke \u201c${c.title}\u201d? Whatever uses it stops working.`, "Revoke it", async () => {
        await call("DELETE", `${path}/${seg(c.id)}`);
        await go();
        say(`\u201c${c.title}\u201d was revoked.`);
      }))))),
    maker,
    certificates && h("details", {}, h("summary", {}, "Register a certificate"),
      [settings.transfer, settings.management].every((p) => p.client_certificates === "off") && h("p", {}, h("span", { class: "late-text" }, "This server accepts no certificates for now."), " Its settings decide that, with ", h("code", {}, "client_certificates"), "."),
      certificateForm(path, settings.client_cas ?? [])),
  ];
}

function kindOf(c) {
  if (c.type === "secret") return "Secret";
  const from = c.ca ? `${c.subject ?? c.dns_name}, from ${c.ca}` : "Itself";
  return ["Certificate", h("div", { class: "soft" }, from), c.certificate_expires && h("div", { class: new Date(c.certificate_expires) < Date.now() + 30 * 86400000 ? "late-text" : "soft" }, "Expires ", time(c.certificate_expires))];
}

function certificateForm(path, cas) {
  const known = cas.length > 0;
  return form(async (v) => {
    const out = { type: "certificate" };
    for (const [k, x] of Object.entries(v)) if (x.trim() !== "") out[k] = x.trim();
    await call("POST", path, out);
    await go();
    say("The certificate was registered.");
  }, "Register certificate", [
    field("title", "Title", { hint: "What will use it, and where." }),
    known && h("p", {}, "Either say which certificates from a CA belong to this account, which goes on working when they are renewed, or give the certificate itself."),
    known && choice("ca", "Issued by", [["", "None of these: the certificate itself is below"], ...cas.map((c) => [c.name, c.name])], { hint: "These are the CAs that the server's settings list for clients." }),
    known && field("subject", "With this subject", { hint: "Exactly as it is in the certificate, such as CN=site1,O=isp-ops.", spellcheck: "false", autocapitalize: "none" }),
    known && field("dns_name", "Or with this DNS name", { hint: "One of those in the certificate, such as site1.example.", spellcheck: "false", autocapitalize: "none" }),
    field("certificate", "The certificate itself", { rows: 5, class: "code", hint: "The text that begins with BEGIN CERTIFICATE. Never the private key.", spellcheck: "false" }),
  ]);
}

function save(name, text) {
  const url = URL.createObjectURL(new Blob([text], { type: "text/plain" }));
  h("a", { href: url, download: name }).click();
  setTimeout(() => URL.revokeObjectURL(url), 60000);
}

// History

// subject links to whatever an event is about.
function about(e) {
  const kind = e.type.split(".")[0], s = e.subject;
  const link = (address) => h("a", { href: `#/${address}` }, s);
  if (kind === "group") return link(`${s}/-`);
  if (["account", "credential", "role", "administrator", "password", "session"].includes(kind)) return accountLink(s);
  if (s.includes(":")) return link(s.replace(":", "/publishers/"));
  const names = s.split("/");
  if (names.length === 3) return link(`${names[0]}/${names[1]}/subscriptions/${names[2]}`);
  return names.length === 2 ? link(s) : s;
}

const fileLink = (e) => h("a", { href: `#/${e.subject}/messages/${e.data.message}` }, e.data.name);

// Each says what somebody did, after their name.
const deeds = {
  "administrator.added": (x) => ["made ", x, " an administrator"],
  "administrator.removed": (x) => ["took away that ", x, " is an administrator"],
  "role.granted": (x, d) => ["made ", x, ` a ${d.role.replaceAll("_", " ")}`],
  "role.revoked": (x, d) => ["took away that ", x, ` is a ${d.role.replaceAll("_", " ")}`],
  "credential.created": (x, d) => ["gave ", x, ` a ${d.type}`],
  "credential.revoked": (x, d) => [`revoked a ${d.type} of `, x],
  "password.reset": (x) => ["gave ", x, " a temporary password"],
  "password.changed": () => ["chose a new password"],
  "session.started": (x, d) => ["signed in", d.from && ` from ${d.from}`],
  "message.withdrawn": (x, d, e) => ["withdrew ", fileLink(e), " from ", x],
  "message.requeued": (x) => ["put a file back in the queue of ", x],
  "message.read": (x, d, e) => ["downloaded ", fileLink(e), " from ", x, " as an administrator"],
  "message.supplied": (x, d, e) => ["supplied ", fileLink(e), " again on ", x],
  "publisher.ended": (x) => ["ended publisher ", x],
  "subscription.ended": (x) => ["ended subscription ", x],
  "subscription.silenced": (x, d) => (d.until ? ["silenced alerts about ", x, " until ", time(d.until)] : ["turned alerts about ", x, " on again"]),
  "subscription.reconfirmed": (x) => ["confirmed that ", x, " is still needed"],
  "channel.dumped": (x, d) => ["made a copy of ", x, ", to move it elsewhere", d.credentials && ", with its credentials"],
  "clock.accepted": (x, d) => [`accepted that the clock had jumped by ${span(d.seconds * 1000)}`],
};

function deed(e) {
  const d = e.data ?? {}, x = about(e), [kind, what] = e.type.split(".");
  const said = deeds[e.type]?.(x, d, e) ?? [`${what} ${kind} `, x]; // such as "changed channel isp/logs"
  // Why it was done, or what it was before.
  const more = d.reason || d.note || d.title || d.changes?.join("; ") || (d.accounts?.length && `Accounts: ${d.accounts.join(", ")}`);
  return h("li", {}, time(e.time), " ", h("span", { class: "who" }, e.account), " ", said, ".", more && h("p", { class: "soft" }, more));
}

export async function audit(g) {
  const path = g ? `/v1/${seg(g)}/-/audit` : "/v1/-/audit";
  const first = await get(`${path}?limit=50`);
  const list = h("ul", { class: "notes" }, first.items.map(deed));
  let next = first.next;
  const wrong = h("p", { class: "wrong", role: "alert" });
  const more = next && h("button", { type: "button", class: "quiet", onclick: async () => {
    wrong.textContent = "";
    try {
      const page = await get(`${path}?limit=100&after=${seg(next)}`);
      list.append(...page.items.map(deed));
      if (!(next = page.next)) more.remove();
    } catch (err) {
      wrong.textContent = err.message;
    }
  } }, "Show older");
  const title = g ? `History of ${g}` : "History";
  return {
    title,
    content: [
      g && h("p", { class: "trail" }, "Group ", h("a", { href: `#/${g}/-` }, g)),
      h("h1", {}, title),
      h("p", { class: "soft" }, "Who changed what, the latest first. Files are not here: each channel shows what became of its own."),
      first.items.length === 0 ? h("p", {}, "Nothing has been changed yet.") : list, more, wrong,
    ],
  };
}

// The server

// settingsOf turns settings into a list of names and values.
const settingsOf = (x, before = "") => Object.entries(x).flatMap(([k, v]) => {
  const name = before + k;
  if (Array.isArray(v)) return [[name, v.length === 0 ? "none" : v.map((i) => (typeof i === "object" ? [i.name, ...Object.entries(i).filter(([k, x]) => k !== "name" && x).map(([, x]) => x)].join(", ") : String(i))).join("\n")]];
  if (v !== null && typeof v === "object") return settingsOf(v, `${name}: `);
  return [[name, v === "" || v === null ? "not set" : String(v)]];
});

export async function server() {
  const [settings, clock, administrators, { version }] = await Promise.all([get("/v1/-/settings"), get("/v1/-/clock"), get("/v1/-/administrators"), get("/v1/-/util/version")]);
  const jumped = Boolean(clock.detected);
  return {
    title: "Server",
    content: [
      h("h1", {}, "Server"),
      h("p", {}, "This is Panama ", h("code", {}, version), "."),
      h("h2", {}, "Administrators"),
      h("p", {}, "They can do anything. Open an account to change that."),
      h("ul", {}, administrators.map((a) => h("li", {}, accountLink(a)))),

      h("h2", {}, "Clock"),
      jumped ? [
        h("p", {}, h("span", { class: "lost-text" }, `The server's clock jumped by ${span(clock.jump_seconds * 1000)}.`), " It now says ", time(clock.time), ". Going by the time that has passed since, it should be ", time(clock.trusted_time), "."),
        h("p", {}, "Until this is settled, no files are deleted because of their age. If the clock is wrong, correct it on the server, and this goes away. If it is right, accept it.", clock.accepted_at && [" That happens by itself ", time(clock.accepted_at), "."]),
        sure("The clock is right", "Files that are past their time by this clock will be deleted.", "Accept the clock", async () => {
          await call("POST", "/v1/-/clock/accept");
          await go();
          say("The clock was accepted.");
        }),
      ] : h("p", {}, "It agrees with the time that has passed. It says ", time(clock.time), "."),

      h("h2", {}, "Settings"),
      h("p", {}, "These come from ", h("code", {}, "panama.yaml"), " on the server, which is the only place to change them."),
      facts(settingsOf(settings)),
    ],
  };
}
