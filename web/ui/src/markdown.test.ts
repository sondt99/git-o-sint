import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { inline, renderMarkdown } from "./markdown";

/** Every tag in a piece of markup, opening and closing. */
const tags = (html: string) => [...html.matchAll(/<\/?([a-zA-Z0-9]+)/g)].map((m) => (m[1] as string).toLowerCase());

/** The only elements this renderer may ever produce. */
const ALLOWED = new Set(["h2", "h3", "h4", "p", "ul", "li", "strong", "code", "hr", "div", "table", "thead", "tbody", "tr", "th", "td"]);

describe("inline", () => {
  it("escapes every character that could start markup", () => {
    expect(inline(`<script>alert(1)</script> & "quoted" 'single'`)).toBe(
      "&lt;script&gt;alert(1)&lt;/script&gt; &amp; &quot;quoted&quot; &#39;single&#39;",
    );
  });

  it("renders bold and code, and nothing else", () => {
    expect(inline("**Newly visible: 1.** See `gosint show 12`.")).toBe(
      "<strong>Newly visible: 1.</strong> See <code>gosint show 12</code>.",
    );
  });

  it("prints an escaped character as plain text", () => {
    // What the Go renderer writes for a repository named **x** with_under`tick.
    expect(inline("\\*\\*x\\*\\* with\\_under\\`tick")).toBe("**x** with_under`tick");
  });

  it("does not let escaped asterisks open bold", () => {
    expect(inline("\\*\\*not bold\\*\\*")).not.toContain("<strong>");
  });

  it("prints a stray ** as it is and leaves nothing open", () => {
    const html = inline("a ** b");
    expect(html).toBe("a ** b");
  });

  it("always closes what it opens", () => {
    for (const text of ["**a", "**a** **b", "`a", "**a `b** c`", "a**", "****", "**`**`**"]) {
      const html = inline(text);
      const open = (html.match(/<strong>/g) ?? []).length;
      const shut = (html.match(/<\/strong>/g) ?? []).length;
      expect(open, text).toBe(shut);
      expect((html.match(/<code>/g) ?? []).length, text).toBe((html.match(/<\/code>/g) ?? []).length);
    }
  });

  it("keeps markup inside a code span as text", () => {
    expect(inline("`<img src=x onerror=alert(1)>`")).toBe("<code>&lt;img src=x onerror=alert(1)&gt;</code>");
    expect(inline("`**not bold**`")).toBe("<code>**not bold**</code>");
  });

  it("shows the entities the Go renderer writes as the characters they stand for, once", () => {
    expect(inline("a &lt;b&gt; c")).toBe("a &lt;b&gt; c");
    // Any other entity is text, not markup.
    expect(inline("&amp; &#60;script&#62; &quot;")).toBe("&amp;amp; &amp;#60;script&amp;#62; &amp;quot;");
  });

  it("never produces a link, however one is written", () => {
    for (const text of [
      "[click](javascript:alert(1))",
      "![x](http://example.com/x.png)",
      "<a href=\"javascript:alert(1)\">x</a>",
      "<http://example.com>",
      "http://example.com",
    ]) {
      const html = inline(text);
      // The words may appear, as text. What must not appear is an element.
      expect(html, text).not.toMatch(/<a[\s>]|<img/i);
      expect(tags(html), text).toEqual([]);
    }
  });
});

describe("renderMarkdown", () => {
  it("renders headings one level down, so the page keeps its own h1", () => {
    expect(renderMarkdown("# Title\n\n## Part\n\n### Sub")).toBe("<h2>Title</h2><h3>Part</h3><h4>Sub</h4>");
  });

  it("can leave out the title, once", () => {
    const html = renderMarkdown("# Changes for octocat\n\n## Repositories\n\n# Another", { dropTitle: true });
    expect(html).toBe("<h3>Repositories</h3><h2>Another</h2>");
  });

  it("joins the lines of a paragraph and separates paragraphs", () => {
    expect(renderMarkdown("one\ntwo\n\nthree")).toBe("<p>one two</p><p>three</p>");
  });

  it("nests a list two levels and closes both", () => {
    const html = renderMarkdown("- a\n  - a1\n  - a2\n- b\n\nafter");
    expect(html).toBe("<ul><li>a<ul><li>a1</li><li>a2</li></ul></li><li>b</li></ul><p>after</p>");
  });

  it("holds a deeper list at two levels", () => {
    const html = renderMarkdown("- a\n      - far too deep");
    expect((html.match(/<ul>/g) ?? []).length).toBe(2);
    expect((html.match(/<ul>/g) ?? []).length).toBe((html.match(/<\/ul>/g) ?? []).length);
  });

  it("renders a pipe table, with the cells escaped", () => {
    const html = renderMarkdown("| Account | Score |\n|---|---:|\n| a-friend | 12 to 18 |\n| <b>x</b> | 1 |");
    expect(html).toContain('<th scope="col">Account</th><th scope="col">Score</th>');
    expect(html).toContain("<td>a-friend</td><td>12 to 18</td>");
    expect(html).toContain("<td>&lt;b&gt;x&lt;/b&gt;</td>");
    expect(html).not.toContain("---");
  });

  it("keeps an escaped pipe inside its cell", () => {
    const html = renderMarkdown("| Name |\n|---|\n| a\\|b |");
    expect(html).toContain("<td>a|b</td>");
  });

  it("treats a row of pipes with no divider under it as text", () => {
    expect(renderMarkdown("| not a table |")).toBe("<p>| not a table |</p>");
  });

  it("renders a rule", () => {
    expect(renderMarkdown("a\n\n---\n\nb")).toBe("<p>a</p><hr><p>b</p>");
  });

  it("produces nothing for nothing", () => {
    expect(renderMarkdown("")).toBe("");
    expect(renderMarkdown("\n\n  \n")).toBe("");
  });

  it("produces only its own elements and balanced markup for hostile input", () => {
    const hostile = [
      "# <script>alert(1)</script>",
      "## <img src=x onerror=alert(1)>",
      "- <svg onload=alert(1)>",
      "  - </li></ul></div><script>alert(2)</script>",
      "| <iframe src=javascript:alert(1)> | b |",
      "|---|---|",
      "| \"><script>alert(3)</script> | `</code><script>alert(4)</script>` |",
      "",
      "**</strong><script>alert(5)</script>**",
      "<details open ontoggle=alert(6)>",
      "text with a trailing backslash \\",
      "- item\n<script>alert(7)</script>",
    ].join("\n");
    const html = renderMarkdown(hostile);

    for (const tag of tags(html)) expect(ALLOWED.has(tag), `unexpected <${tag}>`).toBe(true);
    // No attribute other than the two this file writes itself.
    const attributes = [...html.matchAll(/<[a-z0-9]+\s+([^>]*)>/gi)].map((m) => m[1]);
    for (const a of attributes) expect(['class="table-scroll"', 'class="ledger"', 'scope="col"']).toContain(a);
    // Everything opened is closed.
    for (const tag of ["ul", "li", "p", "table", "tr", "td", "th", "strong", "code", "div"]) {
      const open = (html.match(new RegExp(`<${tag}[\\s>]`, "g")) ?? []).length;
      const shut = (html.match(new RegExp(`</${tag}>`, "g")) ?? []).length;
      expect(open, `<${tag}> opened ${open} times and closed ${shut}`).toBe(shut);
    }
  });

  it("renders a real comparison written by the Go renderer", () => {
    // A fixed sample in the shapes diff.Markdown emits, neutral names only.
    const sample = readFileSync(new URL("./markdown.sample.md", import.meta.url), "utf8");
    const html = renderMarkdown(sample, { dropTitle: true });
    for (const tag of tags(html)) expect(ALLOWED.has(tag), `unexpected <${tag}>`).toBe(true);
    expect(html).toContain("<h3>Read this first</h3>");
    expect(html).toContain("<strong>Newly visible: 1.</strong>");
    expect(html).toContain("<code>gosint show 4</code>");
    expect(html).toContain("octocat/new-tool (owned, created 2026-11-20)");
    expect(html).toContain("<td>a-friend</td>");
    // An escaped name comes out as the name, not as markup or backslashes.
    expect(html).toContain("octocat/my_repo");
    expect(html).not.toContain("\\_");
    expect(html).not.toContain("Changes for octocat");
  });
});
