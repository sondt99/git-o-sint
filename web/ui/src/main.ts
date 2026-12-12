import "./styles.css";
import {
  ScanCancelled,
  StoredMissing,
  downloadHistoryJson,
  downloadJson,
  downloadRendered,
  fetchChanges,
  fetchExistingReport,
  fetchMeta,
  fetchPublished,
  fetchQuota,
  fetchRepoHistory,
  fetchRun,
  fetchRuns,
  fetchStored,
  fetchStoredScans,
  loadToken,
  scanHosted,
  scanLocal,
  stepHosted,
  storeToken,
} from "./api";
import type { ScanProgress } from "./api";
import { allowanceView, ranOut, ranOutNote, watchAllowance } from "./allowance";
import type { AllowanceState, AllowanceWatch } from "./allowance";
import { clock, duration, escapeHtml, num, when } from "./format";
import { renderMarkdown } from "./markdown";
import { wireCharts } from "./charts";
import { cleanRepoName, isRepoName, isUsername, scanInSteps } from "./scan";
import { earlierScans, missingNote, publishedList, setRobots, storedAddress, storedNote } from "./stored";
import { SECTIONS, gapCount, kindOf, renderRepoHistory, renderSection, sectionByKey } from "./views";
import type { Layout } from "./views";
import type { Changes, Meta, QuotaBucket, RepoHistory, Report, StoredScan } from "./types";

interface State {
  meta: Meta;
  report: Report | null;
  /** The repository history on screen, when that is what is on screen. */
  history: RepoHistory | null;
  section: string;
  target: string;
  /** What was typed into the repository form, kept so a failure does not lose it. */
  repo: string;
  repoAuthor: string;
  error: string | null;
  /** Which of the two forms the error came from, so the cover names it right. */
  errorFrom: "scan" | "repo";
  quota: QuotaBucket[];
  /**
   * What changed since the scan before the one on screen. Null until it is
   * known, and when there is nothing to compare with: a hosted scan, a scan
   * that was not stored, or the first scan of an account.
   */
  changes: Changes | null;
  /**
   * The scan on screen when it came from this deployment's store rather than
   * from a scan run here. It carries the date, which is the whole difference.
   */
  stored: StoredScan | null;
  /** The account asked for at /{login} that this deployment holds nothing for. */
  missing: string;
  /**
   * True when the report on screen was scanned in this browser, just now,
   * with no token of the visitor's own. That scan spent the deployment's
   * allowance, which is the one this page is told about, so only then can the
   * report's header say whose allowance ran out and when it comes back. A
   * report that was kept, or opened again later, leaves it false.
   */
  ranHere: boolean;
}

const state: State = {
  meta: { mode: "local", collectors: [] },
  report: null,
  history: null,
  section: "summary",
  target: "",
  repo: "",
  repoAuthor: "",
  error: null,
  errorFrom: "scan",
  quota: [],
  changes: null,
  stored: null,
  missing: "",
  ranHere: false,
};

/** The key of the pane that shows what changed. It is not a report section. */
const CHANGES = "changes";

const root = document.getElementById("app") as HTMLElement;
const narrow = window.matchMedia("(max-width: 47.99rem)");
const layout = (): Layout => (narrow.matches ? "entries" : "table");

let cancelScan: (() => void) | null = null;
let ticker: number | undefined;

/**
 * What the deployment has left of its own allowance, read again while it is
 * on screen. Null on a local server, which has no allowance of its own to
 * share out, and until the first answer of the meta route is in.
 */
let watch: AllowanceWatch | null = null;

const byId = <T extends HTMLElement>(id: string): T | null =>
  document.getElementById(id) as T | null;

function hosted(): boolean {
  return state.meta.mode === "hosted";
}

/**
 * Every hosted page offers the token field, also one whose deployment has a
 * token of its own. That token's allowance is still one bucket for everybody,
 * and the server tells a visitor who has used their share of it to scan with
 * their own. Without the field that advice led nowhere.
 */
function asksForToken(): boolean {
  return hosted();
}

function modeLine(): string {
  return hosted() ? "Hosted scan, bounded" : "Local scan, full depth";
}

/**
 * On the report, a phone gets New scan in this bar. Three buttons do not fit
 * one row at that width, and the stray third button used to wrap onto a line
 * of its own.
 */
function topBar(onReport: boolean): string {
  const mark = `<span class="font-semibold tracking-tight">gosint</span>`;
  if (!onReport) {
    return `<div class="flex min-h-9 items-center justify-between gap-4 text-sm">
      ${mark}<span class="text-ink-soft">${modeLine()}</span>
    </div>`;
  }
  return `<div class="flex min-h-9 items-center justify-between gap-4 text-sm">
    <button id="home" type="button" class="-my-2 py-2">${mark}</button>
    <span class="hidden text-ink-soft sm:inline">${modeLine()}</span>
    <button id="restart-top" type="button" class="btn sm:hidden">New scan</button>
  </div>`;
}

/* ---------------------------------------------------------------- cover --- */

function mountCover(): void {
  window.clearInterval(ticker);
  document.title = state.missing ? `${state.missing} | gosint` : "gosint";
  // The cover is never a published page, whatever the reader came from.
  setRobots(false);
  const saved = loadToken();

  // On a hosted page the token is the ordinary way in and not an extra: the
  // deployment's own allowance was measured at about two scans an hour for
  // everybody together. So the field sits inside the form, ahead of the
  // button, and what the deployment has left is said right above it, where a
  // visitor reads it before they start and not after.
  const tokenBlock = asksForToken()
    ? `<div class="mt-4 grid max-w-[36rem] gap-2.5">
        <div id="allowance" class="mb-1.5" hidden></div>
        <label for="pat" class="text-sm font-medium">GitHub token
          <span class="font-normal text-ink-soft">so a scan spends your own allowance and not this deployment's</span></label>
        <input id="pat" type="password" autocomplete="off" autocapitalize="off" spellcheck="false"
          aria-describedby="allowance token-help"
          class="field data w-full" placeholder="Paste a token for a full scan" value="${escapeHtml(saved.token)}">
        <label class="flex items-center gap-2.5 py-1 text-sm text-ink-soft">
          <input id="remember" type="checkbox" class="size-4 accent-signal"${saved.remembered ? " checked" : ""}>
          Keep it on this device
        </label>
      </div>`
    : "";

  // What happens without a token, said after the button and not in place of
  // it: that way in is still there, and it works while scans are left.
  const tokenHelp = asksForToken()
    ? `<p id="token-help" class="mt-6 max-w-[36rem] text-sm leading-relaxed text-ink-soft">
        ${
          state.meta.server_token
            ? "Without a token of your own a scan runs on this deployment's, whose allowance everybody using this page shares."
            : "Without a token a scan still runs while this deployment has scans left, on what GitHub allows anyone: 60 requests an hour for everybody here together, and no contribution history."
        }
        <a class="link" target="_blank" rel="noreferrer noopener"
          href="https://github.com/settings/tokens/new?description=gosint">Create a token with no scopes ticked</a>
        to scan on your own allowance. It travels with each request and is never stored on the server.
      </p>`
    : "";

  const depthBlock = hosted()
    ? ""
    : `<label class="mt-6 flex items-center gap-2.5 text-[0.9375rem]">
        <input id="deep" type="checkbox" checked class="size-4 accent-signal">
        Walk commit and pull request history, which takes a few minutes
      </label>`;

  // A second question this tool answers, and a different one: not what an
  // account has left in public, but what one repository's commits say.
  const repoBlock = state.meta.repo_history
    ? `<section class="mt-12 max-w-[36rem] border-t border-rule-soft pt-8" aria-labelledby="repo-title">
        <h2 id="repo-title" class="text-sm font-medium">Or read one repository's commit history</h2>
        <p class="mt-1.5 text-sm leading-relaxed text-ink-soft">
          Every commit one account made in one repository, with the names and addresses it committed
          under over the years. Name no account and it is who commits there and how much, counted by
          account, with nobody's address.
        </p>
        <form id="repo-form" class="mt-4 grid gap-3" novalidate>
          <div class="grid gap-1.5">
            <label for="repo" class="text-sm font-medium">Repository</label>
            <input id="repo" name="repo" type="text" inputmode="text" enterkeyhint="go"
              autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false" maxlength="140"
              class="field data w-full" placeholder="owner/name" value="${escapeHtml(state.repo)}">
          </div>
          <div class="grid gap-1.5">
            <label for="repo-author" class="text-sm font-medium">Account <span class="font-normal text-ink-soft">optional</span></label>
            <input id="repo-author" name="author" type="text" inputmode="text" enterkeyhint="go"
              autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false" maxlength="39"
              class="field data w-full" placeholder="username" value="${escapeHtml(state.repoAuthor)}">
          </div>
          <p id="repo-help" class="min-h-5 text-sm text-alert" role="alert"></p>
          <button type="submit" class="btn justify-self-start px-5">Read history</button>
        </form>
      </section>`
    : "";

  root.innerHTML = `<div class="flex min-h-dvh flex-col">
    <header class="gutter pt-4">${topBar(false)}</header>
    <main class="gutter lift mx-auto flex w-full max-w-[74rem] flex-1 flex-col pb-20 pt-12 sm:justify-center sm:pt-10">
      <p class="max-w-[44ch] text-[0.9375rem] leading-relaxed text-ink-soft sm:text-base">
        Name a GitHub account and read what it has left in public: its repositories, the
        organizations it quietly works inside, the advisories that credit it, the addresses in its
        commits, and the people it actually builds with.
      </p>

      <form id="cover-form" class="mt-8 sm:mt-10" novalidate>
        <label for="target" class="sr-only">GitHub username</label>
        <div class="flex items-baseline gap-1.5 border-b border-rule pb-2 focus-within:border-signal sm:gap-2.5">
          <span aria-hidden="true" class="font-mono text-4xl leading-none text-ink-faint sm:text-6xl">@</span>
          <input id="target" name="target" type="text" inputmode="text" enterkeyhint="go"
            autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false" maxlength="39"
            aria-describedby="target-help"
            class="w-full min-w-0 border-0 bg-transparent p-0 text-5xl font-semibold leading-none tracking-[-0.035em] outline-none placeholder:font-medium placeholder:text-ink-faint sm:text-7xl"
            placeholder="username" value="${escapeHtml(state.target || state.missing || state.meta.target || "")}">
        </div>
        <p id="target-help" class="mt-2.5 min-h-5 text-sm text-alert" role="alert"></p>

        ${tokenBlock}
        <button id="start" type="submit" class="btn btn-primary ${asksForToken() ? "mt-6" : "mt-3"} px-5 text-[0.9375rem]">Start scan</button>
        ${depthBlock}
        ${tokenHelp}
      </form>

      ${
        state.error
          ? `<div class="mark mark-blocked mt-9 max-w-[60ch] py-0.5" role="alert">
               <p class="text-[0.9375rem] font-medium">${state.errorFrom === "repo" ? "The read stopped" : "The scan stopped"}</p>
               <p class="mt-1 text-[0.9375rem] leading-relaxed text-ink-soft">${escapeHtml(state.error)}</p>
             </div>`
          : ""
      }
      ${state.missing ? missingNote(state.missing) : ""}
      ${repoBlock}
      <section id="stored" class="mt-12 max-w-[36rem]" aria-labelledby="stored-title" hidden></section>
      <section id="published" class="mt-12 max-w-[36rem] border-t border-rule-soft pt-8" aria-labelledby="published-title" hidden></section>
    </main>
  </div>`;

  const form = byId<HTMLFormElement>("cover-form");
  form?.addEventListener("submit", (event) => {
    event.preventDefault();
    void startScan();
  });
  const input = byId<HTMLInputElement>("target");
  input?.addEventListener("input", () => {
    const help = byId("target-help");
    if (help) help.textContent = "";
  });
  byId<HTMLFormElement>("repo-form")?.addEventListener("submit", (event) => {
    event.preventDefault();
    void startRepoHistory();
  });
  for (const id of ["repo", "repo-author"]) {
    byId<HTMLInputElement>(id)?.addEventListener("input", () => {
      const help = byId("repo-help");
      if (help) help.textContent = "";
    });
  }
  const pat = byId<HTMLInputElement>("pat");
  // Typing a token, or taking it out again, changes whose allowance a scan
  // would spend, so the line above the field follows every keystroke.
  pat?.addEventListener("input", () => drawAllowance());
  byId("allowance")?.addEventListener("click", (event) => {
    // The line's own words point at the field. Pressed, they take the
    // keyboard there.
    if ((event.target as Element | null)?.closest("[data-token-field]")) pat?.focus();
  });
  // Started before the line is drawn. Coming back to the cover from a report
  // read for ten minutes, the number in hand is ten minutes old, and the
  // watch holds it back for the moment a new reading takes.
  watch?.start();
  const allowance = drawAllowance();

  // Typing a name is the whole point of this screen, so the field takes focus
  // on a device with a keyboard. On a phone that would throw the keyboard up
  // over the page before the visitor has read anything. With a name already
  // there and the deployment out of scans, the next thing to type is a token.
  if (!window.matchMedia("(pointer: coarse)").matches) {
    (allowance === "out" && input?.value ? pat : input)?.focus();
  }
  void showStored();
  void showPublished();
}

/* ------------------------------------------------------------ allowance --- */

/** What `write` last put into an element, so the same words are not written twice. */
const written = new WeakMap<HTMLElement, string>();

/**
 * Sets an element's markup, unless it already holds exactly this.
 *
 * The lines about the allowance are drawn again every minute, mostly with the
 * words they already had. Writing those again would drop a selection the
 * reader is making, and take the keyboard off a button inside them, for
 * nothing.
 */
function write(box: HTMLElement, html: string): void {
  if (written.get(box) === html) return;
  written.set(box, html);
  const held = box.contains(document.activeElement);
  box.innerHTML = html;
  box.hidden = html === "";
  // The button the keyboard was on has been replaced by one that says the
  // same. Focus goes to that one, not back to the top of the page.
  if (held) box.querySelector<HTMLElement>("button")?.focus();
}

/**
 * Draws what the deployment has left, right above the token field it points
 * at, and returns which of its states the cover is in.
 *
 * Called when the cover is mounted, on every keystroke in the token field,
 * and by the watch after each reading.
 */
function drawAllowance(): AllowanceState {
  const box = byId("allowance");
  if (!box) return "unknown";
  const pat = byId<HTMLInputElement>("pat");
  const view = allowanceView(watch?.current() ?? null, { token: !!pat?.value.trim(), now: Date.now() });
  write(box, view.html);
  // Out of scans and no token typed: the field is the one way in that works,
  // so it is what the eye is led to, and the button steps back. It stays a
  // button. The number can be a minute old, and the server has the last word.
  const wanted = view.state === "out";
  pat?.classList.toggle("field-wanted", wanted);
  byId("start")?.classList.toggle("btn-primary", !wanted);
  return view.state;
}

/**
 * Draws the sentence a report's header gets when its scan ran out of
 * allowance. The watch draws it again, because for a scan that just ran out
 * here it names the time the allowance comes back, and that counts down.
 */
function drawRanOut(): void {
  const box = byId("ran-out");
  if (!box || !state.report) return;
  // Hidden rather than empty, so the header's spacing does not move for a
  // scan that finished whole.
  box.hidden = ranOut(state.report) === null;
  write(
    box,
    ranOutNote(state.report, { allowance: watch?.current() ?? null, here: state.ranHere, now: Date.now() }),
  );
}

/**
 * A scan or a read has just ended, whichever way it went. It may have spent
 * from the deployment's allowance, so the number from before it is not the
 * number now, and it is read again before the next screen is drawn.
 */
function allowanceMoved(): void {
  watch?.readNow();
}

/**
 * Lists the accounts this deployment publishes, under the scans kept in this
 * browser and clearly apart from them. One is a page anyone can open at its
 * own address; the other is something only this machine has.
 */
async function showPublished(): Promise<void> {
  const profiles = await fetchPublished();
  // The cover may have been replaced while the list was on its way.
  const box = byId("published");
  if (!box || profiles.length === 0) return;
  box.innerHTML = publishedList(profiles);
  box.hidden = box.innerHTML === "";
}

/** How many stored scans the cover lists before pointing at the command line. */
const STORED_SHOWN = 8;

/**
 * Lists the scans kept on this machine under the username field, so an
 * earlier scan can be opened without running it again. A hosted server keeps
 * nothing, and the block stays hidden when there is nothing to list.
 */
async function showStored(): Promise<void> {
  if (hosted()) return;
  // Account scans only. A repository history is kept in the same run history
  // and is a different kind of report, which this list does not open.
  const runs = (await fetchRuns()).filter((r) => r.complete && (r.kind ?? "scan") === "scan");
  // The cover may have been replaced while the list was on its way.
  const box = byId("stored");
  if (!box || runs.length === 0) return;

  const shown = runs.slice(0, STORED_SHOWN);
  box.innerHTML = `<h2 id="stored-title" class="text-sm font-medium">Stored scans</h2>
    <ul class="mt-2 border-t border-rule-soft">${shown
      .map(
        (r) => `<li class="border-b border-rule-soft">
          <button type="button" class="stored-run" data-run="${r.id}">
            <span class="data min-w-0 truncate"><span aria-hidden="true" class="text-ink-faint">@</span>${escapeHtml(r.target)}</span>
            <span class="shrink-0 text-ink-soft">${escapeHtml(when(r.started_at))}</span>
          </button>
        </li>`,
      )
      .join("")}</ul>
    ${
      runs.length > shown.length
        ? `<p class="mt-2 text-xs leading-relaxed text-ink-soft">${num(runs.length - shown.length)} older ${
            runs.length - shown.length === 1 ? "scan is" : "scans are"
          } also stored. <code class="data">gosint runs</code> lists them all.</p>`
        : ""
    }
    <p id="stored-error" class="mt-2 hidden text-sm text-alert" role="alert"></p>`;
  box.hidden = false;

  for (const button of box.querySelectorAll<HTMLButtonElement>("[data-run]")) {
    button.addEventListener("click", () => void openStored(Number(button.dataset["run"]), button));
  }
}

async function openStored(id: number, button: HTMLButtonElement): Promise<void> {
  button.disabled = true;
  try {
    const report = await fetchRun(id);
    state.report = report;
    state.target = report.target;
    state.error = null;
    history.replaceState(null, "", "/");
    mountDossier(report);
  drawRanOut();
  allowanceMoved();
  } catch (error) {
    button.disabled = false;
    const errorEl = byId("stored-error");
    if (errorEl) {
      errorEl.textContent = `Could not open that scan: ${error instanceof Error ? error.message : String(error)}.`;
      errorEl.classList.remove("hidden");
    }
  }
}

/* ------------------------------------------------------------- scanning --- */

/**
 * The screen a read runs on. The heading is HTML the caller has escaped: a
 * scan is headed by an account, a repository history by a repository, and the
 * two are not written the same way. A read with no steps to report sweeps the
 * bar instead of filling it.
 */
/** An account, written the way this page writes one. */
function accountHeading(target: string): string {
  return `<span aria-hidden="true" class="font-mono font-normal text-ink-faint">@</span>${escapeHtml(target)}`;
}

function mountScanning(opts: { heading: string; note: string; sweep: boolean }): void {
  const { heading, note, sweep } = opts;
  root.innerHTML = `<div class="flex min-h-dvh flex-col">
    <header class="gutter pt-4">${topBar(false)}</header>
    <main class="gutter mx-auto w-full max-w-[74rem] flex-1 pb-16 pt-10">
      <h1 class="text-4xl font-semibold leading-none tracking-[-0.03em] [overflow-wrap:anywhere] sm:text-5xl">
        ${heading}
      </h1>
      <div class="mt-7 h-0.5 w-full overflow-hidden bg-rule-soft" role="progressbar" aria-label="Progress"
        aria-valuemin="0" aria-valuemax="100" id="bar-track">
        <div id="bar" class="h-full bg-signal ${sweep ? "sweep w-1/4" : "transition-[width] duration-300"}"${sweep ? "" : ' style="width:0%"'}></div>
      </div>
      <p id="scan-status" class="mt-4 max-w-[60ch] text-[0.9375rem] leading-relaxed text-ink-soft" aria-live="polite">${escapeHtml(note)}</p>
      <ol id="scan-log" class="mt-5 space-y-1.5 text-sm"></ol>
      <button id="cancel" type="button" class="btn mt-8">Cancel scan</button>
    </main>
  </div>`;
  byId("cancel")?.addEventListener("click", () => cancelScan?.());
}

/**
 * Collectors are named for the code. The log is read by people, so each line
 * is labelled with the same words the report's own sections use.
 */
const STEP_LABELS: Record<string, string> = {
  profile: "Profile",
  orgs: "Organizations",
  repos: "Repositories",
  contribs: "Contributions",
  releases: "Releases",
  commits: "Commits",
  prs: "Pull requests",
  advisories: "Advisories",
  emails: "Email addresses",
  stars: "Starred",
  activity: "Recent activity",
  mentions: "Named by others",
  discussions: "Discussions",
  issues: "Issues",
  removed: "Removed commits",
  unlinked: "Unlinked authors",
  access: "Access",
  footprint: "Deployments",
  circle: "Circle",
  code: "Named in code",
  declared: "Declared links",
  elsewhere: "Elsewhere",
  packages: "Packages",
  web: "On the web",
  relations: "Relationships",
  runner: "Scan",
  scan: "Scan",
};

function logProgress(event: ScanProgress): void {
  const log = byId("scan-log");
  if (log) {
    const item = document.createElement("li");
    item.className = `flex gap-4${event.error ? " text-alert" : ""}`;
    const label = STEP_LABELS[event.collector] ?? event.collector;
    item.innerHTML = `<span class="w-32 shrink-0 text-ink-soft">${escapeHtml(label)}</span>
      <span class="min-w-0 [overflow-wrap:anywhere]">${escapeHtml(event.message)}</span>`;
    log.append(item);
    while (log.children.length > 12) log.firstElementChild?.remove();
  }
  if (event.total > 0) {
    const pct = Math.round((event.done / event.total) * 100);
    const barEl = byId("bar");
    if (barEl) barEl.style.width = `${pct}%`;
    byId("bar-track")?.setAttribute("aria-valuenow", String(pct));
  }
}

/* -------------------------------------------------------------- dossier --- */

function legend(): string {
  const item = (mark: string, label: string) =>
    `<li class="mark ${mark} flex min-h-5 items-center">${label}</li>`;
  return `<ul class="space-y-1 text-xs leading-snug text-ink-soft">
    ${item("mark-verified", "Stated by GitHub")}
    ${item("mark-inferred", "Inferred by this tool")}
    ${item("mark-blocked", "Could not be read")}
  </ul>`;
}

function navItems(report: Report): string {
  const item = (key: string, title: string, n: number, empty: boolean) =>
    `<li><button type="button" class="nav-item" data-section="${key}" data-empty="${empty}"
      aria-current="${key === state.section}">
      <span>${escapeHtml(title)}</span>
      ${n ? `<span class="data text-ink-soft">${num(n)}</span>` : ""}
    </button></li>`;

  return SECTIONS.map((s) => {
    const n = s.count(report);
    const row = item(s.key, s.title, n, s.key !== "summary" && n === 0);
    // What changed sits right under the summary: for an account scanned
    // before, it is the first thing worth reading.
    return s.key === "summary" && hasChanges() ? row + item(CHANGES, "Changes", changedParts(), false) : row;
  }).join("");
}

/** True when the scan on screen has an earlier scan to be compared with. */
function hasChanges(): boolean {
  return !!state.changes?.previous && !!state.changes.markdown;
}

/** How many parts of the report came out different from the scan before. */
function changedParts(): number {
  return (state.changes?.diff?.sections ?? []).filter((s) => s.status === "changed").length;
}

/** The index is drawn twice, in the sidebar and in the bar a phone gets. */
function drawNav(report: Report): void {
  for (const list of document.querySelectorAll<HTMLElement>("[data-nav]")) {
    list.innerHTML = navItems(report);
  }
  for (const button of document.querySelectorAll<HTMLButtonElement>("[data-section]")) {
    button.addEventListener("click", () =>
      showSection(button.dataset["section"] ?? "summary", narrow.matches),
    );
  }
}

/**
 * Asks what changed since the scan before this one, and adds the pane for it
 * once the answer is in. The report is shown first and this arrives after:
 * the comparison reads two stored reports and must not hold the page up.
 */
async function loadChanges(report: Report): Promise<void> {
  state.changes = null;
  if (hosted() || !report.run_id) return;
  const changes = await fetchChanges(report.run_id);
  // The reader may have moved to another scan while this was on its way.
  if (state.report !== report || !byId("pane")) return;
  state.changes = changes;
  if (!hasChanges()) return;
  drawNav(report);
  if (window.location.hash.slice(1) === CHANGES) showSection(CHANGES, false);
}

/** The pane that shows what changed since the scan before. */
function changesPane(): string {
  const changes = state.changes;
  const previous = changes?.previous;
  if (!changes || !previous || !changes.markdown) return "";
  const n = changedParts();
  return `<header class="mb-5 max-w-[64ch]">
      <h2 id="pane-title" class="text-2xl font-semibold tracking-tight">Changes</h2>
      <p class="mt-2 text-[0.9375rem] leading-relaxed text-ink-soft">
        Compared with the scan of ${escapeHtml(when(previous.started_at))}.
        ${
          n
            ? `${num(n)} ${n === 1 ? "part" : "parts"} of the report came out different.`
            : "Nothing that could be compared came out different."
        }
        A difference between two scans is not always a change in the account, and what follows says where it may not be.
      </p>
    </header>
    <div class="changes max-w-[80ch]">${renderMarkdown(changes.markdown, { dropTitle: true })}</div>`;
}

function mountDossier(report: Report): void {
  window.clearInterval(ticker);
  document.title = `${report.target} | gosint`;
  // A stored page may be indexed only when somebody published it. Every other
  // report on this screen was run in this browser and is nobody's page.
  setRobots(!!state.stored?.published);
  const gaps = gapCount(report);
  const took = duration(report.started_at, report.finished_at);
  const name = report.profile?.name;

  // Only the three API allowances a scan actually spends.
  const quota = state.quota.filter((q) => ["core", "graphql", "search"].includes(q.bucket) && q.limit > 0);
  const quotaBlock =
    !hosted() && quota.length
      ? `<div class="mt-7 border-t border-rule-soft pt-4">
           <p class="mb-2 text-xs text-ink-soft">Requests left this window</p>
           <dl class="grid grid-cols-[1fr_auto] gap-y-0.5 text-xs">
             ${quota
               .map(
                 (q) =>
                   `<dt class="text-ink-soft">${escapeHtml(q.bucket)}</dt><dd class="data text-right">${num(q.remaining)}</dd>`,
               )
               .join("")}
           </dl>
         </div>`
      : "";

  root.innerHTML = `<div class="lift flex min-h-dvh flex-col">
    <header class="gutter border-b border-rule pb-5 pt-4">
      ${topBar(true)}
      <div class="mt-6 flex flex-wrap items-end justify-between gap-x-10 gap-y-5">
        <div class="min-w-0">
          <h1 class="text-3xl font-semibold leading-none tracking-[-0.03em] [overflow-wrap:anywhere] sm:text-4xl">
            <span aria-hidden="true" class="font-mono font-normal text-ink-faint">@</span>${escapeHtml(report.target)}
          </h1>
          <p class="mt-2.5 text-sm leading-relaxed text-ink-soft">
            ${name ? `${escapeHtml(name)}. ` : ""}Scanned${took ? ` in ${escapeHtml(took)}` : ""}${
              gaps
                ? `, with <button id="go-gaps" type="button" class="link">${num(gaps)} recorded ${gaps === 1 ? "gap" : "gaps"}</button>`
                : ", with no gaps"
            }.
          </p>
          ${state.stored ? storedNote(state.stored) : ""}
          <div id="ran-out" hidden></div>
          ${state.stored ? `<section id="earlier" class="mt-6 max-w-[36rem]" aria-labelledby="earlier-title" hidden></section>` : ""}
        </div>
        <div class="grid w-full grid-cols-2 gap-2 sm:flex sm:w-auto">
          <button id="dl-report" type="button" class="btn">Download report</button>
          <button id="dl-data" type="button" class="btn">Download data</button>
          <button id="restart" type="button" class="btn btn-primary hidden sm:inline-flex">New scan</button>
        </div>
      </div>
      <p id="dl-error" class="mt-3 hidden text-sm text-alert" role="alert"></p>
    </header>

    <details id="index" class="index gutter sticky top-0 z-20 border-b border-rule bg-paper lg:hidden">
      <summary>
        <span><span id="index-title"></span> <span id="index-count" class="data ml-1 font-normal text-ink-soft"></span></span>
        <svg class="chevron size-4 shrink-0" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.75" aria-hidden="true"><path d="M3.5 6l4.5 4.5L12.5 6"/></svg>
      </summary>
      <nav aria-label="Report sections">
        <ul data-nav class="-mx-3 grid grid-cols-2 gap-x-2 pb-2"></ul>
      </nav>
      <div class="border-t border-rule-soft py-4">${legend()}</div>
    </details>

    <div class="gutter mx-auto grid w-full max-w-[104rem] flex-1 gap-x-12 pb-16 pt-7 lg:grid-cols-[14.5rem_minmax(0,1fr)] lg:pt-9">
      <aside class="hidden lg:sticky lg:top-8 lg:block lg:max-h-[calc(100dvh-4rem)] lg:self-start lg:overflow-y-auto">
        <nav aria-label="Report sections"><ul data-nav class="-ml-0.5 space-y-px"></ul></nav>
        <div class="mt-7 border-t border-rule-soft pt-4">${legend()}</div>
        ${quotaBlock}
      </aside>
      <section id="pane" tabindex="-1" aria-labelledby="pane-title" class="min-w-0 scroll-mt-16 outline-none"></section>
    </div>
  </div>`;

  const paneEl = byId("pane");
  if (paneEl) wireCharts(paneEl);
  byId("home")?.addEventListener("click", newScan);
  byId("restart")?.addEventListener("click", newScan);
  byId("restart-top")?.addEventListener("click", newScan);
  byId("go-gaps")?.addEventListener("click", () => showSection("warnings", true));
  byId("dl-data")?.addEventListener("click", () => downloadJson(report));
  byId("dl-report")?.addEventListener("click", (event) =>
    void rendered(event.currentTarget as HTMLButtonElement, "md"),
  );
  drawNav(report);

  const fromHash = window.location.hash.slice(1);
  showSection(SECTIONS.some((s) => s.key === fromHash) ? fromHash : "summary", false);
  void loadChanges(report);
}

/** Swaps the pane only, so keyboard focus and scroll position survive. */
function showSection(key: string, moveFocus: boolean): void {
  const report = state.report;
  const pane = byId("pane");
  if (!report || !pane) return;
  // Asked for before the comparison has arrived, or when there is none.
  if (key === CHANGES && !hasChanges()) key = "summary";
  state.section = key;
  const comparing = key === CHANGES;
  const section = comparing ? { key: CHANGES, title: "Changes", count: changedParts } : sectionByKey(key);
  const rows = comparing ? 0 : section.count(report);
  const html = comparing ? changesPane() : renderSection(key, report, layout());
  // What the filter will actually hide. A section can be counted in one thing
  // and list another: the calendar is counted in days and lists a row per
  // year, and a box offering to filter a thousand rows of three would lie.
  const listed = (html.match(/ data-row[ =>]/g) ?? []).length;

  const tools =
    listed > 8 || section.csv
      ? `<div class="mb-4 flex flex-wrap items-center gap-x-4 gap-y-2">
           ${
             listed > 8
               ? `<input id="filter" type="search" class="field w-full text-sm sm:w-64" placeholder="Filter ${num(listed)} rows" aria-label="Filter rows in this section">`
               : ""
           }
           ${section.csv && rows > 0 ? `<button id="dl-table" type="button" class="btn">Download table</button>` : ""}
         </div>`
      : "";

  const split = html.indexOf("</header>");
  pane.innerHTML =
    split > 0 && tools
      ? `${html.slice(0, split + 9)}${tools}${html.slice(split + 9)}`
      : html;
  pane.insertAdjacentHTML(
    "beforeend",
    `<p id="no-match" class="mark mark-blocked mt-2 hidden py-0.5 text-[0.9375rem] text-ink-soft">No row in this section matches that filter.</p>`,
  );

  for (const button of document.querySelectorAll<HTMLButtonElement>("[data-section]")) {
    button.setAttribute("aria-current", String(button.dataset["section"] === key));
  }
  const title = byId("index-title");
  if (title) title.textContent = section.title;
  const countEl = byId("index-count");
  if (countEl) countEl.textContent = rows ? num(rows) : "";
  byId<HTMLDetailsElement>("index")?.removeAttribute("open");

  const filter = byId<HTMLInputElement>("filter");
  filter?.addEventListener("input", () => applyFilter(filter.value));
  byId("dl-table")?.addEventListener("click", (event) =>
    void rendered(event.currentTarget as HTMLButtonElement, "csv", section.csv),
  );

  // pushState, not replaceState: each section is a step the back button can
  // return to. Guarded so re-rendering the current section adds no entry.
  const address = key === "summary" ? window.location.pathname : `#${key}`;
  const current = window.location.hash ? window.location.hash : window.location.pathname;
  if (current !== address) history.pushState(null, "", address);
  if (moveFocus) {
    pane.focus({ preventScroll: true });
    pane.scrollIntoView({ block: "start" });
  }
}

function applyFilter(value: string): void {
  const query = value.trim().toLowerCase();
  let shown = 0;
  const rows = document.querySelectorAll<HTMLElement>("#pane [data-row]");
  for (const row of rows) {
    const hit = !query || (row.textContent ?? "").toLowerCase().includes(query);
    row.hidden = !hit;
    if (hit) shown++;
  }
  byId("no-match")?.classList.toggle("hidden", shown > 0 || rows.length === 0);
}

async function rendered(button: HTMLButtonElement, format: "md" | "csv", section?: string): Promise<void> {
  const report = state.report;
  const errorEl = byId("dl-error");
  if (!report) return;
  const label = button.textContent ?? "";
  button.disabled = true;
  button.textContent = "Preparing file";
  errorEl?.classList.add("hidden");
  try {
    await downloadRendered(report, format, section);
  } catch (error) {
    if (errorEl) {
      errorEl.textContent = `Could not build that file: ${error instanceof Error ? error.message : String(error)}. Download data still works, since it needs no server.`;
      errorEl.classList.remove("hidden");
    }
  } finally {
    button.disabled = false;
    button.textContent = label;
  }
}

function newScan(): void {
  state.error = null;
  state.target = "";
  state.history = null;
  state.stored = null;
  state.missing = "";
  state.report = null;
  // Back to the root, not to the address of the stored page the reader came
  // from: a new scan is not that page, and reloading there would show it again.
  history.replaceState(null, "", "/");
  mountCover();
}

/* ------------------------------------------------- one repository's past --- */

/**
 * Reads one repository's commit history and shows it.
 *
 * One request, with nothing to show until it returns: there are no collectors
 * to report in, only commits being paged through. So this screen is the clock
 * and the cancel button, and the answer is a page of its own.
 */
async function startRepoHistory(): Promise<void> {
  const repoInput = byId<HTMLInputElement>("repo");
  const authorInput = byId<HTMLInputElement>("repo-author");
  const help = byId("repo-help");
  const repo = cleanRepoName(repoInput?.value ?? "");
  const author = (authorInput?.value ?? "").trim().replace(/^@/, "");

  const complain = (message: string, field: HTMLInputElement | null) => {
    if (help) help.textContent = message;
    field?.focus();
  };
  if (!repo) return complain("Type the repository to read, as owner/name.", repoInput);
  if (!isRepoName(repo)) {
    return complain(
      "A repository is written owner/name, the way it appears in its address on GitHub.",
      repoInput,
    );
  }
  if (author && !isUsername(author)) {
    return complain(
      "A GitHub username has only letters, digits and single hyphens, and is at most 39 characters. Leave it empty to read every author.",
      authorInput,
    );
  }

  const token = byId<HTMLInputElement>("pat")?.value.trim() ?? "";
  const remember = byId<HTMLInputElement>("remember")?.checked ?? false;
  if (asksForToken()) storeToken(token, remember);

  state.repo = repo;
  state.repoAuthor = author;
  state.error = null;
  state.errorFrom = "repo";
  state.report = null;
  state.stored = null;
  state.missing = "";

  const started = Date.now();
  const line = (seconds: number) =>
    `Reading the commits of ${repo}${author ? ` by ${author}` : ""}, a hundred at a time. There is no progress to show until it returns. ${clock(seconds)} so far.`;
  mountScanning({ heading: escapeHtml(repo), note: line(0), sweep: true });
  ticker = window.setInterval(() => {
    const status = byId("scan-status");
    if (status) status.textContent = line(Math.round((Date.now() - started) / 1000));
  }, 1000);
  const abort = new AbortController();
  cancelScan = () => abort.abort();

  try {
    const read = await fetchRepoHistory(repo, author, token, abort.signal);
    state.history = read;
    history.replaceState(null, "", "/");
    mountHistory(read);
  } catch (error) {
    window.clearInterval(ticker);
    state.error =
      error instanceof ScanCancelled ? null : error instanceof Error ? error.message : String(error);
    mountCover();
  } finally {
    window.clearInterval(ticker);
    cancelScan = null;
  }
}

/** How many of a history's own remarks mean it may be missing something. */
function historyGaps(read: RepoHistory): number {
  return (read.warnings ?? []).filter((w) => kindOf(w) === "gap").length;
}

function mountHistory(read: RepoHistory): void {
  window.clearInterval(ticker);
  document.title = `${read.repo} | gosint`;
  // Read in this browser, at nobody's address: not a page to index.
  setRobots(false);
  const gaps = historyGaps(read);
  const took = duration(read.started_at, read.finished_at);

  root.innerHTML = `<div class="lift flex min-h-dvh flex-col">
    <header class="gutter border-b border-rule pb-5 pt-4">
      ${topBar(true)}
      <div class="mt-6 flex flex-wrap items-end justify-between gap-x-10 gap-y-5">
        <div class="min-w-0">
          <h1 class="text-3xl font-semibold leading-none tracking-[-0.03em] [overflow-wrap:anywhere] sm:text-4xl">${escapeHtml(read.repo)}</h1>
          <p class="mt-2.5 text-sm leading-relaxed text-ink-soft">
            ${num(read.commits_read)} ${read.commits_read === 1 ? "commit" : "commits"} read${took ? ` in ${escapeHtml(took)}` : ""}${
              gaps
                ? `, with ${num(gaps)} recorded ${gaps === 1 ? "gap" : "gaps"}`
                : ", with no gaps"
            }.
          </p>
        </div>
        <div class="grid w-full grid-cols-2 gap-2 sm:flex sm:w-auto">
          <button id="dl-history" type="button" class="btn">Download data</button>
          <button id="restart" type="button" class="btn btn-primary hidden sm:inline-flex">New scan</button>
        </div>
      </div>
    </header>

    <div class="gutter mx-auto w-full max-w-[104rem] flex-1 pb-16 pt-7 lg:pt-9">
      <section id="pane" tabindex="-1" aria-labelledby="pane-title" class="min-w-0 max-w-[90rem] outline-none">${renderRepoHistory(read, layout())}</section>
    </div>
  </div>`;

  byId("home")?.addEventListener("click", newScan);
  byId("restart")?.addEventListener("click", newScan);
  byId("restart-top")?.addEventListener("click", newScan);
  byId("dl-history")?.addEventListener("click", () => downloadHistoryJson(read));
}

/* ----------------------------------------------------------------- scan --- */

async function startScan(): Promise<void> {
  const input = byId<HTMLInputElement>("target");
  const help = byId("target-help");
  const target = (input?.value ?? "").trim().replace(/^@/, "");

  const complain = (message: string) => {
    if (help) help.textContent = message;
    input?.focus();
  };
  if (!target) return complain("Type the username of the account to scan.");
  if (!isUsername(target)) {
    return complain("A GitHub username has only letters, digits and single hyphens, and is at most 39 characters.");
  }

  const token = byId<HTMLInputElement>("pat")?.value.trim() ?? "";
  const remember = byId<HTMLInputElement>("remember")?.checked ?? false;
  const deep = byId<HTMLInputElement>("deep")?.checked ?? true;
  if (asksForToken()) storeToken(token, remember);

  state.target = target;
  state.error = null;
  state.errorFrom = "scan";
  state.history = null;
  // Whatever is about to be shown was run here and now, so it is not the
  // stored page the reader may have arrived on.
  state.stored = null;
  state.missing = "";

  try {
    let report: Report;
    if (hosted() && state.meta.steps) {
      state.ranHere = true;
      report = await runStepScan(target, token);
    } else if (hosted()) {
      const anonymous = !token && !state.meta.server_token;
      const started = Date.now();
      const line = (seconds: number) =>
        `${anonymous ? "Scanning without a token, on a reduced plan. " : ""}This is one request with no progress to show until it returns. ${clock(seconds)} so far${anonymous ? "." : "; a large account can take a few minutes."}`;
      mountScanning({ heading: accountHeading(target), note: line(0), sweep: true });
      ticker = window.setInterval(() => {
        const status = byId("scan-status");
        if (status) status.textContent = line(Math.round((Date.now() - started) / 1000));
      }, 1000);
      const abort = new AbortController();
      cancelScan = () => abort.abort();
      report = await scanHosted(target, token, abort.signal);
    } else {
      mountScanning({
        heading: accountHeading(target),
        note: "Collectors run in order. Each line below is one of them reporting in.",
        sweep: false,
      });
      const run = scanLocal(target, deep, {
        onProgress: logProgress,
        onQuota(buckets) {
          state.quota = buckets;
        },
      });
      cancelScan = run.abort;
      report = await run.done;
    }
    state.report = report;
    state.section = "summary";
    history.replaceState(null, "", "/");
    mountDossier(report);
  drawRanOut();
  } catch (error) {
    window.clearInterval(ticker);
    state.error =
      error instanceof ScanCancelled
        ? null
        : error instanceof Error
          ? error.message
          : String(error);
    mountCover();
  } finally {
    window.clearInterval(ticker);
    cancelScan = null;
  }
}

/**
 * Shows a hosted scan that runs one collector at a time.
 *
 * The loop itself is scanInSteps in scan.ts, which knows nothing of the page
 * so that it can be tested. What stays here is what the page adds to it: the
 * scan screen, the status line with its clock, and the cancel button.
 */
async function runStepScan(target: string, token: string): Promise<Report> {
  const names = state.meta.collectors;
  const anonymous = !token && !state.meta.server_token;
  const started = Date.now();
  let step = 0;
  const line = (at: number) =>
    `${anonymous ? "Scanning without a token, on a reduced plan. " : ""}Step ${Math.min(at + 1, names.length)} of ${names.length}. ${clock(Math.round((Date.now() - started) / 1000))} so far.`;
  // Called by the clock and again the moment a step returns, so the count
  // never lags a second behind the log line that just appeared.
  const refreshStatus = (at: number) => {
    const status = byId("scan-status");
    if (status) status.textContent = line(at);
  };

  mountScanning({ heading: accountHeading(target), note: line(0), sweep: false });
  ticker = window.setInterval(() => refreshStatus(step), 1000);

  const abort = new AbortController();
  cancelScan = () => abort.abort();

  return scanInSteps({
    target,
    token,
    collectors: names,
    anonymous,
    step: stepHosted,
    onProgress(event) {
      logProgress(event);
      // The count the clock reads. It is the number of steps over with, which
      // is also the place in the list of the step now running.
      step = event.done;
      // Redrawn at once, whether the step returned or failed: the log has
      // just gained a line for it, and a status that still names the step
      // before contradicts the log until the clock catches up.
      refreshStatus(step);
    },
    signal: abort.signal,
  });
}

/* ----------------------------------------------------------------- boot --- */

/**
 * Shows the scan this deployment kept for the account in the address.
 *
 * Nothing runs: the report comes from the store and is rendered by the same
 * code a live scan is, so there is one renderer and not two. An account
 * nothing is stored for gets the cover with an explanation, never an empty
 * report, which a reader would take for an account with nothing to find.
 */
async function openStoredPage(login: string, id: number): Promise<void> {
  try {
    const scan = await fetchStored(login, id);
    state.stored = scan;
    state.report = scan.report;
    state.target = scan.report.target || login;
    state.section = "summary";
    mountDossier(scan.report);
  drawRanOut();
    // After the page is up: the list decorates a page that already works,
    // so it must never hold it back or break it.
    void showEarlierScans(login, scan.id);
  } catch (error) {
    state.stored = null;
    if (error instanceof StoredMissing) {
      state.missing = login;
    } else {
      state.error = error instanceof Error ? error.message : String(error);
      state.errorFrom = "scan";
      state.target = login;
    }
    mountCover();
  }
}

/**
 * Lists the other scans of this account kept here, under the report.
 *
 * Without it a reader sees one photograph with no sign that others exist:
 * they are addressable, but only by a number nothing would tell them.
 */
async function showEarlierScans(login: string, current: number): Promise<void> {
  const scans = await fetchStoredScans(login);
  const box = byId("earlier");
  // The reader may have left for the cover while this was on its way.
  if (!box || !state.stored) return;
  box.innerHTML = earlierScans(login, current, scans);
  box.hidden = box.innerHTML === "";
}

async function boot(): Promise<void> {
  try {
    state.meta = await fetchMeta();
    // Built from the first answer, and reading again only while the page is
    // on screen: a tab left open for an hour would otherwise ask sixty
    // times for a number nobody is looking at.
    watch = watchAllowance({
      first: state.meta,
      read: fetchMeta,
      redraw: () => {
        drawAllowance();
        drawRanOut();
      },
      page: document,
    });
  } catch {
    state.meta = { mode: "local", collectors: [] };
  }
  // The address decides first. /{login} is a page of its own on a deployment
  // that keeps scans, and on one that does not it is the cover saying so.
  const address = storedAddress(window.location.pathname);
  if (address) {
    await openStoredPage(address.login, address.id);
    return;
  }
  if (!hosted()) {
    state.quota = await fetchQuota();
    const existing = await fetchExistingReport();
    if (existing) {
      state.report = existing;
      state.target = existing.target;
      mountDossier(existing);
      drawRanOut();
      return;
    }
  }
  mountCover();
}

narrow.addEventListener("change", () => {
  const pane = byId("pane");
  if (!pane) return;
  // The same records are set differently at phone width, so the pane on
  // screen is drawn again rather than left in the other shape.
  if (state.report) showSection(state.section, false);
  else if (state.history) pane.innerHTML = renderRepoHistory(state.history, layout());
});

// Sections live in the address, so the browser's back and forward buttons,
// and a link someone pasted, all land on the right one.
window.addEventListener("hashchange", () => {
  const key = window.location.hash.slice(1) || "summary";
  const known = SECTIONS.some((s) => s.key === key) || (key === CHANGES && hasChanges());
  if (state.report && byId("pane") && key !== state.section && known) showSection(key, false);
});

void boot();
