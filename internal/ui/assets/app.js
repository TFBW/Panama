// The browser UI. It has no abilities of its own: all that it does, it does with
// the API that every other program uses.
import { h, get, call, Problem, form, field, say, sentence } from "./lib.js";
import { attention, channels, channel, subscription, publisher, account } from "./pages.js";
import { group, groupAccount, audit, server } from "./manage.js";
import { files, message, hasFiles, belong, forget, tell } from "./files.js";

const main = document.getElementById("main");
let me = null;
let turn = 0; // so that a page that took too long does not replace a later one
let refresh;

// Addresses are laid out as in the API, so that names never collide with them.
const routes = [
  [/^$/, attention, "attention"],
  [/^-\/channels$/, channels, "channels"],
  [/^-\/audit$/, () => audit(), "history"],
  [/^-\/settings$/, server, "server"],
  [/^~$/, account, "account"],
  [/^~\/files$/, files, "files"],
  [/^([^/]+)\/-$/, group, "channels"],
  [/^([^/]+)\/-\/audit$/, audit, "channels"],
  [/^([^/]+)\/-\/accounts\/([^/]+)$/, groupAccount, "channels"],
  [/^([^/]+)\/([^/]+)$/, channel, "channels"],
  [/^([^/]+)\/([^/]+)\/subscriptions\/([^/]+)$/, subscription, "channels"],
  [/^([^/]+)\/([^/]+)\/messages\/([^/]+)$/, message, "channels"],
  [/^([^/]+)\/([^/]+)\/publishers\/([^/]+)$/, publisher, "channels"],
];

function insecure() {
  const local = ["localhost", "127.0.0.1", "[::1]"].includes(location.hostname);
  return location.protocol === "http:" && !local &&
    h("div", { class: "warning" }, h("p", {}, "This connection is not encrypted. Anyone who can watch the network can do what you can do here."));
}

function top(where) {
  const link = (href, text, name) => h("a", { href, "aria-current": where === name ? "page" : undefined }, text);
  document.getElementById("top").replaceChildren(...[
    insecure(),
    h("nav", { "aria-label": "Main" }, h("span", { class: "name" }, "Panama"),
      me && !me.password_change_required && [link("#/", "Attention", "attention"), link("#/-/channels", "Channels", "channels"),
        ...(hasFiles() ? [h("a", { href: "#/~/files", "aria-current": where === "files" ? "page" : undefined }, "Files", h("span", { id: "sending" }))] : []),
        ...(me.administrator ? [link("#/-/audit", "History", "history"), link("#/-/settings", "Server", "server")] : []),
        h("span", { class: "me" }), link("#/~", me.account, "account")]),
  ].filter(Boolean));
  tell();
}

function show(title, ...content) {
  document.title = title === "Panama" ? title : `${title} - Panama`;
  const inside = main.contains(document.activeElement);
  main.replaceChildren(...content.flat(Infinity).filter(Boolean));
  if (inside) main.focus({ preventScroll: true }); // because what had the focus is gone
}

function signIn(why) {
  me = null;
  top();
  show("Sign in", h("div", { class: "sign-in" },
    h("h1", {}, "Sign in to Panama"),
    why && h("p", {}, why),
    form(async (v) => {
      me = (await call("POST", "/v1/~/session", v)).body;
      go();
    }, "Sign in", [
      field("account", "Account", { hint: "Your group and name, such as it/alice", autocomplete: "username", autocapitalize: "none", spellcheck: "false", required: true }),
      field("password", "Password", { type: "password", autocomplete: "current-password", required: true }),
    ]),
    h("p", { class: "soft" }, "If you have no password, or have forgotten it, an administrator can give you a temporary one.")));
  main.querySelector("input").focus();
}

function choosePassword() {
  top();
  show("Choose a password", h("div", { class: "sign-in" },
    h("h1", {}, "Choose a password"),
    h("p", {}, "The one that you were given is temporary."),
    passwordForm("The temporary password", () => {
      me.password_change_required = false;
      say("Your password is set.");
      go();
    })));
}

// passwordForm changes the password, and then calls done.
export function passwordForm(current, done) {
  return form(async (v) => {
    if (v.new !== v.again) throw Object.assign(new Problem(0, { message: "These two are not the same." }), { field: "again" });
    await call("PUT", "/v1/~/password", { current: v.current, new: v.new });
    done();
  }, "Set password", [
    h("input", { type: "text", name: "account", value: me.account, autocomplete: "username", hidden: true }), // for password managers
    field("current", current, { type: "password", autocomplete: "current-password", required: true }),
    field("new", "New password", { type: "password", autocomplete: "new-password", required: true, hint: "At least 12 characters. A few unrelated words will do." }),
    field("again", "New password again", { type: "password", autocomplete: "new-password", required: true }),
  ]);
}

export async function signOut() {
  try {
    await call("DELETE", "/v1/~/session");
  } catch (err) {
    if (err.status !== 401) throw err;
  }
  belong(null);
  history.replaceState(null, "", "#/"); // whoever is next need not start here
  signIn("You have signed out.");
}

// can says what somebody may do, only to decide what to offer. The server decides
// what is done.
export const can = {
  manage: (group) => me.administrator || me.roles.some((r) => r.role === "channel_manager" && r.on === group),
  publish: (channel) => me.roles.some((r) => r.role === "publisher" && r.on === channel),
  subscribe: (name) => me.roles.some((r) => r.role === "subscriber" && r.on === name),
};
export const who = () => me;

// goTo opens another page, and says something there.
let next = "";
export function goTo(address, text) {
  next = text;
  location.hash = address;
}

export async function go() {
  const now = ++turn;
  clearTimeout(refresh);
  try {
    const is = await get("/v1/~"); // every time, because roles come and go
    if (now !== turn) return;
    me = is;
    belong(me.account);
  } catch (err) {
    if (now !== turn) return;
    if (err.status === 401) return signIn((me || err.code === "session_ended") && "You were signed out, because you were away for a while.");
    return failed(err);
  }
  if (me.password_change_required) return choosePassword();
  const path = location.hash.replace(/^#\/?/, "");
  for (const [pattern, page, where] of routes) {
    const found = path.match(pattern);
    if (!found) continue;
    top(where);
    try {
      const out = await page(...found.slice(1).map(decodeURIComponent));
      if (now !== turn) return;
      show(out.title, out.content);
      if (out.again) refresh = setTimeout(() => document.hidden ? later() : go(), out.again);
    } catch (err) {
      if (now !== turn) return;
      if (err.status === 401) return signIn("You were signed out, because you were away for a while.");
      failed(err);
    }
    return;
  }
  top();
  show("No such page", h("h1", {}, "There is no such page"), h("p", {}, h("a", { href: "#/" }, "See what needs attention")));
}

// later waits until somebody looks again.
function later() {
  document.addEventListener("visibilitychange", go, { once: true });
}

function failed(err) {
  if (!(err instanceof Problem)) console.error(err);
  show("Something went wrong", h("div", { class: "failed", role: "alert" },
    h("h1", {}, err.status === 404 ? "That is not here" : "This page could not be shown"),
    h("p", {}, sentence(err.message)),
    err.status === 0 && h("p", {}, "This page keeps trying."),
    h("button", { type: "button", onclick: go }, "Try again")));
  if (err.status === 0) refresh = setTimeout(go, 5000);
}

document.querySelector(".skip").addEventListener("click", (event) => {
  event.preventDefault(); // or it would look like the address of a page
  main.focus();
});
window.addEventListener("hashchange", async () => {
  const text = next;
  next = "";
  say(""); // that was about another page
  forget();
  await go();
  if (text) say(text);
  window.scrollTo(0, 0);
  main.focus({ preventScroll: true }); // so that a screen reader starts there
});
go();
