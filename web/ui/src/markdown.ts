/**
 * Renders the small part of Markdown that gosint itself writes.
 *
 * The comparison of two scans is worded once, in Go, and printed as Markdown
 * by the command line. The page shows that same text instead of composing
 * its own, so the two cannot tell different stories about what changed. This
 * is the piece that turns it into markup.
 *
 * It is not a Markdown implementation and must not grow into one. It knows
 * exactly what that renderer emits: headings, paragraphs, bullets two levels
 * deep, pipe tables, bold, code spans, backslash escapes and the two entities
 * the renderer writes for angle brackets. There are no links, no images and
 * no raw HTML, which is the point: the text quotes repository names, commit
 * subjects and error bodies chosen by the scanned account, and every
 * character of it is escaped on the way out. The only tags in the result are
 * the ones written in this file.
 */

import { escapeHtml } from "./format";

/** Inline text: escapes everything, then applies bold and code. */
export function inline(text: string): string {
  let out = "";
  let bold = false;
  let i = 0;
  while (i < text.length) {
    const ch = text[i] as string;

    // A backslash makes the next character plain text. This is how the
    // renderer stops a repository called **x** from turning bold.
    if (ch === "\\" && i + 1 < text.length) {
      out += escapeHtml(text[i + 1] as string);
      i += 2;
      continue;
    }
    if (ch === "`") {
      const end = closing(text, i + 1, "`");
      if (end > 0) {
        out += `<code>${escapeHtml(unescape(text.slice(i + 1, end)))}</code>`;
        i = end + 1;
        continue;
      }
    }
    if (ch === "*" && text[i + 1] === "*") {
      // Only toggled when the pair will be closed, so a stray ** is printed
      // as it is and cannot leave the rest of the page bold.
      if (bold || closing(text, i + 2, "**") > 0) {
        out += bold ? "</strong>" : "<strong>";
        bold = !bold;
        i += 2;
        continue;
      }
    }
    // The renderer writes angle brackets as entities. They are decoded and
    // escaped again here, so they come out as text exactly once.
    if (text.startsWith("&lt;", i)) {
      out += "&lt;";
      i += 4;
      continue;
    }
    if (text.startsWith("&gt;", i)) {
      out += "&gt;";
      i += 4;
      continue;
    }
    out += escapeHtml(ch);
    i++;
  }
  return bold ? `${out}</strong>` : out;
}

/** The index of the next unescaped `mark` at or after `from`, or -1. */
function closing(text: string, from: number, mark: string): number {
  for (let i = from; i < text.length; i++) {
    if (text[i] === "\\") {
      i++;
      continue;
    }
    if (text.startsWith(mark, i)) return i;
  }
  return -1;
}

/** Removes the backslashes of escaped characters. */
function unescape(text: string): string {
  return text.replace(/\\(.)/g, "$1");
}

/** Splits one table row into its cells, honouring an escaped pipe. */
function cells(row: string): string[] {
  const out: string[] = [];
  let cell = "";
  const body = row.trim().replace(/^\|/, "").replace(/\|$/, "");
  for (let i = 0; i < body.length; i++) {
    const ch = body[i] as string;
    if (ch === "\\" && i + 1 < body.length) {
      cell += ch + (body[i + 1] as string);
      i++;
    } else if (ch === "|") {
      out.push(cell.trim());
      cell = "";
    } else {
      cell += ch;
    }
  }
  out.push(cell.trim());
  return out;
}

const isRow = (line: string) => line.trimStart().startsWith("|");
const isDivider = (line: string) => /^\s*\|(?:\s*:?-+:?\s*\|)+\s*$/.test(line);

export interface MarkdownOptions {
  /** Leave out the first level one heading, when the page supplies its own. */
  dropTitle?: boolean;
}

/** Renders a document. Level one and two headings become h2 and h3. */
export function renderMarkdown(source: string, options: MarkdownOptions = {}): string {
  const lines = source.replace(/\r\n?/g, "\n").split("\n");
  const out: string[] = [];
  let paragraph: string[] = [];
  let depth = 0; // how many lists are open
  let titleDropped = !options.dropTitle;

  const flush = () => {
    if (paragraph.length) out.push(`<p>${inline(paragraph.join(" "))}</p>`);
    paragraph = [];
  };
  const lists = (want: number) => {
    while (depth < want) {
      out.push("<ul>");
      depth++;
    }
    while (depth > want) {
      out.push("</li></ul>");
      depth--;
    }
  };

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i] as string;

    const heading = /^(#{1,3})\s+(.*)$/.exec(line);
    if (heading) {
      flush();
      lists(0);
      const level = (heading[1] as string).length;
      if (level === 1 && !titleDropped) {
        titleDropped = true;
        continue;
      }
      const tag = level === 1 ? "h2" : level === 2 ? "h3" : "h4";
      out.push(`<${tag}>${inline(heading[2] as string)}</${tag}>`);
      continue;
    }

    const item = /^(\s*)-\s+(.*)$/.exec(line);
    if (item) {
      flush();
      // Two spaces of indent is one level down. Deeper than two levels does
      // not occur, and is held at two rather than trusted.
      const want = Math.min(2, Math.floor((item[1] as string).length / 2) + 1);
      if (want <= depth) {
        lists(want);
        out.push("</li>");
      } else {
        lists(want);
      }
      out.push(`<li>${inline(item[2] as string)}`);
      continue;
    }

    if (isRow(line) && isDivider(lines[i + 1] ?? "")) {
      flush();
      lists(0);
      const head = cells(line);
      const rows: string[][] = [];
      i += 2;
      while (i < lines.length && isRow(lines[i] as string)) {
        rows.push(cells(lines[i] as string));
        i++;
      }
      i--;
      out.push(
        `<div class="table-scroll"><table class="ledger"><thead><tr>${head
          .map((c) => `<th scope="col">${inline(c)}</th>`)
          .join("")}</tr></thead><tbody>${rows
          .map((r) => `<tr>${r.map((c) => `<td>${inline(c)}</td>`).join("")}</tr>`)
          .join("")}</tbody></table></div>`,
      );
      continue;
    }

    if (/^\s*-{3,}\s*$/.test(line)) {
      flush();
      lists(0);
      out.push("<hr>");
      continue;
    }

    if (line.trim() === "") {
      flush();
      // A blank line ends a list only when what follows is not another item,
      // so a list written with blank lines between items stays one list.
      const next = lines.slice(i + 1).find((l) => l.trim() !== "") ?? "";
      if (!/^\s*-\s+/.test(next)) lists(0);
      continue;
    }

    if (depth > 0) {
      // Text straight under an item belongs to that item.
      out.push(` ${inline(line.trim())}`);
      continue;
    }
    paragraph.push(line.trim());
  }
  flush();
  lists(0);
  return out.join("");
}
