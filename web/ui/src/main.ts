import "./styles.css";
import {
  ScanCancelled,
  downloadJson,
  downloadRendered,
  fetchExistingReport,
  fetchMeta,
  fetchQuota,
  loadToken,
  scanHosted,
  scanLocal,
  storeToken,
} from "./api";
import type { ScanProgress } from "./api";
import { clock, duration, escapeHtml, num } from "./format";
import { SECTIONS, renderSection, sectionByKey } from "./views";
import type { Layout } from "./views";
import type { Meta, QuotaBucket, Report } from "./types";

interface State {
  meta: Meta;
  report: Report | null;
  section: string;
  target: string;
  error: string | null;
  quota: QuotaBucket[];
}

const state: State = {
  meta: { mode: "local", collectors: [] },
  report: null,
  section: "summary",
  target: "",
  error: null,
  quota: [],
};

const root = document.getElementById("app") as HTMLElement;
const narrow = window.matchMedia("(max-width: 47.99rem)");
const layout = (): Layout => (narrow.matches ? "entries" : "table");

let cancelScan: (() => void) | null = null;
let ticker: number | undefined;

const byId = <T extends HTMLElement>(id: string): T | null =>
  document.getElementById(id) as T | null;

function hosted(): boolean {
  return state.meta.mode === "hosted";
}

function asksForToken(): boolean {
  return hosted() && !state.meta.server_token;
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
  const mark = `<span class="font-semibold tracking-tight">git-o-sint</span>`;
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
  document.title = "git-o-sint";
  const saved = loadToken();

  const tokenBlock = asksForToken()
    ? `<div class="mt-9 grid max-w-[36rem] gap-2.5">
        <label for="pat" class="text-sm font-medium">GitHub token <span class="font-normal text-ink-soft">optional</span></label>
        <input id="pat" type="password" autocomplete="off" autocapitalize="off" spellcheck="false"
          class="field data w-full" placeholder="Paste a token for a full scan" value="${escapeHtml(saved.token)}">
        <label class="flex items-center gap-2.5 py-1 text-sm text-ink-soft">
          <input id="remember" type="checkbox" class="size-4 accent-signal"${saved.remembered ? " checked" : ""}>
          Keep it on this device
        </label>
        <p class="text-sm leading-relaxed text-ink-soft">
          Without one the scan still runs, on what GitHub allows anyone: 60 requests an hour and no
          contribution history. <a class="link" target="_blank" rel="noreferrer noopener"
          href="https://github.com/settings/tokens/new?description=git-o-sint">Create a token with no scopes ticked</a>
          to lift that. It travels with each request and is never stored on the server.
        </p>
      </div>`
    : "";

  const depthBlock = hosted()
    ? ""
    : `<label class="mt-6 flex items-center gap-2.5 text-[0.9375rem]">
        <input id="deep" type="checkbox" checked class="size-4 accent-signal">
        Walk commit and pull request history, which takes a few minutes
      </label>`;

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
            placeholder="username" value="${escapeHtml(state.target || state.meta.target || "")}">
        </div>
        <p id="target-help" class="mt-2.5 min-h-5 text-sm text-alert" role="alert"></p>

        <button type="submit" class="btn btn-primary mt-3 px-5 text-[0.9375rem]">Start scan</button>
        ${depthBlock}
        ${tokenBlock}
      </form>

      ${
        state.error
          ? `<div class="mark mark-blocked mt-9 max-w-[60ch] py-0.5" role="alert">
               <p class="text-[0.9375rem] font-medium">The scan stopped</p>
               <p class="mt-1 text-[0.9375rem] leading-relaxed text-ink-soft">${escapeHtml(state.error)}</p>
             </div>`
          : ""
      }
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
  // Typing a name is the whole point of this screen, so the field takes focus
  // on a device with a keyboard. On a phone that would throw the keyboard up
  // over the page before the visitor has read anything.
  if (!window.matchMedia("(pointer: coarse)").matches) input?.focus();
}

/* ------------------------------------------------------------- scanning --- */

function mountScanning(note: string): void {
  root.innerHTML = `<div class="flex min-h-dvh flex-col">
    <header class="gutter pt-4">${topBar(false)}</header>
    <main class="gutter mx-auto w-full max-w-[74rem] flex-1 pb-16 pt-10">
      <h1 class="text-4xl font-semibold leading-none tracking-[-0.03em] [overflow-wrap:anywhere] sm:text-5xl">
        <span aria-hidden="true" class="font-mono font-normal text-ink-faint">@</span>${escapeHtml(state.target)}
      </h1>
      <div class="mt-7 h-0.5 w-full overflow-hidden bg-rule-soft" role="progressbar" aria-label="Scan progress"
        aria-valuemin="0" aria-valuemax="100" id="bar-track">
        <div id="bar" class="h-full bg-signal ${hosted() ? "sweep w-1/4" : "transition-[width] duration-300"}"${hosted() ? "" : ' style="width:0%"'}></div>
      </div>
      <p id="scan-status" class="mt-4 max-w-[60ch] text-[0.9375rem] leading-relaxed text-ink-soft" aria-live="polite">${escapeHtml(note)}</p>
      <ol id="scan-log" class="mt-5 space-y-1.5 text-sm"></ol>
      <button id="cancel" type="button" class="btn mt-8">Cancel scan</button>
    </main>
  </div>`;
  byId("cancel")?.addEventListener("click", () => cancelScan?.());
}

function logProgress(event: ScanProgress): void {
  const log = byId("scan-log");
  if (log) {
    const item = document.createElement("li");
    item.className = `flex gap-4${event.error ? " text-alert" : ""}`;
    item.innerHTML = `<span class="data w-24 shrink-0 text-ink-soft">${escapeHtml(event.collector)}</span>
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
  return SECTIONS.map((s) => {
    const n = s.count(report);
    const empty = s.key !== "summary" && n === 0;
    return `<li><button type="button" class="nav-item" data-section="${s.key}" data-empty="${empty}"
      aria-current="${s.key === state.section}">
      <span>${escapeHtml(s.title)}</span>
      ${n ? `<span class="data text-ink-soft">${num(n)}</span>` : ""}
    </button></li>`;
  }).join("");
}

function mountDossier(report: Report): void {
  window.clearInterval(ticker);
  document.title = `${report.target} | git-o-sint`;
  const gapCount = report.warnings?.length ?? 0;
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
              gapCount
                ? `, with <button id="go-gaps" type="button" class="link">${num(gapCount)} recorded ${gapCount === 1 ? "gap" : "gaps"}</button>`
                : ", with no gaps"
            }.
          </p>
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
        <ul class="-mx-3 grid grid-cols-2 gap-x-2 pb-2">${navItems(report)}</ul>
      </nav>
      <div class="border-t border-rule-soft py-4">${legend()}</div>
    </details>

    <div class="gutter mx-auto grid w-full max-w-[104rem] flex-1 gap-x-12 pb-16 pt-7 lg:grid-cols-[14.5rem_minmax(0,1fr)] lg:pt-9">
      <aside class="hidden lg:sticky lg:top-8 lg:block lg:max-h-[calc(100dvh-4rem)] lg:self-start lg:overflow-y-auto">
        <nav aria-label="Report sections"><ul class="-ml-0.5 space-y-px">${navItems(report)}</ul></nav>
        <div class="mt-7 border-t border-rule-soft pt-4">${legend()}</div>
        ${quotaBlock}
      </aside>
      <section id="pane" tabindex="-1" aria-labelledby="pane-title" class="min-w-0 scroll-mt-16 outline-none"></section>
    </div>
  </div>`;

  byId("home")?.addEventListener("click", newScan);
  byId("restart")?.addEventListener("click", newScan);
  byId("restart-top")?.addEventListener("click", newScan);
  byId("go-gaps")?.addEventListener("click", () => showSection("warnings", true));
  byId("dl-data")?.addEventListener("click", () => downloadJson(report));
  byId("dl-report")?.addEventListener("click", (event) =>
    void rendered(event.currentTarget as HTMLButtonElement, "md"),
  );
  for (const button of document.querySelectorAll<HTMLButtonElement>("[data-section]")) {
    button.addEventListener("click", () =>
      showSection(button.dataset["section"] ?? "summary", narrow.matches),
    );
  }

  const fromHash = window.location.hash.slice(1);
  showSection(SECTIONS.some((s) => s.key === fromHash) ? fromHash : "summary", false);
}

/** Swaps the pane only, so keyboard focus and scroll position survive. */
function showSection(key: string, moveFocus: boolean): void {
  const report = state.report;
  const pane = byId("pane");
  if (!report || !pane) return;
  state.section = key;
  const section = sectionByKey(key);
  const rows = section.count(report);

  const tools =
    rows > 8 || section.csv
      ? `<div class="mb-4 flex flex-wrap items-center gap-x-4 gap-y-2">
           ${
             rows > 8
               ? `<input id="filter" type="search" class="field w-full text-sm sm:w-64" placeholder="Filter ${num(rows)} rows" aria-label="Filter rows in this section">`
               : ""
           }
           ${section.csv && rows > 0 ? `<button id="dl-table" type="button" class="btn">Download table</button>` : ""}
         </div>`
      : "";

  const html = renderSection(key, report, layout());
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
  history.replaceState(null, "", window.location.pathname);
  mountCover();
}

/* ----------------------------------------------------------------- scan --- */

const USERNAME = /^[A-Za-z0-9](?:[A-Za-z0-9]|-(?!-))*$/;

async function startScan(): Promise<void> {
  const input = byId<HTMLInputElement>("target");
  const help = byId("target-help");
  const target = (input?.value ?? "").trim().replace(/^@/, "");

  const complain = (message: string) => {
    if (help) help.textContent = message;
    input?.focus();
  };
  if (!target) return complain("Type the username of the account to scan.");
  if (target.length > 39 || !USERNAME.test(target) || target.endsWith("-")) {
    return complain("A GitHub username has only letters, digits and single hyphens, and is at most 39 characters.");
  }

  const token = byId<HTMLInputElement>("pat")?.value.trim() ?? "";
  const remember = byId<HTMLInputElement>("remember")?.checked ?? false;
  const deep = byId<HTMLInputElement>("deep")?.checked ?? true;
  if (asksForToken()) storeToken(token, remember);

  state.target = target;
  state.error = null;

  try {
    let report: Report;
    if (hosted()) {
      const anonymous = !token && !state.meta.server_token;
      const started = Date.now();
      const line = (seconds: number) =>
        `${anonymous ? "Scanning without a token, on a reduced plan. " : ""}This is one request with no progress to show until it returns. ${clock(seconds)} so far${anonymous ? "." : "; a large account can take a few minutes."}`;
      mountScanning(line(0));
      ticker = window.setInterval(() => {
        const status = byId("scan-status");
        if (status) status.textContent = line(Math.round((Date.now() - started) / 1000));
      }, 1000);
      const abort = new AbortController();
      cancelScan = () => abort.abort();
      report = await scanHosted(target, token, abort.signal);
    } else {
      mountScanning("Collectors run in order. Each line below is one of them reporting in.");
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
    history.replaceState(null, "", window.location.pathname);
    mountDossier(report);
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

/* ----------------------------------------------------------------- boot --- */

async function boot(): Promise<void> {
  try {
    state.meta = await fetchMeta();
  } catch {
    state.meta = { mode: "local", collectors: [] };
  }
  if (!hosted()) {
    state.quota = await fetchQuota();
    const existing = await fetchExistingReport();
    if (existing) {
      state.report = existing;
      state.target = existing.target;
      mountDossier(existing);
      return;
    }
  }
  mountCover();
}

narrow.addEventListener("change", () => {
  if (state.report && byId("pane")) showSection(state.section, false);
});

// Sections live in the address, so the browser's back and forward buttons,
// and a link someone pasted, all land on the right one.
window.addEventListener("hashchange", () => {
  const key = window.location.hash.slice(1) || "summary";
  if (state.report && byId("pane") && key !== state.section && SECTIONS.some((s) => s.key === key)) {
    showSection(key, false);
  }
});

void boot();
