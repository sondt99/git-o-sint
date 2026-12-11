import type { Meta, QuotaBucket, Report } from "./types";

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

export interface StepResult {
  collector: string;
  /** The collector to run next, empty when the scan is finished. */
  next: string;
  took_ms: number;
  report: Report;
}

/** A step that failed, with the status so the caller can tell a refusal from a hiccup. */
export class StepError extends Error {
  constructor(
    message: string,
    readonly status: number,
  ) {
    super(message);
    this.name = "StepError";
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
  signal: AbortSignal,
): Promise<StepResult> {
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  if (token) headers["X-GitHub-Token"] = token;

  let res: Response;
  try {
    res = await fetch(
      `/api/step?target=${encodeURIComponent(target)}&collector=${encodeURIComponent(collector)}`,
      { method: "POST", headers, body: report ? JSON.stringify({ report }) : "", signal },
    );
  } catch (error) {
    if (signal.aborted) throw new ScanCancelled();
    throw new StepError(
      `could not reach the server (${error instanceof Error ? error.message : String(error)})`,
      0,
    );
  }

  let body: Partial<StepResult> & { error?: string };
  try {
    body = (await res.json()) as Partial<StepResult> & { error?: string };
  } catch {
    throw new StepError(
      res.status === 504 ? "it ran past the server's time limit" : `the server answered ${res.status}`,
      res.status,
    );
  }
  if (!res.ok) throw new StepError(body.error ?? `the server answered ${res.status}`, res.status);
  if (!body.report) throw new StepError("the server returned no report", res.status);
  return body as StepResult;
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
  const res = await fetch(`/api/render?${query.toString()}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(report),
  });
  if (!res.ok) {
    let reason = `the server answered ${res.status}`;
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
