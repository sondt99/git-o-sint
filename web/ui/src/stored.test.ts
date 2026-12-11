// @vitest-environment happy-dom
import { afterEach, describe, expect, it, vi } from "vitest";
import { StoredMissing, fetchPublished, fetchStored } from "./api";
import { earlierScans, missingNote, profileHref, publishedList, setRobots, storedAddress, storedNote } from "./stored";
import type { PublishedProfile, Report, StoredScan, StoredScanInfo } from "./types";

const HOSTILE = '"><img src=x onerror=alert(1)><script>alert(1)</script>';

const REPORT: Report = {
  schema: 2,
  tool: "gosint",
  target: "octocat",
  started_at: "2026-03-04T10:00:00Z",
  finished_at: "2026-03-04T10:02:00Z",
};

function storedScan(over: Partial<StoredScan> = {}): StoredScan {
  return {
    mode: "stored",
    login: "octocat",
    id: 7,
    scanned_at: "2026-03-04T10:02:00Z",
    stored_at: "2026-03-04T10:02:05Z",
    published: true,
    report: REPORT,
    ...over,
  };
}

function profile(over: Partial<PublishedProfile> = {}): PublishedProfile {
  return {
    login: "octocat",
    first_seen: "2026-03-04T10:02:05Z",
    updated_at: "2026-03-04T10:02:05Z",
    scan_count: 1,
    published: true,
    ...over,
  };
}

function stubFetch(answer: { ok?: boolean; status?: number; body?: unknown }): string[] {
  const asked: string[] = [];
  vi.stubGlobal("fetch", (url: string) => {
    asked.push(url);
    const { ok = true, status = 200, body = {} } = answer;
    return Promise.resolve({
      ok,
      status,
      json: () =>
        typeof body === "string"
          ? Promise.reject(new SyntaxError("Unexpected token <"))
          : Promise.resolve(body),
    } as Response);
  });
  return asked;
}

afterEach(() => {
  vi.unstubAllGlobals();
});

/* ------------------------------------------------------- the address --- */

describe("the address a stored scan is served at", () => {
  it("reads a login, with or without one scan's id", () => {
    expect(storedAddress("/octocat")).toEqual({ login: "octocat", id: 0 });
    expect(storedAddress("/octocat/")).toEqual({ login: "octocat", id: 0 });
    expect(storedAddress("/a-b-c")).toEqual({ login: "a-b-c", id: 0 });
    expect(storedAddress("/octocat/42")).toEqual({ login: "octocat", id: 42 });
    expect(storedAddress("/a")).toEqual({ login: "a", id: 0 });
    expect(storedAddress(`/${"a".repeat(39)}`)).toEqual({ login: "a".repeat(39), id: 0 });
  });

  // The page's own script runs at every address a deployment hands it, so the
  // API and the assets have to be paths it does not read as an account.
  it.each([
    "/",
    "",
    "/api/stored",
    "/api/scan",
    "/static/main.js",
    "/index.html",
    "/favicon.ico",
    "/.well-known/security.txt",
    "/not--valid",
    "/-leading",
    "/trailing-",
    `/${"a".repeat(40)}`,
    "/octocat/42/more",
    "/octocat/not-a-number",
    "/octocat/0",
    "/octocat/-1",
    "/octocat/0x10",
    "/octocat/ 12",
    "/octocat/1e3",
    `/${HOSTILE}`,
  ])("is not an account at %s", (path) => {
    expect(storedAddress(path)).toBeNull();
  });

  it("builds a link only from a name that can be a login", () => {
    expect(profileHref("octocat")).toBe("/octocat");
    for (const bad of ["", "not--valid", "-leading", "a/b", HOSTILE, "javascript:alert(1)"]) {
      expect(profileHref(bad), bad).toBeNull();
    }
  });
});

/* ------------------------------------------------------ what it shows --- */

describe("a stored scan on the page", () => {
  it("says when it was scanned, because it is a photograph and not the present", () => {
    const html = storedNote(storedScan());
    // The date as the reader's own clock writes it, and the warning in words.
    expect(html).toContain("2026");
    expect(html).toContain("Scanned");
    expect(html).toMatch(/not the account as it is now/);
  });

  it("says so when the date was never recorded, rather than showing nothing", () => {
    const html = storedNote(storedScan({ scanned_at: "0001-01-01T00:00:00Z" }));
    expect(html).toContain("unrecorded");
  });

  it("says when a page was not published", () => {
    expect(storedNote(storedScan({ published: false }))).toContain("Not published");
    expect(storedNote(storedScan({ published: true }))).not.toContain("Not published");
  });

  it("explains an account nothing is stored for, and never renders an empty report", () => {
    const html = missingNote("octocat");
    expect(html).toContain("Nothing is stored for");
    expect(html).toContain("octocat");
    expect(html).toMatch(/not\s+a report of an account with nothing to find/);
  });

  it("escapes a login on its way into the page", () => {
    const html = missingNote(HOSTILE);
    expect(html).not.toContain("<script>");
    expect(html).not.toContain("<img");
    expect(html).toContain("&lt;script&gt;");
  });
});

/* ------------------------------------------------------------ robots --- */

describe("whether a crawler may index the page", () => {
  function robots(): string {
    document.head.innerHTML = `<meta name="robots" content="noindex, nofollow">`;
    return document.querySelector<HTMLMetaElement>('meta[name="robots"]')?.content ?? "";
  }

  it("asks not to be indexed unless the page was published", () => {
    robots();
    setRobots(false);
    expect(document.querySelector<HTMLMetaElement>('meta[name="robots"]')?.content).toBe("noindex, nofollow");
    setRobots(true);
    expect(document.querySelector<HTMLMetaElement>('meta[name="robots"]')?.content).toBe("index, follow");
    // And back again, so leaving a published page for a scan of one's own
    // does not leave the page inviting a crawler.
    setRobots(false);
    expect(document.querySelector<HTMLMetaElement>('meta[name="robots"]')?.content).toBe("noindex, nofollow");
  });

  it("does nothing at all when the document has no robots meta", () => {
    document.head.innerHTML = "";
    expect(() => setRobots(true)).not.toThrow();
  });
});

/* -------------------------------------------------- the published list --- */

describe("the accounts this deployment publishes", () => {
  it("lists each one at its own address", () => {
    const html = publishedList([profile(), profile({ login: "a-friend", display_name: "A Friend" })]);
    expect(html).toContain('href="/octocat"');
    expect(html).toContain('href="/a-friend"');
    expect(html).toContain("A Friend");
    // Said as pages on this deployment, not as scans in this browser.
    expect(html).toMatch(/published at an address of its own/);
  });

  it("is nothing at all when nothing is published", () => {
    expect(publishedList([])).toBe("");
  });

  it("leaves out a row whose login could not be an address", () => {
    const html = publishedList([profile({ login: HOSTILE }), profile()]);
    expect(html).not.toContain("<img");
    expect(html).not.toContain("onerror");
    expect(html).toContain('href="/octocat"');
  });

  it("escapes a display name the account chose", () => {
    const html = publishedList([profile({ display_name: HOSTILE })]);
    expect(html).not.toContain("<script>");
    expect(html).toContain("&lt;script&gt;");
  });
});

/* -------------------------------------------------------- the request --- */

describe("asking the server for a stored scan", () => {
  it("asks for the newest scan of an account", async () => {
    const asked = stubFetch({ body: storedScan() });
    const got = await fetchStored("octocat");
    expect(asked[0]).toBe("/api/stored?login=octocat");
    expect(got.id).toBe(7);
    expect(got.report.target).toBe("octocat");
  });

  it("asks for one particular scan by its id", async () => {
    const asked = stubFetch({ body: storedScan() });
    await fetchStored("octocat", 42);
    expect(asked[0]).toBe("/api/stored?login=octocat&id=42");
  });

  // The one that matters: an account nothing is stored for is its own answer,
  // and the page shows an explanation rather than an empty report.
  it("tells an account nothing is stored for apart from a failure", async () => {
    stubFetch({ ok: false, status: 404, body: { code: "not_scanned", error: "octocat has not been scanned here." } });
    await expect(fetchStored("octocat")).rejects.toBeInstanceOf(StoredMissing);
  });

  it("treats a 404 with no readable body the same way", async () => {
    stubFetch({ ok: false, status: 404, body: "<html>" });
    await expect(fetchStored("octocat")).rejects.toBeInstanceOf(StoredMissing);
  });

  it("carries the server's own words for anything else", async () => {
    stubFetch({ ok: false, status: 503, body: { error: "the store for kept scans could not be reached" } });
    await expect(fetchStored("octocat")).rejects.toThrow("could not be reached");
  });

  it("refuses an answer with no report in it rather than showing an empty one", async () => {
    stubFetch({ body: { mode: "stored", login: "octocat", id: 7 } });
    await expect(fetchStored("octocat")).rejects.toThrow("no report");
  });

  it("reads the published listing, and makes an empty list of anything else", async () => {
    stubFetch({ body: { mode: "stored", profiles: [profile()] } });
    expect(await fetchPublished()).toHaveLength(1);

    stubFetch({ body: { mode: "stored" } });
    expect(await fetchPublished()).toEqual([]);

    stubFetch({ ok: false, status: 404, body: {} });
    expect(await fetchPublished()).toEqual([]);

    vi.stubGlobal("fetch", () => Promise.reject(new Error("network down")));
    expect(await fetchPublished()).toEqual([]);
  });
});

describe("the scans kept of one account", () => {
  const info = (over: Partial<StoredScanInfo> = {}): StoredScanInfo => ({
    id: 1,
    login: "octocat",
    finished_at: "2026-12-11T07:21:49Z",
    created_at: "2026-12-11T09:12:25Z",
    ...over,
  });

  it("says nothing when only one scan is kept, because one is not a history", () => {
    expect(earlierScans("octocat", 1, [info()])).toBe("");
    expect(earlierScans("octocat", 0, [])).toBe("");
  });

  it("lists every scan kept, with the one being read marked rather than left out", () => {
    const html = earlierScans("octocat", 9, [
      info({ id: 9, finished_at: "2026-12-11T07:21:49Z" }),
      info({ id: 4, finished_at: "2026-12-09T07:21:49Z" }),
    ]);
    // The one shown is in the list and is not a link to itself.
    expect(html).toContain('aria-current="page"');
    expect(html).toContain("the one shown");
    expect(html).not.toContain('href="/octocat/9"');
    // The other is reachable, which is the whole point.
    expect(html).toContain('href="/octocat/4"');
    expect(html).toContain("2 scans are kept here");
  });

  it("says what each scan is worth, so two of them can be told apart", () => {
    const html = earlierScans("octocat", 9, [
      info({ id: 9, gaps: 6, anonymous: false }),
      info({ id: 4, gaps: 0, anonymous: true }),
    ]);
    expect(html).toContain("6 gaps");
    expect(html).toContain("no token");
    // A scan with no gaps says nothing rather than "0 gaps".
    expect(html).not.toContain("0 gaps");
  });

  it("renders no row it cannot address, and escapes what it does", () => {
    const html = earlierScans("octocat", 9, [
      info({ id: 9 }),
      info({ id: 0 }),
      info({ id: -3 }),
      info({ id: Number.NaN }),
      // eslint-disable-next-line @typescript-eslint/no-explicit-any
      ...([null, undefined] as any[]),
      info({ id: 4 }),
    ]);
    expect(html).toContain('href="/octocat/4"');
    expect(html).not.toContain("/octocat/0");
    expect(html).not.toContain("/octocat/-3");
    expect(html).not.toContain("NaN");
  });

  it("refuses a login that cannot be one, as every other address here does", () => {
    const html = earlierScans("not a login", 9, [info({ id: 9 }), info({ id: 4 })]);
    expect(html).not.toContain("href=");
    expect(html).not.toContain("not a login");
  });

  it("never renders a date or a name as markup", () => {
    const html = earlierScans("octocat", 9, [
      info({ id: 9, finished_at: `<img src=x onerror="alert(1)">` }),
      info({ id: 4 }),
    ]);
    expect(html).not.toContain("<img");
    expect(html).not.toContain("onerror");
  });

  it("falls back to when the scan was stored if it does not say when it finished", () => {
    const html = earlierScans("octocat", 9, [
      info({ id: 9, finished_at: "", created_at: "2026-12-11T09:12:25Z" }),
      info({ id: 4, finished_at: "", created_at: "" }),
    ]);
    expect(html).toContain("at an unrecorded time");
    expect(html).toMatch(/11 Dec 2026/);
  });
});
