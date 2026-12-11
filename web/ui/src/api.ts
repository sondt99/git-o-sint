import type { Changes, Meta, PublishedProfile, QuotaBucket, RepoHistory, Report, RunInfo, StoredScan, StoredScanInfo, StoredScanList } from "./types";

export interface ScanProgress {
  collector: string;
  message: string;
  done: number;
  total: number;
  error?: boolean;
}

export interface ScanHandlers {
  onProgress(event: ScanProgress): void;
  onQuota?(buckets: QuotaBucket[]): void;
}

/* ------------------------------------------------------------- token ---- */

const TOKEN_KEY = "gosint.token";
/** The first version of this page kept the token under this key, forever. */
const LEGACY_TOKEN_KEY = "gosint_pat";

/**
 * A GitHub token is a credential, so it is kept for the tab's lifetime only
 * unless the visitor asks for it to be remembered. The page renders text that
 * scanned accounts control, and a credential that outlives the visit is one
 * that any future mistake in that rendering could reach.
 */
export function loadToken(): { token: string; remembered: boolean } {
  try {
    localStorage.removeItem(LEGACY_TOKEN_KEY);
    const kept = localStorage.getItem(TOKEN_KEY);
    if (kept) return { token: kept, remembered: true };
    return { token: sessionStorage.getItem(TOKEN_KEY) ?? "", remembered: false };
  } catch {
    return { token: "", remembered: false };
  }
}

export function storeToken(token: string, remember: boolean): void {
  try {
    localStorage.removeItem(TOKEN_KEY);
    sessionStorage.removeItem(TOKEN_KEY);
    if (!token) return;
    (remember ? localStorage : sessionStorage).setItem(TOKEN_KEY, token);
  } catch {
    /* Private browsing or blocked site data: the field still works for this request. */
  }
}

/* -------------------------------------------------------------- meta ---- */

export async function fetchMeta(): Promise<Meta> {
  const res = await fetch("/api/meta");
  if (!res.ok) throw new Error(`meta: ${res.status}`);
  return (await res.json()) as Meta;
}

export async function fetchQuota(): Promise<QuotaBucket[]> {
  try {
    const res = await fetch("/api/quota");
    if (!res.ok) return [];
    return (await res.json()) as QuotaBucket[];
  } catch {
    return [];
  }
}

export async function fetchExistingReport(): Promise<Report | null> {
  try {
    const res = await fetch("/api/report");
    if (!res.ok) return null;
    return (await res.json()) as Report;
  } catch {
    return null;
  }
}

/* -------------------------------------------------------------- scan ---- */

/**
 * The local server streams collector progress over server sent events. A
 * hosted deployment runs inside one serverless invocation and cannot, so it
 * answers with a single JSON body instead. Both paths end with a Report.
 */
export function scanLocal(
  target: string,
  deep: boolean,
  handlers: ScanHandlers,
): { done: Promise<Report>; abort(): void } {
  const url = `/api/scan?target=${encodeURIComponent(target)}&deep=${deep ? 1 : 0}`;
  const source = new EventSource(url);
  let settled = false;
  let rejectRun: ((reason: Error) => void) | null = null;

  const done = new Promise<Report>((resolve, reject) => {
    rejectRun = reject;
    let report: Report | null = null;

    source.addEventListener("progress", (event) => {
      handlers.onProgress(JSON.parse((event as MessageEvent<string>).data) as ScanProgress);
    });
    source.addEventListener("quota", (event) => {
      handlers.onQuota?.(JSON.parse((event as MessageEvent<string>).data) as QuotaBucket[]);
    });
    source.addEventListener("report", (event) => {
      report = JSON.parse((event as MessageEvent<string>).data) as Report;
    });
    source.addEventListener("done", () => {
      settled = true;
      source.close();
      if (report) resolve(report);
      else reject(new Error("The scan finished without returning a report."));
    });
    source.addEventListener("failed", (event) => {
      settled = true;
      source.close();
      const payload = JSON.parse((event as MessageEvent<string>).data) as { error: string };
      reject(new Error(payload.error));
    });
    source.onerror = () => {
      if (settled) return;
      settled = true;
      source.close();
      reject(new Error("Lost the connection to the local server. Check that gosint serve is still running."));
    };
  });

  return {
    done,
    abort() {
      if (settled) return;
      settled = true;
      source.close();
      rejectRun?.(new ScanCancelled());
    },
  };
}

export class ScanCancelled extends Error {
  constructor() {
    super("cancelled");
    this.name = "ScanCancelled";
  }
}

export async function scanHosted(
  target: string,
  token: string,
  signal: AbortSignal,
): Promise<Report> {
  const headers: Record<string, string> = {};
  if (token) headers["X-GitHub-Token"] = token;

  let res: Response;
  try {
    res = await fetch(`/api/scan?target=${encodeURIComponent(target)}`, {
      method: "POST",
      headers,
      signal,
    });
  } catch (error) {
    if (signal.aborted) throw new ScanCancelled();
    throw new Error(
      `Could not reach the server (${error instanceof Error ? error.message : String(error)}). Check your connection and try again.`,
    );
  }

  let body: { error?: string; report?: Report };
  try {
    body = (await res.json()) as { error?: string; report?: Report };
  } catch {
    // Cancelled while the answer was still arriving: that is a cancel, not
    // an unreadable answer.
    if (signal.aborted) throw new ScanCancelled();
    // A platform timeout or crash answers with an HTML error page, not JSON.
    throw new Error(
      res.status === 504
        ? "The scan ran past the server's time limit before it could answer. Try again, or use the command line tool for a large account."
        : `The server answered ${res.status} without a readable body.`,
    );
  }
  if (!res.ok) throw new Error(body.error ?? `The server answered ${res.status}.`);
  if (!body.report) throw new Error("The server returned no report.");
  return body.report;
}

/**
 * Reads one repository's commit history.
 *
 * One request and one answer, on both servers: the local one reads the
 * repository to the end, a hosted one reads what fits in its time limit and
 * says so in the history's own warnings. There is nothing to stream, so the
 * page shows a clock and this returns when the read does.
 */
export async function fetchRepoHistory(
  repo: string,
  author: string,
  token: string,
  signal: AbortSignal,
): Promise<RepoHistory> {
  const headers: Record<string, string> = {};
  if (token) headers["X-GitHub-Token"] = token;
  const query = new URLSearchParams({ repo });
  if (author) query.set("author", author);

  let res: Response;
  try {
    res = await fetch(`/api/repo?${query.toString()}`, { headers, signal });
  } catch (error) {
    if (signal.aborted) throw new ScanCancelled();
    throw new Error(
      `Could not reach the server (${error instanceof Error ? error.message : String(error)}). Check your connection and try again.`,
    );
  }

  let body: { error?: string; history?: RepoHistory };
  try {
    body = (await res.json()) as { error?: string; history?: RepoHistory };
  } catch {
    if (signal.aborted) throw new ScanCancelled();
    // A platform timeout or crash answers with an HTML error page, not JSON.
    throw new Error(
      res.status === 504
        ? "The read ran past the server's time limit before it could answer. Run the command line tool for a repository this large."
        : `The server answered ${res.status} without a readable body.`,
    );
  }
  if (!res.ok) throw new Error(body.error ?? `The server answered ${res.status}.`);
  if (!body.history) throw new Error("The server returned no history.");
  return body.history;
}

export interface StepResult {
  collector: string;
  /** The collector to run next, empty when the scan is finished. */
  next: string;
  took_ms: number;
  report: Report;
  /** What the step learned about the rate limits, to hand to the next one. */
  limits?: QuotaBucket[];
}

/** A step that failed, with the status so the caller can tell a refusal from a hiccup. */
export class StepError extends Error {
  constructor(
    message: string,
    readonly status: number,
    /** The server's own name for the refusal, when it gave one. */
    readonly code = "",
  ) {
    super(message);
    this.name = "StepError";
  }
}

/* -------------------------------------------------------- stored scans -- */

/** Scans kept in the local store, newest first. A hosted server keeps none. */
export async function fetchRuns(): Promise<RunInfo[]> {
  try {
    const res = await fetch("/api/runs");
    if (!res.ok) return [];
    const runs = (await res.json()) as RunInfo[] | null;
    return Array.isArray(runs) ? runs : [];
  } catch {
    return [];
  }
}

/** Opens one stored scan. */
export async function fetchRun(id: number): Promise<Report> {
  const res = await fetch(`/api/run?id=${encodeURIComponent(String(id))}`);
  const body = (await res.json()) as Report & { error?: string };
  if (!res.ok) throw new Error(body.error ?? `the server answered ${res.status}`);
  return body;
}

/**
 * What changed between a stored scan and the one before it. Null means the
 * question could not be answered, which the page treats as nothing to show.
 */
export async function fetchChanges(runId: number): Promise<Changes | null> {
  try {
    const res = await fetch(`/api/diff?to=${encodeURIComponent(String(runId))}`);
    if (!res.ok) return null;
    return (await res.json()) as Changes;
  } catch {
    return null;
  }
}

/* --------------------------------------------- scans this deployment kept -- */

/**
 * A stored scan that is not there. It is its own error because the page
 * answers it with a page of its own: an account nobody has scanned here is
 * not a failure, and must never be shown as an empty report.
 */
export class StoredMissing extends Error {
  constructor(readonly login: string) {
    super(`nothing is stored for ${login}`);
    this.name = "StoredMissing";
  }
}

/**
 * Lists the scans this deployment kept of one account, newest first and
 * without their reports.
 *
 * A failure here is an empty list and not an error: the page it decorates
 * has already loaded, and a reader who gets the scan they asked for should
 * not be shown a failure about the list of the others.
 */
export async function fetchStoredScans(login: string): Promise<StoredScanInfo[]> {
  try {
    const res = await fetch(`/api/stored?login=${encodeURIComponent(login)}&scans=1`);
    if (!res.ok) return [];
    const body = (await res.json()) as Partial<StoredScanList>;
    return Array.isArray(body?.scans) ? body.scans : [];
  } catch {
    return [];
  }
}

/**
 * Reads the scan this deployment kept for one account: the newest one, or a
 * particular one by its id.
 */
export async function fetchStored(login: string, id = 0): Promise<StoredScan> {
  const query = new URLSearchParams({ login });
  if (id > 0) query.set("id", String(id));

  let res: Response;
  try {
    res = await fetch(`/api/stored?${query.toString()}`);
  } catch (error) {
    throw new Error(
      `Could not reach the server (${error instanceof Error ? error.message : String(error)}). Check your connection and try again.`,
    );
  }
  let body: Partial<StoredScan> & { error?: string; code?: string };
  try {
    body = (await res.json()) as Partial<StoredScan> & { error?: string; code?: string };
  } catch {
    if (res.status === 404) throw new StoredMissing(login);
    throw new Error(`The server answered ${res.status} without a readable body.`);
  }
  if (res.status === 404) throw new StoredMissing(login);
  if (!res.ok) throw new Error(body.error ?? `The server answered ${res.status}.`);
  if (!body.report) throw new Error("The server returned no report.");
  return body as StoredScan;
}

/**
 * The accounts this deployment publishes. Anything that goes wrong is an
 * empty list: the cover shows the block only when there is one, and a server
 * that keeps nothing is not an error anybody needs to read about.
 */
export async function fetchPublished(): Promise<PublishedProfile[]> {
  try {
    const res = await fetch("/api/stored");
    if (!res.ok) return [];
    const body = (await res.json()) as { profiles?: PublishedProfile[] };
    return Array.isArray(body.profiles) ? body.profiles : [];
  } catch {
    return [];
  }
}

/* ------------------------------------------------------ request bodies -- */

/** Below this a body goes as it is: gzip has a fixed cost and nothing to win. */
const COMPRESS_FROM = 2048;

interface PackedBody {
  body: BodyInit;
  headers: Record<string, string>;
}

/**
 * Prepares a JSON body for posting, gzipped when the browser can do it.
 *
 * The page holds the report and posts it back whole, once per step of a hosted
 * scan and once per rendered download. Measured on a real scan that came to
 * 4.8 MB uploaded to produce an 856 KB report, and a hosting platform refuses
 * any single body over a few megabytes. A report is repetitive JSON and gzips
 * to about a quarter of its size.
 *
 * A browser without CompressionStream, or one where it fails, sends the body
 * plain. The server tells the two apart by looking at the body itself.
 */
export async function packJson(value: unknown): Promise<PackedBody> {
  const json = JSON.stringify(value);
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  if (json.length < COMPRESS_FROM || typeof CompressionStream === "undefined") {
    return { body: json, headers };
  }
  try {
    const packed = new Blob([json]).stream().pipeThrough(new CompressionStream("gzip"));
    const body = await new Response(packed).blob();
    return { body, headers: { ...headers, "Content-Encoding": "gzip" } };
  } catch {
    return { body: json, headers };
  }
}

/**
 * Runs one collector on the server and returns the report so far.
 *
 * A serverless function cannot stream and remembers nothing between calls, so
 * the page holds the report and hands it back with each step. That is what
 * lets a hosted scan show real progress, and it gives every collector the
 * platform's full time limit to itself.
 */
export async function stepHosted(
  target: string,
  collector: string,
  token: string,
  report: Report | null,
  limits: QuotaBucket[] | undefined,
  signal: AbortSignal,
): Promise<StepResult> {
  const packed: PackedBody = report
    ? // The limits travel with the report: each step runs in a fresh
      // process that would otherwise believe every allowance is full.
      await packJson({ report, limits })
    : { body: "", headers: { "Content-Type": "application/json" } };
  const headers = { ...packed.headers };
  if (token) headers["X-GitHub-Token"] = token;

  let res: Response;
  try {
    res = await fetch(
      `/api/step?target=${encodeURIComponent(target)}&collector=${encodeURIComponent(collector)}`,
      { method: "POST", headers, body: packed.body, signal },
    );
  } catch (error) {
    if (signal.aborted) throw new ScanCancelled();
    throw new StepError(
      `could not reach the server (${error instanceof Error ? error.message : String(error)})`,
      0,
    );
  }

  let body: Partial<StepResult> & { error?: string; code?: string };
  try {
    body = (await res.json()) as Partial<StepResult> & { error?: string; code?: string };
  } catch {
    if (signal.aborted) throw new ScanCancelled();
    // No JSON means the answer came from the platform in front of the server,
    // not from the server, so the status is all there is to go on.
    throw new StepError(platformReason(res.status), res.status);
  }
  if (!res.ok) throw new StepError(body.error ?? `the server answered ${res.status}`, res.status, body.code ?? "");
  if (!body.report) throw new StepError("the server returned no report", res.status);
  return body as StepResult;
}

/** Explains a refusal that came from the hosting platform itself. */
function platformReason(status: number): string {
  switch (status) {
    case 504:
      return "it ran past the server's time limit";
    case 413:
      return "the report is too large for the hosting platform to accept in one request";
    default:
      return `the server answered ${status}`;
  }
}

/* ----------------------------------------------------------- downloads -- */

function saveBlob(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.append(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 2000);
}

/** The data file needs no server: the page already holds the whole report. */
export function downloadJson(report: Report): void {
  const blob = new Blob([JSON.stringify(report, null, 2)], { type: "application/json" });
  saveBlob(blob, `gosint-${report.target}.json`);
}

/** The same, for one repository's history. The page holds all of it already. */
export function downloadHistoryJson(history: RepoHistory): void {
  const blob = new Blob([JSON.stringify(history, null, 2)], { type: "application/json" });
  saveBlob(blob, `gosint-${history.repo.replace(/\//g, "-")}.json`);
}

/**
 * Markdown and CSV are rendered by the same Go code the command line uses, so
 * a file downloaded here can never disagree with one the CLI wrote. The page
 * posts the report it holds and gets the rendered file back.
 */
export async function downloadRendered(
  report: Report,
  format: "md" | "csv",
  section?: string,
): Promise<void> {
  const query = new URLSearchParams({ format });
  if (section) query.set("section", section);
  const packed = await packJson(report);
  const res = await fetch(`/api/render?${query.toString()}`, {
    method: "POST",
    headers: packed.headers,
    body: packed.body,
  });
  if (!res.ok) {
    let reason = platformReason(res.status);
    try {
      const body = (await res.json()) as { error?: string };
      if (body.error) reason = body.error;
    } catch {
      /* keep the status based reason */
    }
    throw new Error(reason);
  }
  const suffix = format === "csv" && section ? `-${section}.csv` : `.${format}`;
  saveBlob(await res.blob(), `gosint-${report.target}${suffix}`);
}
