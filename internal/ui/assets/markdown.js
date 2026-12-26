// Markdown, as far as the guide uses it: headings, paragraphs, lists, tables, code,
// links and emphasis. It makes elements and not HTML, so that nothing in a text can
// become more than text.
import { h, copy } from "./lib.js";

// slug is what a heading is called in an address, which is as it is on GitHub.
export const slug = (text) => text.toLowerCase().replace(/[^\w\- ]/g, "").replaceAll(" ", "-");

const item = /^( *)([-*]|\d+\.) +/;
const starts = (line) => line.startsWith("```") || /^#{1,4} /.test(line) || line.startsWith("|") || item.test(line);

// blocks takes a text apart.
export function blocks(text) {
  const lines = text.split("\n"), out = [];
  for (let i = 0; i < lines.length;) {
    const line = lines[i];
    if (line.trim() === "") {
      i++;
    } else if (line.startsWith("```")) {
      const from = ++i;
      while (i < lines.length && !lines[i].startsWith("```")) i++;
      out.push({ kind: "code", info: line.slice(3).trim(), text: lines.slice(from, i++).join("\n") });
    } else if (/^#{1,4} /.test(line)) {
      const [marks, ...words] = line.split(" ");
      const title = words.join(" ");
      out.push({ kind: "heading", level: marks.length, text: title, id: slug(title) });
      i++;
    } else if (line.startsWith("|")) {
      const rows = [];
      for (; i < lines.length && lines[i].startsWith("|"); i++) rows.push(lines[i].replace(/^\||\|\s*$/g, "").split("|").map((c) => c.trim()));
      out.push({ kind: "table", head: rows[0], rows: rows.slice(2) });
    } else if (item.test(line)) {
      const ordered = /^\d/.test(line), items = [];
      while (i < lines.length && item.test(lines[i])) {
        const wide = lines[i].match(item)[0].length, inside = [lines[i++].slice(wide)];
        for (; i < lines.length && (lines[i].startsWith("  ") || (lines[i] === "" && lines[i + 1]?.startsWith("  "))); i++) inside.push(lines[i].slice(Math.min(wide, lines[i].search(/\S|$/))));
        items.push(blocks(inside.join("\n")));
        if (lines[i] === "" && item.test(lines[i + 1] ?? "")) i++;
      }
      out.push({ kind: "list", ordered, items });
    } else {
      const from = i++;
      while (i < lines.length && lines[i].trim() !== "" && !starts(lines[i])) i++;
      out.push({ kind: "text", text: lines.slice(from, i).join(" ") });
    }
  }
  return out;
}

// inline turns one piece of text into elements. link turns the address of a link
// into what an anchor needs.
export function inline(text, link) {
  const out = [], mark = /`([^`]+)`|\*\*(.+?)\*\*|\[([^\]]+)\]\(([^)]+)\)/g;
  let from = 0;
  for (const m of text.matchAll(mark)) {
    out.push(text.slice(from, m.index));
    from = m.index + m[0].length;
    if (m[1] !== undefined) out.push(h("code", {}, m[1]));
    else if (m[2] !== undefined) out.push(h("strong", {}, inline(m[2], link)));
    else out.push(h("a", link(m[4]), inline(m[3], link)));
  }
  out.push(text.slice(from));
  return out;
}

// commands shows something to copy.
export function commands(text) {
  const shown = h("pre", { tabindex: "0" }, h("code", {}, text));
  return h("div", { class: "commands" }, shown, h("button", { type: "button", class: "quiet", onclick: () => copy(text, shown) }, "Copy"));
}

export function render(all, link) {
  return all.map((b) => {
    switch (b.kind) {
      case "heading": return h(`h${b.level}`, { id: b.id }, inline(b.text, link));
      case "code": return b.info ? commands(b.text) : h("pre", { tabindex: "0" }, h("code", {}, b.text));
      case "table": return h("div", { class: "scroll" }, h("table", {},
        b.head.some((c) => c !== "") && h("thead", {}, h("tr", {}, b.head.map((c) => h("th", { scope: "col" }, inline(c, link))))),
        h("tbody", {}, b.rows.map((r) => h("tr", {}, r.map((c) => h("td", {}, inline(c, link))))))));
      case "list": return h(b.ordered ? "ol" : "ul", {}, b.items.map((x) => h("li", {}, x.length > 0 && x[0].kind === "text" ? [inline(x[0].text, link), render(x.slice(1), link)] : render(x, link))));
      default: return h("p", {}, inline(b.text, link));
    }
  });
}
