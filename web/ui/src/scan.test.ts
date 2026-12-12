import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ScanCancelled, StepError } from "./api";
import type { ScanProgress, StepResult } from "./api";
import { USERNAME, cleanRepoName, found, isRepoName, isUsername, scanInSteps } from "./scan";
import type { Step, StepScan } from "./scan";
import type { Basis, Presence, Profile, QuotaBucket, Report, Warning } from "./types";

/* ----------------------------------------------------------- fixtures --- */

/**
 * The collectors a hosted server runs, in its order. This is a copy of the
 * pipeline in the Go code (collect.Pipeline): nothing here reads the Go side,
 * so a collector added there has to be added here by hand.
 */
const NAMES: readonly string[] = Object.freeze([
  "profile",
  "orgs",
  "repos",
  "contribs",
  "releases",
  "commits",
  "prs",
  "advisories",
  "emails",
  "stars",
  "activity",
  "mentions",
  "discussions",
  "issues",
  "removed",
  "declared",
  "elsewhere",
  "packages",
  "web",
  "relations",
]);
const TOTAL = NAMES.length;

const NOW = "2024-06-01T08:00:00.000Z";
const ZERO_TIME = "0001-01-01T00:00:00Z";

/** How long every step takes on the test clock, answered or not. */
const STEP_MS = 1500;

/** What the clock reads once this many steps have been asked for. */
function clockAfter(steps: number): string {
  return new Date(Date.parse(NOW) + steps * STEP_MS).toISOString();
}

const PROFILE: Profile = {
  login: "target",
  id: 1000001,
  name: "Target Account",
  public_repos: 12,
  public_gists: 1,
  followers: 34,
  following: 5,
  created_at: "2015-04-01T09:00:00Z",
  updated_at: "2024-05-30T09:00:00Z",
  _prov: { source: "GET /users/{login}", fetched_at: NOW, confidence: "verified" },
};

/** found counts records and reads nothing inside them, so these are blank. */
function some<T>(count: number): T[] {
  return Array.from({ length: count }, () => ({}) as T);
}

const EMPTY: Report = { target: "target", started_at: NOW, finished_at: NOW, tool: "gosint" };

/** One request the loop made, as the fake server saw it. */
interface Sent {
  target: string;
  collector: string;
  token: string;
  /** The very object the loop handed over. */
  report: Report | null;
  /** What that object held at the time: the loop writes gaps into it later. */
  held: Report | null;
  limits: QuotaBucket[] | undefined;
  signal: AbortSignal;
}

/** What the fake server does with one request: answer it, or throw. */
type Reply = (sent: Sent) => StepResult;

/**
 * Answers as the real server does: it continues from the report it was sent
 * and adds this collector's part. The part is one stat labelled with the
 * collector, so a report says which steps it has been through.
 */
function returned(sent: Sent, extra: Partial<StepResult> = {}): StepResult {
  const before: Report = sent.report ?? {
    target: sent.target,
    started_at: NOW,
    finished_at: ZERO_TIME,
    tool: "gosint",
  };
  return {
    collector: sent.collector,
    next: "",
    took_ms: STEP_MS,
    // A new object every time, as a decoded response is.
    report: { ...before, stats: [...(before.stats ?? []), { label: sent.collector, value: 1 }] },
    ...extra,
  };
}

/** The collectors whose part a report carries, in the order they returned. */
function parts(report: Report | null): string[] {
  return (report?.stats ?? []).map((s) => s.label);
}

const fail =
  (thrown: unknown): Reply =>
  () => {
    throw thrown;
  };

const refuse = (status: number, message: string, code = ""): Reply => fail(new StepError(message, status, code));

/** The server's own wording for its limit on visitors, shortened. */
const VISITOR =
  "This server lets each visitor make about 2 scan(s) an hour on its own GitHub allowance, and this address has used that up.";
const visitorLimit = refuse(429, VISITOR, "visitor_limit");

/** Starts a scan against a fake server and keeps everything that happened. */
function start(replies: Record<string, Reply> = {}, over: Partial<StepScan> = {}) {
  const sent: Sent[] = [];
  const answers: StepResult[] = [];
  const events: ScanProgress[] = [];
  /** Requests and progress events, in the order they happened. */
  const order: string[] = [];

  const step: Step = async (target, collector, token, report, limits, signal) => {
    // The real step sends nothing for a scan that is already cancelled: fetch
    // refuses an aborted signal before it makes a request.
    if (signal.aborted) throw new ScanCancelled();
    const call: Sent = { target, collector, token, report, held: structuredClone(report), limits, signal };
    sent.push(call);
    order.push(`request ${collector}`);
    vi.setSystemTime(Date.now() + STEP_MS);
    const answer = (replies[collector] ?? returned)(call);
    answers.push(answer);
    return answer;
  };

  const done = scanInSteps({
    target: "target",
    token: "",
    collectors: NAMES,
    anonymous: false,
    step,
    onProgress(event) {
      events.push(event);
      order.push(`progress ${event.collector}`);
    },
    signal: new AbortController().signal,
    ...over,
  });
  return { sent, answers, events, order, done };
}

/** The error a scan ended with. A scan that returned a report fails the test. */
async function failure(done: Promise<Report>): Promise<unknown> {
  try {
    await done;
  } catch (error) {
    return error;
  }
  throw new Error("the scan returned a report where it should have stopped");
}

function nth<T>(list: readonly T[], index: number): T {
  const value = list[index];
  if (value === undefined) throw new Error(`nothing at ${index}: there are only ${list.length}`);
  return value;
}

function gapFor(collector: string, reason: string, at: string): Warning {
  return {
    collector,
    kind: "gap",
    message: `this part of the scan did not return (${reason}), so anything it would have added is missing`,
    at,
  };
}

/** Failures that say nothing about the next step, so the scan goes on past them. */
const HICCUPS: { label: string; thrown: unknown; reason: string }[] = [
  { label: "a 500", thrown: new StepError("the server answered 500", 500), reason: "the server answered 500" },
  { label: "a 502", thrown: new StepError("GitHub sent a body that could not be read", 502), reason: "GitHub sent a body that could not be read" },
  { label: "a 504", thrown: new StepError("it ran past the server's time limit", 504), reason: "it ran past the server's time limit" },
  { label: "a 503", thrown: new StepError("the server answered 503", 503), reason: "the server answered 503" },
  {
    label: "a network error",
    thrown: new StepError("could not reach the server (Failed to fetch)", 0),
    reason: "could not reach the server (Failed to fetch)",
  },
  {
    label: "a 429 that is GitHub's own rate limit",
    thrown: new StepError("This token has used up its GitHub allowance for the hour.", 429),
    reason: "This token has used up its GitHub allowance for the hour.",
  },
  { label: "a 429 with some other code", thrown: new StepError("slow down", 429, "rate_limited"), reason: "slow down" },
  // The statuses next to the four that stop a scan. They are pinned so that
  // list cannot grow by accident.
  { label: "a 403", thrown: new StepError("the server answered 403", 403), reason: "the server answered 403" },
  { label: "a 405", thrown: new StepError("use POST", 405), reason: "use POST" },
  { label: "a 408", thrown: new StepError("the server answered 408", 408), reason: "the server answered 408" },
  { label: "a 409", thrown: new StepError("the server answered 409", 409), reason: "the server answered 409" },
  { label: "a 422", thrown: new StepError("the server answered 422", 422), reason: "the server answered 422" },
  { label: "an error that is not a step error", thrown: new Error("something else went wrong"), reason: "something else went wrong" },
  { label: "a thrown value that is not an error", thrown: "thrown as text", reason: "thrown as text" },
];

/** The statuses that mean the next step would be refused the same way. */
const REFUSALS: [status: number, message: string][] = [
  [400, "the report sent with this step could not be read: unexpected end of JSON input"],
  [401, "GitHub rejected that token. It may be mistyped, expired or revoked."],
  [404, "GitHub has no account named target. Check the spelling."],
  [413, "the report for this account has grown too large to carry between the steps of a hosted scan"],
];

// Only the clock is faked. The loop reads it for how long a step took and for
// the time written on a gap, and a test must not depend on the real one.
beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"], now: new Date(NOW) });
});
afterEach(() => {
  vi.useRealTimers();
});

/* -------------------------------------------------------------- steps --- */

describe("the steps of a hosted scan", () => {
  it("asks for one collector at a time, in the order given", async () => {
    const scan = start();
    await scan.done;
    expect(scan.sent.map((s) => s.collector)).toEqual(NAMES);
  });

  it("waits for each step to return before it asks for the next", async () => {
    const scan = start();
    await scan.done;
    expect(scan.order).toEqual(NAMES.flatMap((name) => [`request ${name}`, `progress ${name}`]));
  });

  it("sends the target, the token and the signal with every step, unchanged", async () => {
    const abort = new AbortController();
    const scan = start({}, { target: "octocat", token: "a-token", signal: abort.signal });
    await scan.done;
    expect(scan.sent).toHaveLength(TOTAL);
    for (const sent of scan.sent) {
      expect(sent.target).toBe("octocat");
      expect(sent.token).toBe("a-token");
      expect(sent.signal).toBe(abort.signal);
    }
  });

  it("sends the first step no report and no rate limit state", async () => {
    const scan = start();
    await scan.done;
    expect(nth(scan.sent, 0).report).toBeNull();
    expect(nth(scan.sent, 0).limits).toBeUndefined();
  });

  it("hands each step the report the step before it returned", async () => {
    const scan = start();
    await scan.done;
    for (let i = 1; i < TOTAL; i++) {
      expect(nth(scan.sent, i).report).toBe(nth(scan.answers, i - 1).report);
      expect(parts(nth(scan.sent, i).held)).toEqual(NAMES.slice(0, i));
    }
  });

  it("returns the report of the last step, with every part in it", async () => {
    const scan = start();
    const report = await scan.done;
    expect(report).toBe(nth(scan.answers, TOTAL - 1).report);
    expect(parts(report)).toEqual(NAMES);
    expect(report.warnings).toBeUndefined();
  });

  it("writes the moment the scan ended over the finish time the server sent", async () => {
    const scan = start();
    const report = await scan.done;
    expect(report.finished_at).toBe(clockAfter(TOTAL));
  });

  it("runs a list of one collector", async () => {
    const scan = start({}, { collectors: ["profile"] });
    const report = await scan.done;
    expect(parts(report)).toEqual(["profile"]);
    expect(scan.events).toEqual([{ collector: "profile", message: "profile read, 1.5 s", done: 1, total: 1 }]);
  });

  it("has nothing to return for an empty list, and says so without asking the server anything", async () => {
    const scan = start({}, { collectors: [] });
    const error = await failure(scan.done);
    expect(error).toBeInstanceOf(Error);
    expect((error as Error).message).toBe("The scan returned nothing.");
    expect(scan.sent).toEqual([]);
    expect(scan.events).toEqual([]);
  });
});

/* -------------------------------------------------------- rate limits --- */

describe("the rate limit state", () => {
  const AFTER_PROFILE: QuotaBucket[] = [{ bucket: "core", limit: 60, remaining: 58, reset_at: "2024-06-01T09:00:00Z" }];
  const AFTER_CONTRIBS: QuotaBucket[] = [
    { bucket: "core", limit: 60, remaining: 41, reset_at: "2024-06-01T09:00:00Z" },
    { bucket: "search", limit: 10, remaining: 0, reset_at: "2024-06-01T08:01:00Z" },
  ];

  it("is sent with the next step as the last step returned it", async () => {
    const scan = start({
      profile: (sent) => returned(sent, { limits: AFTER_PROFILE }),
      orgs: (sent) => returned(sent, { limits: AFTER_CONTRIBS }),
    });
    await scan.done;
    expect(nth(scan.sent, 1).limits).toBe(AFTER_PROFILE);
    expect(nth(scan.sent, 2).limits).toBe(AFTER_CONTRIBS);
  });

  it("stays as it was when a step returns none", async () => {
    const scan = start({
      profile: (sent) => returned(sent, { limits: AFTER_PROFILE }),
      // orgs and repos fall to the default answer, which carries no limits.
      contribs: (sent) => returned(sent, { limits: AFTER_CONTRIBS }),
    });
    await scan.done;
    expect(scan.sent.map((s) => s.limits)).toEqual([
      undefined,
      AFTER_PROFILE,
      AFTER_PROFILE,
      AFTER_PROFILE,
      ...NAMES.slice(4).map(() => AFTER_CONTRIBS),
    ]);
  });

  it("stays as it was when a step returns null for it", async () => {
    const scan = start({
      profile: (sent) => returned(sent, { limits: AFTER_PROFILE }),
      // A Go slice that was never filled is written as null, not left out.
      orgs: (sent) => returned(sent, { limits: null as unknown as QuotaBucket[] }),
    });
    await scan.done;
    expect(nth(scan.sent, 2).limits).toBe(AFTER_PROFILE);
  });

  it("is replaced by an empty list, which is a state and not the lack of one", async () => {
    const none: QuotaBucket[] = [];
    const scan = start({
      profile: (sent) => returned(sent, { limits: AFTER_PROFILE }),
      orgs: (sent) => returned(sent, { limits: none }),
    });
    await scan.done;
    expect(nth(scan.sent, 2).limits).toBe(none);
  });

  it("stays as it was across a step that failed", async () => {
    const scan = start({
      profile: (sent) => returned(sent, { limits: AFTER_PROFILE }),
      orgs: refuse(500, "the server answered 500"),
      repos: refuse(504, "it ran past the server's time limit"),
    });
    await scan.done;
    expect(nth(scan.sent, 2).limits).toBe(AFTER_PROFILE);
    expect(nth(scan.sent, 3).limits).toBe(AFTER_PROFILE);
  });
});

/* ---------------------------------------------------- the first step --- */

describe("the first step failing", () => {
  const cases: { label: string; thrown: unknown; reason: string }[] = [
    ...REFUSALS.map(([status, message]) => ({ label: `a ${status}`, thrown: new StepError(message, status), reason: message })),
    ...HICCUPS,
    // There is no report to end with, so even this is an error here.
    { label: "the visitor limit", thrown: new StepError(VISITOR, 429, "visitor_limit"), reason: VISITOR },
  ];

  it.each(cases)("with $label stops the scan with the message it gave", async ({ thrown, reason }) => {
    const scan = start({ profile: fail(thrown) });
    const error = await failure(scan.done);
    expect(error).toBeInstanceOf(Error);
    expect(error).not.toBeInstanceOf(ScanCancelled);
    expect((error as Error).message).toBe(reason);
    expect(scan.sent.map((s) => s.collector)).toEqual(["profile"]);
    expect(scan.events).toEqual([]);
  });

  it("stops a scan of one collector the same way", async () => {
    const scan = start({ profile: refuse(404, "GitHub has no account named target. Check the spelling.") }, { collectors: ["profile"] });
    const error = await failure(scan.done);
    expect((error as Error).message).toBe("GitHub has no account named target. Check the spelling.");
  });
});

/* ------------------------------------------------- a refusal, later on --- */

describe("a refusal on a later step", () => {
  const places: [where: string, index: number][] = [
    ["the second step", 1],
    ["a step in the middle", 5],
    ["the last step", TOTAL - 1],
  ];
  const cases = REFUSALS.flatMap(([status, message]) =>
    places.map(([where, index]) => ({ status, message, where, index })),
  );

  it.each(cases)("a $status on $where stops the scan with the server's message", async ({ status, message, index }) => {
    const scan = start({ [nth(NAMES, index)]: refuse(status, message) });
    const error = await failure(scan.done);
    expect(error).toBeInstanceOf(Error);
    expect(error).not.toBeInstanceOf(ScanCancelled);
    expect((error as Error).message).toBe(message);
    // Nothing is asked for after it, and the refused step is not logged.
    expect(scan.sent.map((s) => s.collector)).toEqual(NAMES.slice(0, index + 1));
    expect(scan.events.map((e) => e.collector)).toEqual(NAMES.slice(0, index));
    expect(scan.events.some((e) => e.error)).toBe(false);
  });
});

/* ---------------------------------------------------------------- gaps --- */

describe("any other failure on a later step", () => {
  it.each(HICCUPS)("$label becomes one gap naming the collector, and the scan goes on", async ({ thrown, reason }) => {
    const scan = start({ repos: fail(thrown) });
    const report = await scan.done;

    expect(report.warnings).toEqual([gapFor("repos", reason, clockAfter(3))]);
    expect(scan.sent.map((s) => s.collector)).toEqual(NAMES);
    expect(parts(report)).toEqual(NAMES.filter((name) => name !== "repos"));
    expect(report.finished_at).toBe(clockAfter(TOTAL));
  });

  it("is written into the report before the next step is asked, so the server carries it on", async () => {
    const scan = start({ repos: refuse(500, "the server answered 500") });
    await scan.done;
    const next = nth(scan.sent, 3);
    expect(next.collector).toBe("contribs");
    // The step after a failure builds on the last report that did come back.
    expect(next.report).toBe(nth(scan.answers, 1).report);
    expect(next.held?.warnings).toEqual([gapFor("repos", "the server answered 500", clockAfter(3))]);
  });

  it("gives several gaps for several failed steps, and keeps all the others returned", async () => {
    const scan = start({
      orgs: refuse(500, "the server answered 500"),
      commits: refuse(0, "could not reach the server (Failed to fetch)"),
      relations: refuse(504, "it ran past the server's time limit"),
    });
    const report = await scan.done;

    expect(report.warnings).toEqual([
      gapFor("orgs", "the server answered 500", clockAfter(2)),
      gapFor("commits", "could not reach the server (Failed to fetch)", clockAfter(6)),
      gapFor("relations", "it ran past the server's time limit", clockAfter(TOTAL)),
    ]);
    expect(scan.sent.map((s) => s.collector)).toEqual(NAMES);
    expect(parts(report)).toEqual(NAMES.filter((name) => !["orgs", "commits", "relations"].includes(name)));
  });

  it("builds two failures in a row on the same report, the last one that came back", async () => {
    const scan = start({
      orgs: refuse(502, "bad gateway"),
      repos: refuse(502, "bad gateway"),
    });
    const report = await scan.done;
    const profile = nth(scan.answers, 0).report;

    expect(nth(scan.sent, 2).report).toBe(profile);
    expect(nth(scan.sent, 3).report).toBe(profile);
    expect(nth(scan.sent, 2).held?.warnings).toHaveLength(1);
    expect(nth(scan.sent, 3).held?.warnings).toHaveLength(2);
    expect((report.warnings ?? []).map((w) => w.collector)).toEqual(["orgs", "repos"]);
  });

  it("adds its gap after the warnings the server wrote, and loses none of them", async () => {
    const note: Warning = { collector: "profile", kind: "note", message: "the account has no public email", at: NOW };
    const scan = start({
      profile: (sent) => {
        const answer = returned(sent);
        answer.report.warnings = [note];
        return answer;
      },
      orgs: refuse(500, "the server answered 500"),
    });
    const report = await scan.done;
    expect(report.warnings).toEqual([note, gapFor("orgs", "the server answered 500", clockAfter(2))]);
  });

  it("still returns a report when every step after the first fails", async () => {
    const later = NAMES.slice(1);
    const scan = start(Object.fromEntries(later.map((name) => [name, refuse(500, "the server answered 500")])));
    const report = await scan.done;

    expect(report).toBe(nth(scan.answers, 0).report);
    expect(parts(report)).toEqual(["profile"]);
    expect((report.warnings ?? []).map((w) => [w.collector, w.kind])).toEqual(later.map((name) => [name, "gap"]));
    expect(scan.sent).toHaveLength(TOTAL);
  });
});

/* ------------------------------------------------------ visitor limit --- */

describe("the server's limit for visitors", () => {
  it("ends the scan with what it has and one gap that says why", async () => {
    const scan = start({ contribs: visitorLimit });
    const report = await scan.done;

    expect(report).toBe(nth(scan.answers, 2).report);
    expect(parts(report)).toEqual(["profile", "orgs", "repos"]);
    expect(report.warnings).toEqual([
      {
        collector: "hosted",
        kind: "gap",
        message: `the scan stopped after 3 of ${TOTAL} parts, so the rest is missing. ${VISITOR}`,
        at: clockAfter(4),
      },
    ]);
    expect(report.finished_at).toBe(clockAfter(4));
  });

  it("asks for no further step", async () => {
    const scan = start({ contribs: visitorLimit });
    await scan.done;
    expect(scan.sent.map((s) => s.collector)).toEqual(["profile", "orgs", "repos", "contribs"]);
  });

  it("is logged once, as an error, without counting the refused step as done", async () => {
    const scan = start({ contribs: visitorLimit });
    await scan.done;
    expect(scan.events).toHaveLength(4);
    expect(nth(scan.events, 3)).toEqual({
      collector: "contribs",
      message: "stopped: this server's limit for visitors was reached",
      done: 3,
      total: TOTAL,
      error: true,
    });
  });

  it.each([
    ["the second step", 1],
    ["the last step", TOTAL - 1],
  ] as [string, number][])("met on %s, says how many parts came before it", async (_where, index) => {
    const scan = start({ [nth(NAMES, index)]: visitorLimit });
    const report = await scan.done;
    expect(parts(report)).toEqual(NAMES.slice(0, index));
    expect(report.warnings).toHaveLength(1);
    expect(nth(report.warnings ?? [], 0).message).toBe(
      `the scan stopped after ${index} of ${TOTAL} parts, so the rest is missing. ${VISITOR}`,
    );
    expect(scan.sent).toHaveLength(index + 1);
  });

  it("keeps a gap from an earlier step beside its own, and counts that step among the parts", async () => {
    const scan = start({ orgs: refuse(500, "the server answered 500"), repos: visitorLimit });
    const report = await scan.done;
    expect(parts(report)).toEqual(["profile"]);
    expect((report.warnings ?? []).map((w) => [w.collector, w.kind])).toEqual([
      ["orgs", "gap"],
      ["hosted", "gap"],
    ]);
    // "Parts" are the steps asked for before this one, returned or not.
    expect(nth(report.warnings ?? [], 1).message).toContain(`stopped after 2 of ${TOTAL} parts`);
  });
});

/* -------------------------------------------------------- cancellation --- */

describe("cancelling", () => {
  /** A step that is in flight when the visitor cancels, as stepHosted reports it. */
  function cancelledInFlight(abort: AbortController, thrown: ScanCancelled): Reply {
    return () => {
      abort.abort();
      throw thrown;
    };
  }

  it.each([
    ["the first step", 0],
    ["a later step", 4],
    ["the last step", TOTAL - 1],
  ] as [string, number][])("during %s ends the scan as cancelled, not as a failure", async (_where, index) => {
    const abort = new AbortController();
    const thrown = new ScanCancelled();
    const scan = start({ [nth(NAMES, index)]: cancelledInFlight(abort, thrown) }, { signal: abort.signal });

    expect(await failure(scan.done)).toBe(thrown);
    expect(scan.sent.map((s) => s.collector)).toEqual(NAMES.slice(0, index + 1));
    // The cancelled step is neither logged nor turned into a gap.
    expect(scan.events.map((e) => e.collector)).toEqual(NAMES.slice(0, index));
    expect(scan.events.some((e) => e.error)).toBe(false);
    if (index > 0) expect(nth(scan.answers, index - 1).report.warnings).toBeUndefined();
  });

  it("between two steps makes no further request", async () => {
    const abort = new AbortController();
    const scan = start(
      {
        // The answer arrives, and the visitor cancels before the next step goes out.
        repos: (sent) => {
          abort.abort();
          return returned(sent);
        },
      },
      { signal: abort.signal },
    );

    expect(await failure(scan.done)).toBeInstanceOf(ScanCancelled);
    expect(scan.sent.map((s) => s.collector)).toEqual(["profile", "orgs", "repos"]);
    expect(scan.events.map((e) => e.collector)).toEqual(["profile", "orgs", "repos"]);
  });

  it("before the scan has started makes no request at all", async () => {
    const abort = new AbortController();
    abort.abort();
    const scan = start({}, { signal: abort.signal });
    expect(await failure(scan.done)).toBeInstanceOf(ScanCancelled);
    expect(scan.sent).toEqual([]);
    expect(scan.events).toEqual([]);
  });

  /**
   * What stepHosted throws when the cancel lands after the response headers
   * and before the body has been read: reading the body fails, and that is
   * taken for an answer that was not JSON.
   */
  const cutOffMidBody = (abort: AbortController): Reply => () => {
    abort.abort();
    throw new StepError("the server answered 200", 200);
  };

  it("BUG: a first step cut off by the cancel is shown as a failed scan, 'the server answered 200'", async () => {
    const abort = new AbortController();
    const scan = start({ profile: cutOffMidBody(abort) }, { signal: abort.signal });
    expect(await failure(scan.done)).toBeInstanceOf(ScanCancelled);
  });

  it("on a later step cut off the same way still ends as cancelled, with no further request", async () => {
    const abort = new AbortController();
    const scan = start({ repos: cutOffMidBody(abort) }, { signal: abort.signal });
    expect(await failure(scan.done)).toBeInstanceOf(ScanCancelled);
    expect(scan.sent.map((s) => s.collector)).toEqual(["profile", "orgs", "repos"]);
  });
});

/* ------------------------------------------------------------ progress --- */

describe("progress", () => {
  it("is reported once per step, counting up to the total", async () => {
    const scan = start();
    await scan.done;
    expect(scan.events.map((e) => [e.collector, e.done, e.total])).toEqual(
      NAMES.map((name, i) => [name, i + 1, TOTAL]),
    );
    expect(scan.events.every((e) => e.error === undefined)).toBe(true);
  });

  it("says what the step found and how long that step took", async () => {
    const scan = start({
      profile: (sent) => {
        const answer = returned(sent);
        answer.report.profile = PROFILE;
        return answer;
      },
      repos: (sent) => {
        // This one is slower than the rest: 1.5 s and another 12.34 s.
        vi.setSystemTime(Date.now() + 12_340);
        const answer = returned(sent);
        answer.report.repos = some(2);
        return answer;
      },
    });
    await scan.done;
    expect(scan.events.slice(0, 4).map((e) => e.message)).toEqual([
      "found Target Account, 1.5 s",
      "0 organizations, 1.5 s",
      "2 repositories, 13.8 s",
      "no contribution history, 1.5 s",
    ]);
  });

  it("words an empty contribution history for a scan with no token at all", async () => {
    const scan = start({}, { anonymous: true });
    await scan.done;
    expect(nth(scan.events, 3).message).toBe("skipped, it needs a token, 1.5 s");
  });

  it("reports a failed step once, as an error, and counts it as done", async () => {
    const scan = start({
      repos: refuse(504, "it ran past the server's time limit"),
      relations: refuse(0, "could not reach the server (Failed to fetch)"),
    });
    await scan.done;

    expect(scan.events).toHaveLength(TOTAL);
    expect(scan.events.map((e) => e.done)).toEqual(NAMES.map((_name, i) => i + 1));
    expect(scan.events.filter((e) => e.error)).toEqual([
      { collector: "repos", message: "did not return: it ran past the server's time limit", done: 3, total: TOTAL, error: true },
      {
        collector: "relations",
        message: "did not return: could not reach the server (Failed to fetch)",
        done: TOTAL,
        total: TOTAL,
        error: true,
      },
    ]);
  });
});

/* ------------------------------------------- what a step may send back --- */

describe("an answer the loop does not expect", () => {
  // The loop takes the report as it comes and does not compare its target with
  // the one it asked for. The server does: a report posted for another account
  // is answered with a 400, which ends the scan.
  it("a report for a different account is handed on and returned as it came", async () => {
    const scan = start({
      orgs: (sent) => {
        const answer = returned(sent);
        answer.report.target = "someone-else";
        return answer;
      },
    });
    const report = await scan.done;

    expect(nth(scan.sent, 2).target).toBe("target");
    expect(nth(scan.sent, 2).held?.target).toBe("someone-else");
    expect(report.target).toBe("someone-else");
    expect(scan.sent).toHaveLength(TOTAL);
  });

  // stepHosted never resolves without a report: it throws first. This is what
  // the loop does with a step function that is less careful.
  it("no report from the first step stops the scan with an error", async () => {
    const scan = start({ profile: (sent) => ({ ...returned(sent), report: undefined as unknown as Report }) });
    const error = await failure(scan.done);
    expect(error).toBeInstanceOf(Error);
    expect(error).not.toBeInstanceOf(ScanCancelled);
    expect(scan.sent).toHaveLength(1);
    expect(scan.events).toEqual([]);
  });

  it("BUG: no report from a later step throws away the report so far and ends the scan with a TypeError's text", async () => {
    const scan = start({ repos: (sent) => ({ ...returned(sent), report: undefined as unknown as Report }) });
    const report = await scan.done;
    expect(parts(report)).toEqual(NAMES.filter((name) => name !== "repos"));
    expect((report.warnings ?? []).map((w) => [w.collector, w.kind])).toEqual([["repos", "gap"]]);
  });
});

/* --------------------------------------------------------------- found --- */

/** A report with this many records in every list a collector fills. */
/** One row of the accounts-elsewhere list, on the basis given. */
function presence(basis: Basis, i: number): Presence {
  return {
    platform: "example",
    handle: `${basis}-${i}`,
    basis,
    _prov: { source: "a test", fetched_at: NOW, confidence: "verified" },
  };
}

function reportWith(count: (index: number) => number): Report {
  return {
    ...EMPTY,
    profile: PROFILE,
    orgs: some(count(0)),
    repos: some(count(1)),
    contributions: some(count(2)),
    releases: some(count(3)),
    commits: some(count(4)),
    pull_requests: some(count(5)),
    advisories: some(count(6)),
    emails: some(count(7)),
    starred: some(count(8)),
    recent_activity: some(count(9)),
    mentions: some(count(10)),
    discussions: some(count(11)),
    issues: some(count(12)),
    removed_commits: some(count(13)),
    // Three collectors add to the one list of accounts elsewhere, so the
    // line for each counts only the rows its own basis covers.
    elsewhere: [
      ...some(count(14)).map((_, i) => presence("declared", i)),
      ...some(count(15)).map((_, i) => presence("proof", i)),
    ],
    packages: some(count(16)),
    web_mentions: some(count(17)),
    relations: some(count(18)),
  };
}

const NONE = reportWith(() => 0);
const ONE = reportWith(() => 1);
// A different count in every list, so a line that read the wrong list shows.
const FULL = reportWith((index) => index + 2);

/** The line for each collector: nothing found, one record, and the full report. */
const LINES: [collector: string, empty: string, one: string, full: string][] = [
  ["profile", "profile read", "found Target Account", "found Target Account"],
  ["orgs", "0 organizations", "1 organization", "2 organizations"],
  ["repos", "0 repositories", "1 repository", "3 repositories"],
  ["contribs", "no contribution history", "1 year of contributions", "4 years of contributions"],
  ["releases", "0 releases", "1 release", "5 releases"],
  ["commits", "0 commits", "1 commit", "6 commits"],
  ["prs", "0 pull requests", "1 pull request", "7 pull requests"],
  ["advisories", "0 advisories", "1 advisory", "8 advisories"],
  ["emails", "0 addresses", "1 address", "9 addresses"],
  ["stars", "0 starred repositories", "1 starred repository", "10 starred repositories"],
  ["activity", "0 recent events", "1 recent event", "11 recent events"],
  ["mentions", "0 threads naming the account", "1 thread naming the account", "12 threads naming the account"],
  ["discussions", "0 discussions", "1 discussion", "13 discussions"],
  ["issues", "0 issues", "1 issue", "14 issues"],
  ["removed", "0 removed commits", "1 removed commit", "15 removed commits"],
  ["declared", "0 declared links", "1 declared link", "16 declared links"],
  ["elsewhere", "0 accounts elsewhere", "2 accounts elsewhere", "33 accounts elsewhere"],
  ["packages", "0 packages", "1 package", "18 packages"],
  ["web", "0 pages linking to it", "1 page linking to it", "19 pages linking to it"],
  ["relations", "0 relationships", "1 relationship", "20 relationships"],
];

describe("what a step found", () => {
  it("has a line of its own for every collector the server runs", () => {
    expect(LINES.map(([collector]) => collector)).toEqual(NAMES);
    for (const name of NAMES) expect(found(name, FULL, false), name).not.toBe("done");
  });

  describe.each([
    ["with a token", false],
    ["with no token", true],
  ] as [string, boolean][])("%s", (_case, anonymous) => {
    it.each(LINES)("%s, on a report with nothing in it", (collector, empty) => {
      // The one line the token changes: an empty history has a different cause.
      const expected = collector === "contribs" && anonymous ? "skipped, it needs a token" : empty;
      expect(found(collector, EMPTY, anonymous)).toBe(expected);
      // A list that is there and empty reads the same as one that is absent.
      const bare = collector === "profile" ? EMPTY : NONE;
      expect(found(collector, bare, anonymous)).toBe(expected);
    });

    it.each(LINES)("%s, on a full report", (collector, _empty, _one, full) => {
      expect(found(collector, FULL, anonymous)).toBe(full);
    });

    it.each(LINES.filter(([collector]) => collector !== "contribs"))("%s, with one record", (collector, _empty, one) => {
      expect(found(collector, ONE, anonymous)).toBe(one);
    });

    it("BUG: contribs, with one record, says '1 years of contributions'", () => {
      expect(found("contribs", ONE, anonymous)).toBe("1 year of contributions");
    });
  });

  it("groups a large count in thousands", () => {
    expect(found("commits", { ...EMPTY, commits: some(1234) }, false)).toBe("1,234 commits");
    expect(found("contribs", { ...EMPTY, contributions: some(1000) }, true)).toBe("1,000 years of contributions");
  });

  it("says only that the profile was read when it carries no name", () => {
    expect(found("profile", { ...EMPTY, profile: { ...PROFILE, name: undefined } }, false)).toBe("profile read");
    expect(found("profile", { ...EMPTY, profile: { ...PROFILE, name: "" } }, false)).toBe("profile read");
  });

  // The name is the account's own text. found hands it on untouched, and the
  // page escapes the whole line when it writes it into the log. Escaping here
  // as well would show the visitor "&lt;" where the account wrote "<".
  it("hands the profile name on as it is, for the page to escape", () => {
    const name = `<img src=x onerror=alert(1)> & "co"`;
    expect(found("profile", { ...EMPTY, profile: { ...PROFILE, name } }, false)).toBe(`found ${name}`);
  });

  it("has only 'done' to say for a name it does not know", () => {
    // "runner" and "scan" label lines of a local scan, which words its own.
    for (const name of ["runner", "scan", "hosted", "", "Profile", "repos ", "keys"]) {
      expect(found(name, FULL, false), JSON.stringify(name)).toBe("done");
      expect(found(name, EMPTY, true), JSON.stringify(name)).toBe("done");
    }
  });
});

/* ------------------------------------------------------------ username --- */

describe("the check on a username", () => {
  const VALID = [
    "a",
    "Z",
    "7",
    "octocat",
    "acme-corp",
    "a-friend",
    "a-b-c-d",
    "0-0",
    "1a",
    "a1",
    "OctoCat",
    "a".repeat(39),
    // Hyphens everywhere they may stand, at the full length.
    `${"a-".repeat(19)}a`,
  ];

  const INVALID: [why: string, value: string][] = [
    ["empty", ""],
    ["a hyphen alone", "-"],
    ["a leading hyphen", "-octocat"],
    ["a trailing hyphen", "octocat-"],
    ["a trailing hyphen on one letter", "a-"],
    ["a double hyphen", "acme--corp"],
    ["a triple hyphen", "acme---corp"],
    ["only hyphens", "--"],
    ["40 characters", "a".repeat(40)],
    ["39 characters and a hyphen at the end", `${"a".repeat(38)}-`],
    ["a space inside", "acme corp"],
    ["a space before", " octocat"],
    ["a space after", "octocat "],
    ["a tab", "a\tb"],
    ["a line break at the end", "octocat\n"],
    ["a second line", "octocat\nacme-corp"],
    ["an underscore", "acme_corp"],
    ["a dot", "acme.corp"],
    ["a slash", "acme/corp"],
    ["a path that climbs", "../etc"],
    ["an at sign", "@octocat"],
    ["a question mark", "octocat?tab=repositories"],
    ["a hash", "octocat#readme"],
    ["a percent escape", "acme%2dcorp"],
    ["an accented letter", "café"],
    ["a Cyrillic letter that looks Latin", "оctocat"],
    ["full width digits", "１２３"],
    ["a null character", "octo\u0000cat"],
    ["an emoji", "octo\u{1f600}"],
  ];

  it("accepts what GitHub allows: 1 to 39 letters, digits and single hyphens", () => {
    for (const value of VALID) expect(isUsername(value), value).toBe(true);
  });

  it.each(INVALID)("refuses %s", (_why, value) => {
    expect(isUsername(value)).toBe(false);
  });

  /** The rule the server applies, ValidTarget in hosted/hosted.go, rewritten here by hand. */
  function serverRule(s: string): boolean {
    if (s === "" || s.length > 39) return false;
    if (s.startsWith("-") || s.endsWith("-") || s.includes("--")) return false;
    return [...s].every((c) => /^[A-Za-z0-9-]$/.test(c));
  }

  // The page must never let through a name the server then refuses, nor turn
  // away one the server would scan. Every string of up to five characters
  // over a small alphabet is short enough to try them all.
  it("agrees with the server's rule on every short string there is", () => {
    const alphabet = ["a", "Z", "7", "-", "_", " "];
    let words = [""];
    let tried = 0;
    for (let length = 0; length <= 5; length++) {
      for (const word of words) {
        tried++;
        if (isUsername(word) !== serverRule(word)) {
          throw new Error(`the page and the server disagree on ${JSON.stringify(word)}`);
        }
      }
      words = words.flatMap((word) => alphabet.map((c) => word + c));
    }
    expect(tried).toBe(1 + 6 + 36 + 216 + 1296 + 7776);
  });

  it("agrees with the server's rule on the examples above", () => {
    for (const value of VALID) expect(serverRule(value), value).toBe(true);
    for (const [, value] of INVALID) expect(serverRule(value), JSON.stringify(value)).toBe(false);
  });

  describe("the pattern alone", () => {
    it("checks the characters, the first one, and that no two hyphens meet", () => {
      for (const value of VALID) expect(USERNAME.test(value), value).toBe(true);
      for (const value of ["", "-", "-octocat", "acme--corp", "acme_corp", "acme corp", "octocat\n", "café"]) {
        expect(USERNAME.test(value), JSON.stringify(value)).toBe(false);
      }
    });

    // Why the page asks isUsername: these two rules are not in the pattern.
    it("does not check the last character or the length", () => {
      expect(USERNAME.test("octocat-")).toBe(true);
      expect(USERNAME.test("a".repeat(40))).toBe(true);
    });

    it("carries no state from one test to the next", () => {
      // A global or sticky flag would make every second call start mid string.
      expect(USERNAME.flags).toBe("");
    });
  });
});

/* ------------------------------------------- the collectors added later --- */

/**
 * Six collectors read more than GitHub's own record of an account. They are
 * kept apart from NAMES on purpose: NAMES is a copy of collect.Pipeline, and
 * these are not registered there yet. When they are, they join NAMES and
 * LINES above in the pipeline's order and this block can go.
 */
const LATER: [collector: string, empty: string, one: string, many: string][] = [
  ["issues", "0 issues", "1 issue", "3 issues"],
  ["removed", "0 removed commits", "1 removed commit", "3 removed commits"],
  ["declared", "0 declared links", "1 declared link", "2 declared links"],
  ["elsewhere", "0 accounts elsewhere", "1 account elsewhere", "3 accounts elsewhere"],
  ["packages", "0 packages", "1 package", "3 packages"],
  ["web", "0 pages linking to it", "1 page linking to it", "3 pages linking to it"],
];

describe("what a step of a later collector found", () => {
  /** Every list these collectors fill, with this many records in each. */
  const holding = (count: number): Report => ({
    ...EMPTY,
    issues: some(count),
    removed_commits: some(count),
    elsewhere: some(count),
    packages: some(count),
    web_mentions: some(count),
  });

  it.each(LATER)("%s has a line of its own, with a token or without", (collector, empty) => {
    for (const anonymous of [false, true]) {
      expect(found(collector, EMPTY, anonymous)).toBe(empty);
      // A list that is there and empty reads the same as one that is absent.
      expect(found(collector, holding(0), anonymous)).toBe(empty);
      expect(found(collector, EMPTY, anonymous)).not.toBe("done");
    }
  });

  it.each(LATER.filter(([collector]) => collector !== "declared"))("%s counts its own list", (collector, _empty, one, many) => {
    expect(found(collector, holding(1), false)).toBe(one);
    expect(found(collector, holding(3), false)).toBe(many);
  });

  it("declared counts only the rows that rest on the account's own links", () => {
    // The list of accounts elsewhere is filled by three collectors. A line
    // that counted all of it would credit this step with what another found.
    const tied = (basis: string) => ({ platform: "website", basis }) as NonNullable<Report["elsewhere"]>[number];
    const one = { ...EMPTY, elsewhere: [tied("proof"), tied("declared"), tied("same_name")] };
    const two = { ...EMPTY, elsewhere: [tied("declared"), tied("packages"), tied("declared")] };
    expect(found("declared", one, false)).toBe("1 declared link");
    expect(found("declared", two, false)).toBe("2 declared links");
    expect(found("elsewhere", one, false)).toBe("3 accounts elsewhere");
    // Rows with nothing in them, as a careless report could carry, are not counted.
    expect(found("declared", { ...EMPTY, elsewhere: some(3) }, false)).toBe("0 declared links");
  });
});

/* ------------------------- the collectors that read what is said in passing --- */

/**
 * The five collectors that read what GitHub says on records about something
 * else. They are not in NAMES either: like the six above, they are not
 * registered in collect.Pipeline as this page's copy of it has them.
 */
const IN_PASSING: [collector: string, empty: string, one: string, many: string][] = [
  [
    "unlinked",
    "0 commit authors tied to no account",
    "1 commit author tied to no account",
    "3 commit authors tied to no account",
  ],
  ["access", "0 repositories it has access to", "1 repository it has access to", "3 repositories it has access to"],
  ["footprint", "0 deployment environments", "1 deployment environment", "3 deployment environments"],
  ["code", "0 files naming it", "1 file naming it", "3 files naming it"],
];

describe("what a step of a collector of what is said in passing found", () => {
  /** Every list these collectors fill, with this many records in each. */
  const holding = (count: number): Report => ({
    ...EMPTY,
    unlinked_authors: some(count),
    access: some(count),
    deployments: some(count),
    code_mentions: some(count),
  });

  it.each(IN_PASSING)("%s has a line of its own, with a token or without", (collector, empty) => {
    for (const anonymous of [false, true]) {
      expect(found(collector, EMPTY, anonymous)).toBe(empty);
      // A list that is there and empty reads the same as one that is absent.
      expect(found(collector, holding(0), anonymous)).toBe(empty);
      expect(found(collector, EMPTY, anonymous)).not.toBe("done");
    }
  });

  it.each(IN_PASSING)("%s counts its own list", (collector, _empty, one, many) => {
    expect(found(collector, holding(1), false)).toBe(one);
    expect(found(collector, holding(3), false)).toBe(many);
  });

  // The circle names nobody and tallies free text, so a count of its rows
  // would be a count of spellings. What it measured is how many accounts
  // around this one it managed to read.
  it("the circle counts the accounts it read and not the values it tallied", () => {
    const circle = (read: [number, number], tallies: number): Report => ({
      ...EMPTY,
      circle: {
        following_total: 100,
        following_read: read[0],
        followers_total: 100,
        followers_read: read[1],
        following_locations: some(tallies),
        follower_companies: some(tallies),
        _prov: { source: "a test", fetched_at: NOW, confidence: "inferred" },
      },
    });
    for (const anonymous of [false, true]) {
      expect(found("circle", EMPTY, anonymous)).toBe("0 accounts around it read");
      expect(found("circle", circle([0, 0], 0), anonymous)).toBe("0 accounts around it read");
    }
    expect(found("circle", circle([61, 35], 9), false)).toBe("96 accounts around it read");
    expect(found("circle", circle([1000, 2000], 0), false)).toBe("3,000 accounts around it read");
  });

  // Three lists are filled by a step that already had a line. Each one says
  // what the step read, rather than leaving half of it out of the log.
  it("the contributions step says the calendar it read as well", () => {
    const years = some<NonNullable<Report["contributions"]>[number]>(4);
    expect(found("contribs", { ...EMPTY, contributions: years }, false)).toBe("4 years of contributions");
    expect(found("contribs", { ...EMPTY, contributions: years, calendar: some(1) }, false)).toBe(
      "4 years of contributions, 1 day of calendar",
    );
    expect(found("contribs", { ...EMPTY, contributions: years, calendar: some(1461) }, false)).toBe(
      "4 years of contributions, 1,461 days of calendar",
    );
    // No history at all: the reason for that is still the whole line.
    expect(found("contribs", { ...EMPTY, calendar: some(300) }, false)).toBe("no contribution history");
    expect(found("contribs", { ...EMPTY, calendar: some(300) }, true)).toBe("skipped, it needs a token");
  });

  it("the commits step says the signing keys it read out of them", () => {
    expect(found("commits", { ...EMPTY, commits: some(6) }, false)).toBe("6 commits");
    expect(found("commits", { ...EMPTY, commits: some(6), signing_keys: some(1) }, false)).toBe(
      "6 commits, 1 signing key",
    );
    expect(found("commits", { ...EMPTY, commits: some(0), signing_keys: some(2) }, false)).toBe(
      "0 commits, 2 signing keys",
    );
  });

  it("the stars step says the lists the stars are sorted into", () => {
    expect(found("stars", { ...EMPTY, starred: some(9) }, false)).toBe("9 starred repositories");
    expect(found("stars", { ...EMPTY, starred: some(9), star_lists: some(1) }, false)).toBe(
      "9 starred repositories in 1 list",
    );
    expect(found("stars", { ...EMPTY, starred: some(9), star_lists: some(3) }, false)).toBe(
      "9 starred repositories in 3 lists",
    );
  });
});

/* -------------------------------------------- the check on a repository --- */

describe("the check on a repository name", () => {
  const VALID = [
    "a/b",
    "octocat/Hello-World",
    "acme-corp/engine",
    "acme-corp/engine.js",
    "acme-corp/.github",
    "acme-corp/a_b-c.d",
    "0/0",
    `${"a".repeat(39)}/${"b".repeat(100)}`,
  ];

  const INVALID: [why: string, value: string][] = [
    ["empty", ""],
    ["an account and not a repository", "octocat"],
    ["an owner with no name", "acme-corp/"],
    ["a name with no owner", "/engine"],
    ["a third part", "acme-corp/engine/extra"],
    ["a path that climbs out", "acme-corp/../../users/target"],
    ["a dot segment", "acme-corp/.."],
    ["a query string", "acme-corp/engine?per_page=1"],
    ["a hash", "acme-corp/engine#readme"],
    ["a percent escape", "acme-corp/engine%2f.."],
    ["a space inside", "acme corp/engine"],
    ["a space in the name", "acme-corp/en gine"],
    ["a leading hyphen on the owner", "-acme/engine"],
    ["an underscore in the owner", "acme_corp/engine"],
    ["a 40 character owner", `${"a".repeat(40)}/engine`],
    ["a 101 character name", `acme-corp/${"b".repeat(101)}`],
    ["a backslash", "acme-corp\\engine"],
    ["a line break", "acme-corp/engine\n"],
    ["a null character", "acme-corp/eng\u0000ine"],
    ["an at sign", "acme-corp/engine@main"],
  ];

  it("accepts what GitHub allows: owner/name", () => {
    for (const value of VALID) expect(isRepoName(value), value).toBe(true);
  });

  it.each(INVALID)("refuses %s", (_why, value) => {
    expect(isRepoName(value)).toBe(false);
  });

  /** The rule the server applies, collect.ValidRepoName, rewritten here by hand. */
  function serverRule(s: string): boolean {
    if (s.includes("..")) return false;
    return /^[A-Za-z0-9][A-Za-z0-9-]{0,38}\/[A-Za-z0-9._-]{1,100}$/.test(s);
  }

  // The page must never let through a name the server then refuses, nor turn
  // away one it would read. Every short string over a small alphabet is
  // tried, so no corner is left to an example nobody thought of.
  it("agrees with the server's rule on every short string there is", () => {
    const alphabet = ["a", "7", "-", ".", "/", "_", " "];
    let words = [""];
    for (let length = 0; length <= 4; length++) {
      for (const word of words) {
        if (isRepoName(word) !== serverRule(word)) {
          throw new Error(`the page and the server disagree on ${JSON.stringify(word)}`);
        }
      }
      words = words.flatMap((word) => alphabet.map((c) => word + c));
    }
  });

  it("takes the repository out of what a person pastes", () => {
    const cases: [typed: string, want: string][] = [
      ["acme-corp/engine", "acme-corp/engine"],
      ["  acme-corp/engine  ", "acme-corp/engine"],
      ["https://github.com/acme-corp/engine", "acme-corp/engine"],
      ["https://github.com/acme-corp/engine/", "acme-corp/engine"],
      ["http://github.com/acme-corp/engine", "acme-corp/engine"],
      ["github.com/acme-corp/engine", "acme-corp/engine"],
      ["https://github.com/acme-corp/engine.git", "acme-corp/engine"],
      ["https://GitHub.com/acme-corp/engine", "acme-corp/engine"],
      ["@acme-corp/engine", "acme-corp/engine"],
      // Left as it is: the address of a page inside the repository is not the
      // repository, and silently reading a different one would be worse than
      // saying no.
      ["https://github.com/acme-corp/engine/tree/main", "acme-corp/engine/tree/main"],
      ["https://example.com/acme-corp/engine", "https://example.com/acme-corp/engine"],
    ];
    for (const [typed, want] of cases) expect(cleanRepoName(typed), typed).toBe(want);
    expect(isRepoName(cleanRepoName("https://github.com/acme-corp/engine.git"))).toBe(true);
    expect(isRepoName(cleanRepoName("https://example.com/acme-corp/engine"))).toBe(false);
    expect(isRepoName(cleanRepoName("https://github.com/acme-corp/engine/tree/main"))).toBe(false);
  });
});

/* ---------------------------------------------- forks, added last of all --- */

describe("what the forks step found", () => {
  const forks = (states: string[]): Report => ({
    ...EMPTY,
    forks: states.map((state, i) => ({
      repo: `target/fork-${i}`,
      state,
      _prov: { source: "a test", fetched_at: NOW, confidence: "verified" },
    })),
  });

  // A count of forks would say nothing: an account can own fifty and have
  // touched none of them. What the step measured is how many hold work
  // their parent does not.
  it("counts the forks that hold work of their own, not the forks", () => {
    for (const anonymous of [false, true]) {
      expect(found("forks", EMPTY, anonymous)).toBe("0 forks with work of their own");
      expect(found("forks", forks([]), anonymous)).toBe("0 forks with work of their own");
      expect(found("forks", forks(["same", "same", "unknown"]), anonymous)).toBe("0 forks with work of their own");
      expect(found("forks", forks(["ahead", "same"]), anonymous)).toBe("1 fork with work of its own");
      expect(found("forks", forks(["ahead", "ahead", "unknown"]), anonymous)).toBe("2 forks with work of their own");
    }
  });

  it("never reads as done, so a step that found nothing still says so", () => {
    expect(found("forks", EMPTY, false)).not.toBe("done");
  });
});
