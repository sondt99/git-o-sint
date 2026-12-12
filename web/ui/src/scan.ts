// The part of a scan that decides something, kept apart from the page.
//
// main.ts reads the document the moment it is imported, so nothing in it can
// be loaded by a test. Nothing here touches the document or starts anything on
// import: what this module needs from the page it is handed as arguments.

import { ScanCancelled, StepError } from "./api";
import type { ScanProgress, StepResult } from "./api";
import { num } from "./format";
import type { QuotaBucket, Report, Warning } from "./types";

/* ------------------------------------------------------------- username --- */

/**
 * The characters of a GitHub username: letters, digits and single hyphens,
 * not starting with a hyphen.
 *
 * By itself this is not the whole rule. It lets a hyphen at the end through,
 * and a name of any length, so the page asks isUsername and not this.
 */
export const USERNAME = /^[A-Za-z0-9](?:[A-Za-z0-9]|-(?!-))*$/;

/**
 * GitHub's own rule for a username, the same one the server applies before it
 * spends a request (ValidTarget in hosted/hosted.go). Checked here first so a
 * mistyped name is answered on the spot and not by a failed scan.
 */
export function isUsername(value: string): boolean {
  return value.length <= 39 && USERNAME.test(value) && !value.endsWith("-");
}

/* ------------------------------------------------------------ repository --- */

/**
 * A repository's full name, owner/name, as GitHub allows them. The same rule
 * the server applies before it spends a request (collect.ValidRepoName), so a
 * mistyped name is answered here and not by a failed read.
 */
export const REPO_NAME = /^[A-Za-z0-9][A-Za-z0-9-]{0,38}\/[A-Za-z0-9._-]{1,100}$/;

export function isRepoName(value: string): boolean {
  return REPO_NAME.test(value) && !value.includes("..");
}

/**
 * Takes what a person actually types or pastes and leaves owner/name.
 *
 * The address in the browser's bar is the obvious thing to paste, and
 * `git clone` hands out the same address with .git on the end. Neither is a
 * repository name, and both mean one.
 */
export function cleanRepoName(value: string): string {
  let name = value.trim();
  for (const prefix of ["https://github.com/", "http://github.com/", "github.com/", "@"]) {
    if (name.toLowerCase().startsWith(prefix)) {
      name = name.slice(prefix.length);
      break;
    }
  }
  name = name.replace(/\/+$/, "");
  if (name.toLowerCase().endsWith(".git")) name = name.slice(0, -4);
  return name;
}

/* ---------------------------------------------------------- the scan log --- */

/** What a collector found, said in a few words for the scan log. */
export function found(collector: string, r: Report, anonymous: boolean): string {
  const n = (list: unknown[] | undefined, one: string, many: string) => {
    const count = list?.length ?? 0;
    return `${num(count)} ${count === 1 ? one : many}`;
  };
  switch (collector) {
    case "profile":
      return r.profile?.name ? `found ${r.profile.name}` : "profile read";
    case "orgs":
      return n(r.orgs, "organization", "organizations");
    case "repos":
      return n(r.repos, "repository", "repositories");
    case "contribs":
      if (r.contributions?.length) {
        const years =
          r.contributions.length === 1
            ? "1 year of contributions"
            : `${num(r.contributions.length)} years of contributions`;
        // The same step reads the day by day calendar. Said on the same line
        // rather than left out: a reader watching the log would otherwise be
        // told less than the step measured.
        return r.calendar?.length ? `${years}, ${n(r.calendar, "day of calendar", "days of calendar")}` : years;
      }
      // Empty for a reason worth saying: this history exists only in
      // GraphQL, which GitHub does not open to a caller with no token.
      return anonymous ? "skipped, it needs a token" : "no contribution history";
    case "releases":
      return n(r.releases, "release", "releases");
    case "commits": {
      const commits = n(r.commits, "commit", "commits");
      // The signing keys are read out of the signatures on these same
      // commits, by this same step, so the line counts both.
      return r.signing_keys?.length
        ? `${commits}, ${n(r.signing_keys, "signing key", "signing keys")}`
        : commits;
    }
    case "prs":
      return n(r.pull_requests, "pull request", "pull requests");
    case "advisories":
      return n(r.advisories, "advisory", "advisories");
    case "emails":
      return n(r.emails, "address", "addresses");
    case "stars": {
      const starred = n(r.starred, "starred repository", "starred repositories");
      // The same step reads the named lists the stars are sorted into.
      return r.star_lists?.length ? `${starred} in ${n(r.star_lists, "list", "lists")}` : starred;
    }
    case "activity":
      return n(r.recent_activity, "recent event", "recent events");
    case "mentions":
      return n(r.mentions, "thread naming the account", "threads naming the account");
    case "discussions":
      return n(r.discussions, "discussion", "discussions");
    case "issues":
      return n(r.issues, "issue", "issues");
    case "removed":
      return n(r.removed_commits, "removed commit", "removed commits");
    case "unlinked":
      return n(
        r.unlinked_authors,
        "commit author tied to no account",
        "commit authors tied to no account",
      );
    case "access":
      return n(r.access, "repository it has access to", "repositories it has access to");
    case "footprint":
      // Pages sites go to the list of accounts elsewhere, which another step
      // also fills, so this line counts only what this step alone answers for.
      return n(r.deployments, "deployment environment", "deployment environments");
    case "circle":
      // A count of rows would be a count of spellings. What this step
      // measured is how many accounts around this one it managed to read.
      return r.circle
        ? `${num((r.circle.following_read ?? 0) + (r.circle.followers_read ?? 0))} accounts around it read`
        : "0 accounts around it read";
    case "forks":
      // A count of forks would say nothing: what this step measured is how
      // many of them hold work their parent does not.
      return n(
        (r.forks ?? []).filter((f) => f?.state === "ahead"),
        "fork with work of its own",
        "forks with work of their own",
      );
    case "code":
      return n(r.code_mentions, "file naming it", "files naming it");
    case "declared":
      // Three collectors add to the one list of accounts elsewhere. This one
      // is answered for by the rows that rest on the account's own links, so
      // the line does not count what another step found.
      return n(
        (r.elsewhere ?? []).filter((p) => p?.basis === "declared"),
        "declared link",
        "declared links",
      );
    case "elsewhere":
      return n(r.elsewhere, "account elsewhere", "accounts elsewhere");
    case "packages":
      return n(r.packages, "package", "packages");
    case "web":
      return n(r.web_mentions, "page linking to it", "pages linking to it");
    case "relations":
      return n(r.relations, "relationship", "relationships");
    default:
      return "done";
  }
}

/* --------------------------------------------- the gap a stopped scan leaves --- */

/**
 * The gap written when the server's limit for visitors ends a scan part way.
 * Every later step would be refused the same way, so this one gap stands for
 * all of them and says how far the scan got.
 */
export function stoppedGap(done: number, total: number, reason: string): Warning {
  return {
    collector: "hosted",
    kind: "gap",
    message: `the scan stopped after ${done} of ${total} parts, so the rest is missing. ${reason}`,
    at: new Date().toISOString(),
  };
}

/**
 * Reads back how far a scan got before the limit ended it, from the gap
 * stoppedGap wrote. Null for any other remark.
 *
 * The report header counts the parts a scan lost to the allowance, and a
 * report that was kept, or downloaded and opened again, has nothing left of
 * the stop but these words. So the reader sits beside the writer, where the
 * two cannot drift apart without a test noticing.
 */
export function stoppedAt(w: Warning): { done: number; total: number } | null {
  if (w?.collector !== "hosted" || typeof w.message !== "string") return null;
  const said = /^the scan stopped after (\d+) of (\d+) parts, so the rest is missing\./.exec(w.message);
  if (!said) return null;
  const done = Number(said[1]);
  const total = Number(said[2]);
  // A report is text somebody may have edited. A count that cannot be one is
  // no count, rather than a number to do arithmetic with.
  if (!Number.isSafeInteger(done) || !Number.isSafeInteger(total) || total === 0 || done > total) return null;
  return { done, total };
}

/* ------------------------------------------------------- a scan in steps --- */

/**
 * Runs one collector on the server and returns the report so far. The page
 * passes stepHosted. It is an argument so that the loop below can be run
 * against a server that exists only in a test.
 */
export type Step = (
  target: string,
  collector: string,
  token: string,
  report: Report | null,
  limits: QuotaBucket[] | undefined,
  signal: AbortSignal,
) => Promise<StepResult>;

export interface StepScan {
  target: string;
  /** The visitor's own GitHub token, empty when they gave none. */
  token: string;
  /** The collectors to run, in the order the server expects them. */
  collectors: readonly string[];
  /**
   * True when neither the visitor nor the server has a token. It changes only
   * how an empty result is worded: see the contribution history in found.
   */
  anonymous: boolean;
  step: Step;
  /**
   * Called once for every step that returned, became a gap, or met the
   * visitor limit. A step that ends the scan with an error, or is cancelled,
   * reports nothing: the page is about to leave the scan screen.
   */
  onProgress(event: ScanProgress): void;
  /** Aborting it cancels the scan. The step is what notices, and throws ScanCancelled. */
  signal: AbortSignal;
}

/**
 * Runs a hosted scan one collector at a time.
 *
 * Each step is its own request, so the progress reported is real: an event is
 * sent when a collector actually returns. A step that fails after the first
 * does not end the scan. The gap is written into the report and the next
 * collector runs, because a report missing one section is worth more than no
 * report.
 */
export async function scanInSteps(scan: StepScan): Promise<Report> {
  const { target, token, collectors: names, anonymous, onProgress, signal } = scan;

  let report: Report | null = null;
  let limits: QuotaBucket[] | undefined;
  for (let step = 0; step < names.length; step++) {
    const name = names[step] as string;
    const began = Date.now();
    try {
      const result = await scan.step(target, name, token, report, limits, signal);
      // Checked before it is taken. Taken first, an answer with no report
      // in it replaced everything collected so far with nothing, and the
      // scan ended on the text of a type error.
      if (!result.report) throw new StepError("the server returned no report", 200);
      report = result.report;
      limits = result.limits ?? limits;
      onProgress({
        collector: name,
        message: `${found(name, report, anonymous)}, ${((Date.now() - began) / 1000).toFixed(1)} s`,
        done: step + 1,
        total: names.length,
      });
    } catch (error) {
      // A cancel can land while an answer is still being read, and then it
      // surfaces as whatever the reader made of half a response. Whatever
      // the failure looks like, a scan the reader cancelled was cancelled.
      if (error instanceof ScanCancelled) throw error;
      if (signal.aborted) throw new ScanCancelled();
      const status = error instanceof StepError ? error.status : 0;
      const reason = error instanceof Error ? error.message : String(error);
      // The first step is the profile: without it there is nothing to build
      // on. A 4xx is the server refusing, and the next step would be refused
      // the same way.
      if (!report || [400, 401, 404, 413].includes(status)) throw new Error(reason);
      // The server's limit on scans made on its own allowance. Every later
      // step would be refused the same way, so the scan ends here with what
      // it has, and says once why the rest is missing.
      if (error instanceof StepError && error.code === "visitor_limit") {
        report.warnings = [...(report.warnings ?? []), stoppedGap(step, names.length, reason)];
        onProgress({ collector: name, message: "stopped: this server's limit for visitors was reached", done: step, total: names.length, error: true });
        break;
      }
      report.warnings = [
        ...(report.warnings ?? []),
        {
          collector: name,
          kind: "gap",
          message: `this part of the scan did not return (${reason}), so anything it would have added is missing`,
          at: new Date().toISOString(),
        },
      ];
      onProgress({ collector: name, message: `did not return: ${reason}`, done: step + 1, total: names.length, error: true });
    }
  }
  if (!report) throw new Error("The scan returned nothing.");
  report.finished_at = new Date().toISOString();
  return report;
}
