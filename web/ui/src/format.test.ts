import { afterEach, describe, expect, it } from "vitest";
import {
  clock,
  confidenceOf,
  day,
  duration,
  escapeHtml,
  num,
  repoPath,
  safeUrl,
  subject,
  uniq,
  when,
} from "./format";
import type { Provenance } from "./types";

// The page's tsconfig asks for no Node types, so the one Node global this
// file needs is described here rather than leaning on types that only reach
// the project through a dependency of a dependency.
declare const process: { env: Record<string, string | undefined> };

/* ------------------------------------------------------------ safeUrl --- */

/**
 * What a value has to satisfy before it may sit in an href. safeUrl is handed
 * text the scanned account wrote, so a value that fails any line here is a
 * way for that account to plant a link the page would otherwise not draw.
 */
function expectInertOrNull(input: string): string | null {
  const out = safeUrl(input);
  if (out === null) return null;
  const label = JSON.stringify(input);
  expect(out, label).toMatch(/^https?:\/\//);
  const parsed = new URL(out);
  expect(["http:", "https:"], label).toContain(parsed.protocol);
  expect(parsed.hostname, label).toContain(".");
  // The parser's own spelling is returned, never the raw text. Otherwise a
  // browser could read the href differently from the way it was checked.
  expect(parsed.href, label).toBe(out);
  expect(safeUrl(out), label).toBe(out);
  // No raw whitespace, control character or angle bracket survives.
  expect(out, label).not.toMatch(/[\u0000-\u0020\u007f<>]/);
  return out;
}

describe("safeUrl refuses anything that is not plain http or https", () => {
  // Every row returns null, which the page renders as escaped plain text.
  const refused: Array<[why: string, input: string]> = [
    ["script scheme", "javascript:alert(1)"],
    ["script scheme, mixed case", "JaVaScRiPt:alert(1)"],
    ["script scheme, upper case", "JAVASCRIPT:alert(1)"],
    ["script scheme with nothing after it", "javascript:"],
    ["script scheme dressed as a hierarchical address", "javascript://example.com/%0Aalert(1)"],
    ["script scheme wrapping a real address", "javascript:https://example.com/"],
    ["script scheme behind spaces", "  javascript:alert(1)  "],
    ["script scheme behind a tab and line breaks", "\n\tjavascript:alert(1)\r\n"],
    ["script scheme behind a no-break space", "\u00a0javascript:alert(1)"],
    ["script scheme behind a byte order mark", "\ufeffjavascript:alert(1)"],
    ["script scheme behind a line separator", "\u2028javascript:alert(1)"],
    // Browsers delete tabs and line breaks from an address before reading
    // its scheme, so every one of these is javascript: to a browser.
    ["tab inside the scheme", "java\tscript:alert(1)"],
    ["line feed inside the scheme", "java\nscript:alert(1)"],
    ["carriage return inside the scheme", "java\rscript:alert(1)"],
    ["a tab between every letter", "j\ta\tv\ta\tscript:alert(1)"],
    ["tab inside the scheme, hierarchical form", "java\tscript://example.com/%0aalert(1)"],
    ["tab before the colon", "javascript\t:alert(1)"],
    // Browsers also strip leading control characters, which trim() does not.
    ["leading NUL", "\u0000javascript:alert(1)"],
    ["leading SOH", "\u0001javascript:alert(1)"],
    ["leading backspace", "\u0008javascript:alert(1)"],
    ["leading unit separator", "\u001fjavascript:alert(1)"],
    // Never a scheme to a browser, in front of one or spelled out. Refused
    // all the same.
    ["leading zero width space", "\u200bjavascript:alert(1)"],
    ["scheme spelled with a character reference", "&#106;avascript:alert(1)"],
    ["colon spelled with a character reference", "javascript&colon;alert(1)"],
    ["scheme spelled with percent escapes", "%6A%61%76%61%73%63%72%69%70%74:alert(1)"],
    ["full width colon", "javascript\uff1aalert(1)"],
    ["data", "data:text/html,<script>alert(1)</script>"],
    ["data, upper case, base64", "DATA:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg=="],
    ["vbscript", "vbscript:msgbox(1)"],
    ["file", "file:///etc/passwd"],
    ["blob", "blob:https://example.com/00000000-0000-0000-0000-000000000000"],
    ["view-source", "view-source:https://example.com/"],
    ["mailto", "mailto:user@example.com"],
    ["tel", "tel:+10000000000"],
    ["ftp", "ftp://example.com/file"],
    ["websocket", "ws://example.com/"],
    ["about", "about:blank"],
    ["browser internal", "chrome://settings"],
    ["android intent", "intent://example.com#Intent;scheme=http;end"],
    ["jar", "jar:https://example.com!/"],
    ["feed", "feed:https://example.com/"],
    ["a scheme that only ends in javascript", "x-javascript:alert(1)"],
    ["host with no dot", "localhost"],
    ["host with no dot, with a scheme", "http://localhost"],
    ["host with no dot, with a port", "http://localhost:8080/"],
    ["single label intranet host", "http://intranet/admin"],
    ["userinfo in front of a host with no dot", "https://a@b"],
    ["IPv6 loopback", "http://[::1]/"],
    ["path only", "/path/only"],
    ["fragment only", "#fragment"],
    ["query only", "?query"],
    ["a lone hyphen", "-"],
    ["a lone colon", ":"],
    ["separator only", "://"],
    ["scheme with no host", "https://"],
    ["space inside the host", "https://exa mple.com/"],
    ["angle bracket inside the host", "https://exa<mple.com/"],
    ["port out of range", "http://example.com:99999"],
    ["tab inside an http scheme", "ht\ttps://example.com"],
    ["tab before the colon of an http scheme", "https\t://example.com"],
    ["empty", ""],
    ["spaces only", "   "],
    ["tab and line feed only", "\t\n"],
  ];

  it.each(refused)("%s", (_why, input) => {
    expect(safeUrl(input)).toBeNull();
  });

  it("refuses a missing value", () => {
    expect(safeUrl(undefined)).toBeNull();
    // JSON can deliver null where the type says undefined.
    expect(safeUrl(null as unknown as undefined)).toBeNull();
  });

  // A website written as host and port used to be shown as plain text,
  // because the text before the colon was read as a scheme.
  it.each([
    ["example.com:8080", "https://example.com:8080/"],
    ["example.com:8080/path", "https://example.com:8080/path"],
    ["example.com:443?x=1", "https://example.com/?x=1"],
  ])("links a bare host and port: %s", (input, href) => {
    expect(safeUrl(input)).toBe(href);
  });

  // And telling a port from a scheme must not let a scheme through.
  it.each([
    "localhost:3000", // a machine name, with or without a port
    "javascript:8080", // no dot before the colon: a scheme, whatever follows
    "java.script:alert(1)", // a dot, but what follows is not a port
    "example.com:99999999", // not a port number
    "data.x:1,<script>alert(1)</script>",
  ])("still refuses %s", (input) => {
    expect(safeUrl(input)).toBeNull();
  });
});

describe("safeUrl returns the parsed spelling of an http or https address", () => {
  // Every row is safe as an href: the result starts with http:// or https://.
  const accepted: Array<[input: string, href: string]> = [
    ["https://example.com", "https://example.com/"],
    ["http://example.com/a?b=1#c", "http://example.com/a?b=1#c"],
    ["  https://example.com/  ", "https://example.com/"],
    ["HTTPS://EXAMPLE.COM/Path", "https://example.com/Path"],
    ["http://example.com:80", "http://example.com/"],
    // No scheme at all: https is assumed.
    ["example.com", "https://example.com/"],
    ["EXAMPLE.COM", "https://example.com/"],
    ["www.example.com/path?q=1#f", "https://www.example.com/path?q=1#f"],
    // Protocol relative and backslash spellings all land on https.
    ["//host.example/path", "https://host.example/path"],
    ["///host.example/path", "https://host.example/path"],
    ["/\\host.example", "https://host.example/"],
    ["\\\\host.example\\path", "https://host.example/path"],
    ["https:\\\\example.com\\path", "https://example.com/path"],
    ["https:example.com", "https://example.com/"],
    ["https:/example.com", "https://example.com/"],
    // A backslash ends the host, as it does in a browser.
    ["https://example.com\\@evil.example", "https://example.com/@evil.example"],
    // Tabs and line breaks are dropped the way a browser drops them.
    ["https://exam\tple.com", "https://example.com/"],
    ["https://example.com/a\nb", "https://example.com/ab"],
    ["java\tscript.example.com", "https://javascript.example.com/"],
    // Markup in the address is percent encoded by the parser.
    ['https://example.com/"onmouseover="alert(1)', "https://example.com/%22onmouseover=%22alert(1)"],
    ["https://example.com/<script>alert(1)</script>", "https://example.com/%3Cscript%3Ealert(1)%3C/script%3E"],
    ['https://example.com/#"><img src=x onerror=alert(1)>', "https://example.com/#%22%3E%3Cimg%20src=x%20onerror=alert(1)%3E"],
    ['https://example.com/?q="><svg onload=alert(1)>', "https://example.com/?q=%22%3E%3Csvg%20onload=alert(1)%3E"],
    // A lookalike letter is shown for what it is.
    ["https://\u0435xample.com/", "https://xn--xample-2of.com/"],
  ];

  it.each(accepted)("%j", (input, href) => {
    expect(safeUrl(input)).toBe(href);
    expectInertOrNull(input);
  });

  // An address with credentials in it goes to the host after the @ sign, which
  // is how one site is dressed up as another. None of them is linked.
  it.each([
    "https://a@b.example",
    "https://github.com@evil.example/",
    "github.com@evil.example",
    "https://javascript:alert(1)@example.com/",
    "https://user:pass@example.com/",
  ])("does not link an address carrying credentials: %s", (input) => {
    expect(safeUrl(input)).toBeNull();
  });

  // A scanned account chooses this text. It must not choose where a reader's
  // click lands on the reader's own machine or network, in any spelling.
  it.each([
    "127.0.0.1",
    "127.1",
    "2130706433",
    "0x7f000001",
    "017700000001",
    "http://[::1]/",
    "http://[fd00::1]/",
    "10.0.0.1",
    "192.168.1.1:8080",
    "169.254.169.254/latest/meta-data",
    "8.8.8.8", // any address at all: a website is a name
    "localhost.",
    "http://localhost./",
    "router.local",
    "db.internal",
    "printer.lan",
    "nas.home",
    "wiki.corp",
    "1.0.0.127.in-addr.arpa",
  ])("does not link the reader's own machine or network: %s", (input) => {
    expect(safeUrl(input)).toBeNull();
  });

  // A website field holding only punctuation, or a name that ends in nothing
  // a domain can end in.
  it.each([".", "..", ".a", "a.", "a..b.com", "example.123", "example.c", "ex ample.com"])(
    "does not link something that is not a domain: %s",
    (input) => {
      expect(safeUrl(input)).toBeNull();
    },
  );

  it.each([
    ["example.com", "https://example.com/"],
    ["sub.example.co.uk/path", "https://sub.example.co.uk/path"],
    ["xn--bcher-kva.example", "https://xn--bcher-kva.example/"],
    ["b\u00fccher.example", "https://xn--bcher-kva.example/"],
    ["example.xn--p1ai", "https://example.xn--p1ai/"],
    ["EXAMPLE.COM.", "https://example.com./"],
  ])("still links an ordinary public name: %s", (input, href) => {
    expect(safeUrl(input)).toBe(href);
  });

  it("can return a double quote, so the caller still has to escape for the attribute", () => {
    // The URL standard allows a quote in a host name. Dropped unescaped into
    // href="..." this would close the attribute and start a new one.
    const out = safeUrl('https://x"onmouseover="alert(1)".example.com/');
    expect(out).toBe('https://x"onmouseover="alert(1)".example.com/');
    expect(escapeHtml(out)).not.toContain('"');
  });

  it("leaves a single quote in the path, which escapeHtml then covers", () => {
    const out = safeUrl("https://example.com/'onmouseover='alert(1)");
    expect(out).toBe("https://example.com/'onmouseover='alert(1)");
    expect(escapeHtml(out)).not.toContain("'");
  });
});

describe("safeUrl under volume", () => {
  it("handles a megabyte of input in every branch", () => {
    const filler = "a".repeat(1_000_000);
    expect(safeUrl(`https://example.com/${filler}`)).toHaveLength(`https://example.com/${filler}`.length);
    expect(safeUrl(filler)).toBeNull();
    expect(safeUrl(`${filler}:`)).toBeNull();
    // Almost a scheme, with no colon to end it: the case a careless pattern
    // would backtrack on.
    expect(safeUrl(`${"a-".repeat(500_000)}!`)).toBeNull();
    expectInertOrNull(`${filler}.example`);
  });

  it("never returns anything but null or an inert http address, for 20,000 stitched inputs", () => {
    const parts = [
      "javascript:", "JAVASCRIPT:", "java", "script:", "data:", "vbscript:", "file:", "blob:",
      "http:", "https:", "HTTPS:", "//", "/", "\\", "\\\\", ":", "@", "#", "?", ".", "..",
      "example.com", "evil.example", "localhost", "127.0.0.1", "[::1]", "alert(1)", "<script>",
      '"', "'", "`", "<", ">", " ", "\t", "\n", "\r", "\u0000", "\u0001", "\u001f", "\u007f",
      "\u00a0", "\u200b", "\ufeff", "%0a", "%00", "&#x3a;", "x", "1",
    ];
    // A fixed seed: the same strings on every run, so a failure can be replayed.
    let seed = 0x9e3779b9;
    const next = (): number => {
      seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
      return seed;
    };
    let linked = 0;
    let refused = 0;
    for (let i = 0; i < 20_000; i++) {
      let input = "";
      for (let k = 1 + (next() % 6); k > 0; k--) input += parts[next() % parts.length] ?? "";
      if (expectInertOrNull(input) === null) refused++;
      else linked++;
    }
    // Both outcomes have to occur, or the loop above proved nothing.
    expect(linked).toBeGreaterThan(500);
    expect(refused).toBeGreaterThan(500);
  });
});

/* --------------------------------------------------------- escapeHtml --- */

describe("escapeHtml", () => {
  it.each([
    ["&", "&amp;"],
    ["<", "&lt;"],
    [">", "&gt;"],
    ['"', "&quot;"],
    ["'", "&#39;"],
  ])("escapes %s", (char, entity) => {
    expect(escapeHtml(char)).toBe(entity);
    expect(escapeHtml(`a${char}b${char}c`)).toBe(`a${entity}b${entity}c`);
  });

  it("leaves nothing that can open a tag or close an attribute", () => {
    const payloads = [
      "<script>alert(1)</script>",
      '"><img src=x onerror=alert(1)>',
      "'><svg onload=alert(1)>",
      "</textarea><script>alert(1)</script>",
      "&lt;script&gt;",
    ];
    for (const payload of payloads) {
      const out = escapeHtml(payload);
      expect(out).not.toMatch(/[<>"']/);
      // Every ampersand left is the start of one of the five entities.
      expect(out.replace(/&(amp|lt|gt|quot|#39);/g, "")).not.toContain("&");
    }
  });

  it("escapes text that already looks escaped, so it is shown as it was written", () => {
    expect(escapeHtml("&amp;")).toBe("&amp;amp;");
    expect(escapeHtml("&lt;b&gt;")).toBe("&amp;lt;b&amp;gt;");
  });

  it("turns a missing value into an empty string and keeps a zero", () => {
    expect(escapeHtml(undefined)).toBe("");
    expect(escapeHtml(null)).toBe("");
    expect(escapeHtml("")).toBe("");
    expect(escapeHtml(0)).toBe("0");
    expect(escapeHtml(false)).toBe("false");
  });

  it("escapes what a non string turns into", () => {
    expect(escapeHtml(["<a>", "b"])).toBe("&lt;a&gt;,b");
    expect(escapeHtml({ toString: () => "<b>" })).toBe("&lt;b&gt;");
  });

  it("does not touch the backtick or the equals sign", () => {
    // Only safe because every attribute the page writes is double quoted,
    // which views.test.ts checks on real output.
    expect(escapeHtml("`x`=y")).toBe("`x`=y");
  });
});

/* ---------------------------------------------------------------- day --- */

describe("day", () => {
  it("keeps the calendar date as the timestamp wrote it, in its own offset", () => {
    expect(day("2024-03-05T23:30:00+07:00")).toBe("2024-03-05");
    expect(day("2024-03-05T23:30:00-08:00")).toBe("2024-03-05");
    expect(day("2024-12-31T23:59:59Z")).toBe("2024-12-31");
    expect(day("2024-03-05")).toBe("2024-03-05");
  });

  it("treats a missing date and the Go zero time as no date", () => {
    expect(day(undefined)).toBe("");
    expect(day("")).toBe("");
    expect(day("0001-01-01T00:00:00Z")).toBe("");
    // Only the exact zero day is special.
    expect(day("0001-01-02T00:00:00Z")).toBe("0001-01-02");
  });

  it("is not a validator or an escaper: it hands back the first ten characters", () => {
    // Callers that put the result into markup have to escape it themselves.
    expect(day("not a date at all")).toBe("not a date");
    expect(day("2024")).toBe("2024");
    expect(day("<script>alert(1)</script>")).toBe("<script>al");
  });
});

/* --------------------------------------------------------------- when --- */

describe("when", () => {
  const original = process.env["TZ"];
  afterEach(() => {
    if (original === undefined) delete process.env["TZ"];
    else process.env["TZ"] = original;
  });

  it("is empty for a missing date, the Go zero time and text that is not a date", () => {
    expect(when(undefined)).toBe("");
    expect(when("")).toBe("");
    expect(when("0001-01-01T00:00:00Z")).toBe("");
    expect(when("not a date")).toBe("");
    expect(when("2024-13-45T00:00:00Z")).toBe("");
    expect(when("<img src=x onerror=alert(1)>")).toBe("");
  });

  it("puts a moment on the reader's own clock, which is the opposite of what the report's tables do", () => {
    // Deliberate, and worth pinning because the two must not be mixed up:
    // day() and the rhythm chart keep the author's clock, this one does not.
    const moment = "2024-03-05T03:00:00Z";
    process.env["TZ"] = "UTC";
    expect(when(moment)).toMatch(/^5 Mar 2024\b.*\b03:00$/);
    process.env["TZ"] = "Asia/Ho_Chi_Minh";
    expect(when(moment)).toMatch(/^5 Mar 2024\b.*\b10:00$/);
    process.env["TZ"] = "America/Los_Angeles";
    expect(when(moment)).toMatch(/^4 Mar 2024\b.*\b19:00$/);
  });

  it("reads the offset in the timestamp and Go's nanosecond precision", () => {
    process.env["TZ"] = "UTC";
    expect(when("2024-03-05T23:30:00.123456789+07:00")).toMatch(/^5 Mar 2024\b.*\b16:30$/);
  });
});

/* ---------------------------------------------------------------- num --- */

describe("num", () => {
  it("groups thousands the same way whatever the viewer's locale", () => {
    expect(num(0)).toBe("0");
    expect(num(999)).toBe("999");
    expect(num(1000)).toBe("1,000");
    expect(num(1_234_567)).toBe("1,234,567");
    expect(num(Number.MAX_SAFE_INTEGER)).toBe("9,007,199,254,740,991");
  });

  it("reads a missing count as zero", () => {
    expect(num(undefined)).toBe("0");
    expect(num(null as unknown as undefined)).toBe("0");
  });

  it("keeps the sign of a negative and rounds a fraction to three places", () => {
    expect(num(-1234)).toBe("-1,234");
    expect(num(0.5)).toBe("0.5");
    expect(num(1234.5678)).toBe("1,234.568");
  });

  it("prints digits and nothing else, whatever it is handed", () => {
    // The page writes num() straight into markup in many places, so its
    // result has to be safe there by itself. It used to hand back whatever
    // it was given: text where a number was promised came out as markup.
    const payload = "<img src=x onerror=alert(1)>";
    for (const value of [payload, {}, [], "abc", Number.NaN, Number.POSITIVE_INFINITY, null]) {
      expect(num(value as unknown as number)).toMatch(/^[0-9,.-]+$/);
    }
    expect(num(payload as unknown as number)).toBe("0");
    expect(num(Number.NaN)).toBe("0");
  });

  it("still reads a number that arrived as text", () => {
    expect(num("1234" as unknown as number)).toBe("1,234");
  });
});

/* -------------------------------------------------------------- clock --- */

describe("clock", () => {
  it.each([
    [0, "0:00"],
    [1, "0:01"],
    [9, "0:09"],
    [10, "0:10"],
    [59, "0:59"],
    [60, "1:00"],
    [61, "1:01"],
    [599, "9:59"],
    [600, "10:00"],
    [3599, "59:59"],
  ])("%d seconds is %s", (seconds, text) => {
    expect(clock(seconds)).toBe(text);
  });

  it("has no hours: an hour is sixty minutes", () => {
    expect(clock(3600)).toBe("60:00");
    expect(clock(86_400)).toBe("1440:00");
  });

  // BUG: clock(-1) is "-1:-1" and clock(-61) is "-2:-1". The scan screens call
  // it with Date.now() differences, and Date.now() can step backwards when the
  // system clock is corrected, so a negative input is rare but possible.
  it("BUG: a negative input still reads as a time", () => {
    for (const seconds of [-1, -59, -60, -61, -3600]) {
      expect(clock(seconds)).toMatch(/^-?\d+:\d{2}$/);
    }
  });
});

/* ----------------------------------------------------------- duration --- */

describe("duration", () => {
  const START = "2024-03-05T10:00:00Z";
  const after = (ms: number): string => duration(START, new Date(Date.parse(START) + ms).toISOString());

  it("is empty when there is no positive span to describe", () => {
    expect(after(0)).toBe("");
    expect(after(-1)).toBe("");
    expect(after(-5000)).toBe("");
  });

  it("is empty when either end is not a date", () => {
    expect(duration("", "")).toBe("");
    expect(duration("not a date", START)).toBe("");
    expect(duration(START, "not a date")).toBe("");
    expect(duration(undefined as unknown as string, START)).toBe("");
  });

  it.each([
    [1, "under a second"],
    [999, "under a second"],
    [1500, "2 seconds"],
    [2000, "2 seconds"],
    [59_000, "59 seconds"],
    [59_499, "59 seconds"],
    [60_000, "1 min"],
    [60_499, "1 min"],
    [60_500, "1 min 1 s"],
    [119_000, "1 min 59 s"],
    [120_000, "2 min"],
  ])("%d ms is %s", (ms, text) => {
    expect(after(ms)).toBe(text);
  });

  it("counts a long scan in hours, and drops the seconds past the hour", () => {
    expect(after(3_600_000)).toBe("1 h");
    expect(after(3_661_000)).toBe("1 h 1 min");
  });

  it("compares instants, not clock faces, and accepts Go's nanosecond precision", () => {
    expect(duration("2024-03-05T10:00:00+07:00", "2024-03-05T03:00:30Z")).toBe("30 seconds");
    expect(duration("2024-03-05T10:00:00.123456789Z", "2024-03-05T10:00:42.987654321Z")).toBe("43 seconds");
  });

  // BUG: from 1.000 s up to 1.499 s the text is "1 seconds".
  it("BUG: one second is singular", () => {
    expect(after(1000)).toBe("1 second");
    expect(after(1499)).toBe("1 second");
  });

  // BUG: from 59.5 s up to 59.999 s the seconds round up to 60 and the text
  // is "60 seconds", where one more millisecond gives "1 min".
  it("BUG: never says 60 seconds", () => {
    expect(after(59_500)).not.toBe("60 seconds");
    expect(after(59_999)).not.toBe("60 seconds");
  });

  // BUG: the same rounding inside a minute. 119.5 s gives "1 min 60 s", and so
  // does every span whose leftover is 59.5 s or more.
  it("BUG: never says 60 s after the minutes", () => {
    for (const ms of [119_500, 119_999, 179_500, 3_599_500]) {
      expect(after(ms)).not.toMatch(/\b60 s$/);
    }
  });
});

/* ----------------------------------------------------- small helpers --- */

describe("repoPath", () => {
  it("strips the GitHub origin and nothing else", () => {
    expect(repoPath("https://github.com/acme-corp/widget")).toBe("acme-corp/widget");
    expect(repoPath("http://github.com/acme-corp/widget")).toBe("acme-corp/widget");
    expect(repoPath("acme-corp/widget")).toBe("acme-corp/widget");
    expect(repoPath(undefined)).toBe("");
    expect(repoPath("")).toBe("");
  });

  it("does not shorten a lookalike host into something that reads as a GitHub path", () => {
    // The shortened text is the label of a link. A foreign address has to
    // stay visible in full, or the label would lie about where it goes.
    const lookalikes = [
      "https://github.com.evil.example/acme-corp/widget",
      "https://evil.example/https://github.com/acme-corp/widget",
      "https://www.github.com/acme-corp/widget",
      "https://github.com@evil.example/acme-corp/widget",
    ];
    for (const address of lookalikes) expect(repoPath(address)).toBe(address);
  });
});

describe("subject", () => {
  it("is the first line of the message, trimmed", () => {
    expect(subject("one line")).toBe("one line");
    expect(subject("first\nsecond")).toBe("first");
    expect(subject("first\r\nsecond")).toBe("first");
    expect(subject("  padded  \nbody")).toBe("padded");
  });

  it("is empty for a missing or empty message", () => {
    expect(subject(undefined)).toBe("");
    expect(subject("")).toBe("");
    expect(subject("\n")).toBe("");
  });

  // BUG: the first line is taken even when it is blank. A commit made with
  // its message kept verbatim can start with a line break, and then the
  // subject column, which is the entry's title on a phone, is empty.
  it("BUG: skips leading blank lines", () => {
    expect(subject("\nreal subject\n\nbody")).toBe("real subject");
    expect(subject("\r\n  \nreal subject")).toBe("real subject");
  });
});

describe("confidenceOf", () => {
  const prov = (confidence: string): Provenance =>
    ({ source: "GET /users/{login}", fetched_at: "2024-06-01T00:00:00Z", confidence }) as Provenance;

  it("reads the two values the server writes", () => {
    expect(confidenceOf(prov("verified"))).toBe("verified");
    expect(confidenceOf(prov("inferred"))).toBe("inferred");
  });

  // BUG: anything that is not exactly "inferred" is reported as verified:
  // an empty confidence (what Go writes for a record whose provenance was
  // never set), a different spelling, or a level added later. The mark this
  // drives is "Stated by GitHub", so an unknown is shown as a confirmed fact.
  it("BUG: an unknown confidence is not promoted to verified", () => {
    for (const value of ["", "Inferred", "INFERRED", "guess", "unknown"]) {
      expect(confidenceOf(prov(value))).not.toBe("verified");
    }
  });
});

describe("uniq", () => {
  it("drops repeats and keeps the order of first appearance", () => {
    expect(uniq(["commit", "gpg", "commit", "profile", "gpg"])).toEqual(["commit", "gpg", "profile"]);
    expect(uniq([])).toEqual([]);
  });
});

describe("spans and moments that are not real", () => {
  const at = (ms: number) => new Date(Date.UTC(2024, 0, 1) + ms).toISOString();

  it("reads a long span in hours", () => {
    expect(duration(at(0), at(60 * 60_000))).toBe("1 h");
    expect(duration(at(0), at(90 * 60_000))).toBe("1 h 30 min");
    expect(duration(at(0), at(24 * 60 * 60_000))).toBe("24 h");
    // Just under the hour still reads in minutes.
    expect(duration(at(0), at(59 * 60_000 + 30_000))).toBe("59 min 30 s");
  });

  it("gives no duration from or to a moment that was never recorded", () => {
    expect(duration("0001-01-01T00:00:00Z", at(0))).toBe("");
    expect(duration(at(0), "0001-01-01T00:00:00Z")).toBe("");
    expect(duration("", at(0))).toBe("");
    expect(duration("yesterday", at(0))).toBe("");
  });

  it("prints a moment only for a real timestamp", () => {
    for (const junk of ["x 1", "1", "2024", "tomorrow", "0001-01-01T00:00:00Z", ""]) {
      expect(when(junk), junk).toBe("");
    }
    expect(when("2024-03-05T10:00:00Z")).not.toBe("");
  });
});
