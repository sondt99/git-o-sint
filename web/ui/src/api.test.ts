import { afterEach, describe, expect, it, vi } from "vitest";
import { ScanCancelled, fetchRepoHistory } from "./api";
import type { RepoHistory } from "./types";

/* ----------------------------------------------------------- fixtures --- */

const HISTORY: RepoHistory = {
  schema: 2,
  tool: "gosint",
  repo: "acme-corp/engine",
  author: "target",
  started_at: "2026-03-04T10:00:00Z",
  finished_at: "2026-03-04T10:02:00Z",
  commits_read: 2,
  complete: true,
};

/** One answer from the server, as the page's reader sees it. */
interface Answer {
  ok?: boolean;
  status?: number;
  /** What the body parses as. A string is a body that is not JSON at all. */
  body?: unknown;
}

/** The requests a test's stub was given, for checking what was asked for. */
interface Asked {
  url: string;
  headers: Record<string, string>;
}

function stubFetch(answer: Answer | (() => never)): Asked[] {
  const asked: Asked[] = [];
  vi.stubGlobal("fetch", (url: string, init?: RequestInit) => {
    asked.push({ url, headers: (init?.headers ?? {}) as Record<string, string> });
    if (typeof answer === "function") return Promise.reject(new Error("network down"));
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

function signal(): AbortSignal {
  return new AbortController().signal;
}

afterEach(() => {
  vi.unstubAllGlobals();
});

/* ------------------------------------------------ reading a repository --- */

describe("reading one repository's commit history", () => {
  it("asks for the repository and the account, and carries the visitor's token", async () => {
    const asked = stubFetch({ body: { mode: "hosted", history: HISTORY } });
    await expect(fetchRepoHistory("acme-corp/engine", "target", "a-token", signal())).resolves.toEqual(
      HISTORY,
    );
    expect(asked).toHaveLength(1);
    expect(asked[0]?.url).toBe("/api/repo?repo=acme-corp%2Fengine&author=target");
    expect(asked[0]?.headers["X-GitHub-Token"]).toBe("a-token");
  });

  it("leaves the account out when none was named, and sends no token when there is none", async () => {
    const asked = stubFetch({ body: { mode: "local", history: HISTORY } });
    await fetchRepoHistory("acme-corp/engine", "", "", signal());
    expect(asked[0]?.url).toBe("/api/repo?repo=acme-corp%2Fengine");
    expect(asked[0]?.headers["X-GitHub-Token"]).toBeUndefined();
  });

  it("tells the reader what the server said about a refusal", async () => {
    stubFetch({
      ok: false,
      status: 404,
      body: { error: "GitHub has no public repository acme-corp/engine. Check the spelling." },
    });
    await expect(fetchRepoHistory("acme-corp/engine", "", "", signal())).rejects.toThrow(
      "GitHub has no public repository acme-corp/engine",
    );
  });

  it("passes the visitor limit on in the server's own words", async () => {
    // The page cannot word this one itself: how much is left, and when it
    // comes back, is the server's to say.
    stubFetch({
      ok: false,
      status: 429,
      body: {
        code: "visitor_limit",
        error: "This server lets each visitor make about 6 scan(s) an hour on its own GitHub allowance, and this address has used that up.",
      },
    });
    await expect(fetchRepoHistory("acme-corp/engine", "", "", signal())).rejects.toThrow(
      "used that up",
    );
  });

  it("says what a refusal with no readable body means", async () => {
    // A platform timeout answers with an HTML error page, not JSON, and the
    // status is all there is to go on.
    stubFetch({ ok: false, status: 504, body: "<html>timeout</html>" });
    await expect(fetchRepoHistory("acme-corp/engine", "", "", signal())).rejects.toThrow(
      "past the server's time limit",
    );
    stubFetch({ ok: false, status: 502, body: "<html>bad gateway</html>" });
    await expect(fetchRepoHistory("acme-corp/engine", "", "", signal())).rejects.toThrow(
      "answered 502 without a readable body",
    );
  });

  it("refuses an answer with no history in it", async () => {
    // Taken as a history, this would show an empty repository as a fact.
    stubFetch({ body: { mode: "hosted" } });
    await expect(fetchRepoHistory("acme-corp/engine", "", "", signal())).rejects.toThrow(
      "returned no history",
    );
  });

  it("says the server could not be reached", async () => {
    stubFetch(() => {
      throw new Error("unused");
    });
    await expect(fetchRepoHistory("acme-corp/engine", "", "", signal())).rejects.toThrow(
      "Could not reach the server",
    );
  });

  it("reports a read the reader cancelled as cancelled", async () => {
    // Whatever the failure looks like once the connection is cut, a read the
    // reader cancelled was cancelled, and the cover must not blame the server.
    const abort = new AbortController();
    abort.abort();
    stubFetch(() => {
      throw new Error("unused");
    });
    await expect(fetchRepoHistory("acme-corp/engine", "", "", abort.signal)).rejects.toBeInstanceOf(
      ScanCancelled,
    );

    // And the same when the cancel lands while the answer is being read.
    stubFetch({ body: "half an answer" });
    await expect(fetchRepoHistory("acme-corp/engine", "", "", abort.signal)).rejects.toBeInstanceOf(
      ScanCancelled,
    );
  });
});
