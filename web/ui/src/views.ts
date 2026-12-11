import {
  confidenceOf,
  day,
  escapeHtml,
  num,
  repoPath,
  safeUrl,
  subject,
  uniq,
} from "./format";
import { languages, rhythm, starTimeline, yearly } from "./charts";
import type { Provenance, Relation, Report, Warning, WarningKind } from "./types";

/**
 * The same records are set two ways. On a wide screen they are a table. On a
 * narrow one a ten column table does not become readable by scrolling
 * sideways, so each record is re-set as an entry: its name first, then only
 * the facts that actually have a value.
 */
export type Layout = "table" | "entries";

export interface Section {
  key: string;
  title: string;
  count(report: Report): number;
  /** Name of the matching CSV table on the server, when this section has one. */
  csv?: string;
}

export const SECTIONS: Section[] = [
  { key: "summary", title: "Summary", count: () => 0 },
  { key: "advisories", title: "Advisories", count: (r) => r.advisories?.length ?? 0, csv: "advisories" },
  { key: "mentions", title: "Named by others", count: (r) => r.mentions?.length ?? 0, csv: "mentions" },
  { key: "relations", title: "Relationships", count: (r) => r.relations?.length ?? 0, csv: "relations" },
  { key: "orgs", title: "Organizations", count: (r) => r.orgs?.length ?? 0, csv: "orgs" },
  { key: "repos", title: "Repositories", count: (r) => r.repos?.length ?? 0, csv: "repos" },
  { key: "contributions", title: "Contributions", count: (r) => r.contributions?.length ?? 0, csv: "contribs" },
  { key: "commits", title: "Commits", count: (r) => r.commits?.length ?? 0, csv: "commits" },
  { key: "prs", title: "Pull requests", count: (r) => r.pull_requests?.length ?? 0, csv: "prs" },
  { key: "discussions", title: "Discussions", count: (r) => r.discussions?.length ?? 0, csv: "discussions" },
  { key: "releases", title: "Releases", count: (r) => r.releases?.length ?? 0, csv: "releases" },
  { key: "starred", title: "Starred", count: (r) => r.starred?.length ?? 0, csv: "starred" },
  { key: "activity", title: "Recent activity", count: (r) => r.recent_activity?.length ?? 0, csv: "activity" },
  { key: "emails", title: "Email addresses", count: (r) => r.emails?.length ?? 0, csv: "emails" },
  { key: "identities", title: "Other accounts", count: (r) => r.identities?.length ?? 0, csv: "identities" },
  { key: "keys", title: "Published keys", count: (r) => r.keys?.length ?? 0, csv: "keys" },
  { key: "warnings", title: "Gaps", count: gapCount, csv: "warnings" },
];

export function sectionByKey(key: string): Section {
  return SECTIONS.find((s) => s.key === key) ?? (SECTIONS[0] as Section);
}

/* ------------------------------------------------------------- ledger --- */

/**
 * How a column behaves once the table becomes a list of entries:
 * title is the entry's name, aside sits beside the name, fact is a labelled
 * value, plain is a value clear enough to stand without its label.
 */
type Role = "title" | "aside" | "fact" | "plain";

interface Column {
  label: string;
  role: Role;
  /** Label used in an entry. Defaults to the column label, lower cased. */
  short?: string;
  num?: boolean;
  width?: string;
  /** Supporting text, set in the secondary colour. */
  quiet?: boolean;
}

interface LedgerOptions {
  /** A reference list rather than records about the account. */
  quiet?: boolean;
}

interface Cell {
  html: string;
  /** Nothing worth showing: an empty string or a zero count. */
  blank: boolean;
}

interface Row {
  cells: Cell[];
  prov?: Provenance;
}

const text = (value: string | undefined): Cell => ({
  html: escapeHtml(value ?? ""),
  blank: !value,
});

const code = (value: string | undefined): Cell => ({
  html: value ? `<span class="data">${escapeHtml(value)}</span>` : "",
  blank: !value,
});

const count = (value: number | undefined): Cell => ({ html: num(value), blank: !value });

const raw = (html: string, blank = false): Cell => ({ html, blank });

/** A link, but only to an inert http or https address. Anything else is text. */
function link(href: string | undefined, label: string, extra = ""): string {
  const url = safeUrl(href);
  if (!url) return escapeHtml(label);
  return `<a class="link${extra ? ` ${extra}` : ""}" href="${escapeHtml(url)}" target="_blank" rel="noreferrer noopener">${escapeHtml(label)}</a>`;
}

function github(path: string, label: string, extra = ""): string {
  const clean = path
    .split("/")
    .map((part) => encodeURIComponent(part))
    .join("/");
  return link(`https://github.com/${clean}`, label, extra);
}

function markOf(prov: Provenance | undefined): string {
  if (!prov) return "";
  return confidenceOf(prov) === "inferred" ? "mark mark-inferred" : "mark mark-verified";
}

/** The mark is visual only, so the same fact is spoken for screen readers. */
function spoken(prov: Provenance | undefined): string {
  return prov && confidenceOf(prov) === "inferred"
    ? `<span class="sr-only">Inferred, not confirmed: </span>`
    : "";
}

function ledger(cols: Column[], rows: Row[], layout: Layout, options: LedgerOptions = {}): string {
  return layout === "entries" ? asEntries(cols, rows, options) : asTable(cols, rows);
}

function asTable(allCols: Column[], allRows: Row[]): string {
  // A column that is empty in every row is dropped rather than drawn as a
  // strip of blank cells, for example organization names when none were read.
  const keep = allCols.map((_, i) => i === 0 || allRows.some((r) => !(r.cells[i]?.blank ?? true)));
  const cols = allCols.filter((_, i) => keep[i]);
  const rows = allRows.map((r) => ({ ...r, cells: r.cells.filter((_, i) => keep[i]) }));

  const marked = rows.some((r) => r.prov);
  const head = cols
    .map(
      (c) =>
        `<th scope="col"${c.num ? ' class="num"' : ""}${c.width ? ` style="width:${c.width}"` : ""}>${escapeHtml(c.label)}</th>`,
    )
    .join("");
  const body = rows
    .map((row) => {
      const cells = row.cells
        .map((cell, i) => {
          const col = cols[i];
          const classes = [col?.num ? "num" : "", col?.quiet ? "quiet" : "", i === 0 ? markOf(row.prov) : ""]
            .filter(Boolean)
            .join(" ");
          const lead = i === 0 ? spoken(row.prov) : "";
          // A zero in a count column is left visually empty so the non zero
          // values stand out, and is still announced to a screen reader.
          const inner = cell.blank && col?.num ? `<span class="sr-only">0</span>` : cell.html;
          return `<td${classes ? ` class="${classes}"` : ""}>${lead}${inner}</td>`;
        })
        .join("");
      return `<tr data-row>${cells}</tr>`;
    })
    .join("");
  // A table with only a few columns is held to a readable width. Stretched
  // across a wide screen, its first and last columns end up so far apart
  // that the eye loses the row in between.
  const width = cols.length <= 4 ? " max-w-[62rem]" : "";
  return `<div class="overflow-x-auto${width}"><table class="ledger${marked ? "" : " ledger-plain"}"><thead><tr>${head}</tr></thead><tbody>${body}</tbody></table></div>`;
}

function asEntries(cols: Column[], rows: Row[], options: LedgerOptions): string {
  const titleAt = Math.max(0, cols.findIndex((c) => c.role === "title"));
  const asideAt = cols.findIndex((c) => c.role === "aside");

  const items = rows
    .map((row) => {
      const title = row.cells[titleAt]?.html ?? "";
      const asideCell = asideAt >= 0 ? row.cells[asideAt] : undefined;
      const asideCol = asideAt >= 0 ? cols[asideAt] : undefined;
      const aside =
        asideCell && asideCol && !asideCell.blank
          ? `<div class="entry-aside">${
              asideCol.short ? `<span class="k">${escapeHtml(asideCol.short)}</span>` : ""
            }${asideCell.html}</div>`
          : "";

      const facts = row.cells
        .map((cell, i) => {
          const col = cols[i];
          if (!col || i === titleAt || i === asideAt || cell.blank) return "";
          if (col.role === "plain") return `<li>${cell.html}</li>`;
          const label = col.short ?? col.label.toLowerCase();
          return `<li><span class="k">${escapeHtml(label)}</span>${cell.html}</li>`;
        })
        .join("");

      return `<li class="entry ${markOf(row.prov)}" data-row>
        <div class="entry-head"><div class="entry-title">${spoken(row.prov)}${title}</div>${aside}</div>
        ${facts ? `<ul class="entry-facts">${facts}</ul>` : ""}
      </li>`;
    })
    .join("");
  return `<ul class="entries${options.quiet ? " entries-quiet" : ""}">${items}</ul>`;
}

/* ---------------------------------------------------------- furniture --- */

/**
 * A section heading. The note is the one thing a reader needs before the
 * records; anything longer goes behind `more`, so a phone shows data on the
 * first screen instead of eight lines of method.
 */
function heading(title: string, note?: string, more?: { label: string; body: string }): string {
  return `<header class="mb-5 max-w-[64ch]">
    <h2 id="pane-title" class="text-2xl font-semibold tracking-tight">${escapeHtml(title)}</h2>
    ${note ? `<p class="mt-2 text-[0.9375rem] leading-relaxed text-ink-soft">${note}</p>` : ""}
    ${
      more
        ? `<details class="disclosure mt-2 text-[0.9375rem] leading-relaxed">
             <summary class="link">${escapeHtml(more.label)}</summary>
             <p class="mt-2 text-ink-soft">${more.body}</p>
           </details>`
        : ""
    }
  </header>`;
}

/** An empty section always says why it is empty and, where it can, what would fill it. */
function nothing(message: string): string {
  return `<p class="mark mark-blocked max-w-[60ch] py-0.5 text-[0.9375rem] leading-relaxed text-ink-soft">${message}</p>`;
}

function bar(percent: number, tone: "signal" | "ink"): string {
  const width = Math.max(3, Math.min(100, Math.round(percent)));
  const colour = tone === "signal" ? "bg-signal" : "bg-ink-soft";
  return `<span aria-hidden="true" class="meter"><span class="${colour}" style="width:${width}%"></span></span>`;
}

function severityHtml(severity: string | undefined): Cell {
  const value = severity ?? "";
  const level = value.toLowerCase();
  const tone =
    level === "critical" || level === "high"
      ? "text-alert font-medium"
      : level === "medium"
        ? "text-caution"
        : "";
  return raw(`<span class="${tone}">${escapeHtml(value)}</span>`, !value);
}

/**
 * The band comes from the server. The fallback mirrors its absolute
 * thresholds for reports saved before the field existed.
 */
function strengthOf(r: Relation): string {
  if (r.strength) return r.strength;
  if (r.score >= 40) return "strong";
  if (r.score >= 20) return "moderate";
  if (r.score >= 10) return "weak";
  return "peripheral";
}

function signalCounts(r: Relation): Record<string, number> {
  const out: Record<string, number> = {};
  for (const s of r.signals ?? []) out[s.kind] = s.count;
  return out;
}

/**
 * The kind of a remark. One with no kind, or with a kind this page does not
 * know, is read as a gap: mistaking a note for a gap only makes a reader more
 * careful, and the other mistake has them trust an empty section.
 */
export function kindOf(w: Warning): WarningKind {
  return w.kind === "note" || w.kind === "withheld" ? w.kind : "gap";
}

/** How many remarks mean a section may be missing data. */
export function gapCount(r: Report): number {
  return (r.warnings ?? []).filter((w) => kindOf(w) === "gap").length;
}

function sentence(value: string): string {
  return value ? value.charAt(0).toUpperCase() + value.slice(1) : value;
}

/* ------------------------------------------------------------ sections --- */

export function renderSection(key: string, report: Report, layout: Layout): string {
  switch (key) {
    case "advisories":
      return advisories(report, layout);
    case "relations":
      return relations(report, layout);
    case "orgs":
      return orgs(report, layout);
    case "repos":
      return repos(report, layout);
    case "contributions":
      return contributions(report, layout);
    case "commits":
      return commits(report, layout);
    case "prs":
      return pullRequests(report, layout);
    case "mentions":
      return mentions(report, layout);
    case "discussions":
      return discussions(report, layout);
    case "releases":
      return releases(report, layout);
    case "starred":
      return starred(report, layout);
    case "activity":
      return activity(report, layout);
    case "emails":
      return emails(report, layout);
    case "identities":
      return identities(report, layout);
    case "keys":
      return keys(report, layout);
    case "warnings":
      return gaps(report);
    default:
      return summary(report, layout);
  }
}

function summary(r: Report, layout: Layout): string {
  const p = r.profile;
  const facts: Array<[string, string]> = [];
  if (p) {
    const add = (label: string, html: string) => {
      if (html) facts.push([label, html]);
    };
    add("Name", escapeHtml(p.name ?? ""));
    add("Account number", code(String(p.id)).html);
    add("Company", escapeHtml(p.company ?? ""));
    add("Based in", escapeHtml(p.location ?? ""));
    add("Joined", code(day(p.created_at)).html);
    add("Website", p.blog ? link(p.blog, p.blog) : "");
    add("Public email", p.email ? code(p.email).html : "");
    add(
      "Elsewhere",
      (r.social ?? []).map((s) => link(s.url, s.provider)).join(", "),
    );
  }

  const statRows: Row[] = (r.stats ?? []).map((s) => ({
    cells: [
      // A counter may carry a word as well as a number: "Top language Python".
      s.text
        ? raw(`${escapeHtml(sentence(s.label))} <span class="font-medium">${escapeHtml(s.text)}</span>`)
        : text(sentence(s.label)),
      count(s.value),
      text(sentence(s.note ?? "")),
    ],
  }));
  // A zero is a finding here, so counts are never treated as blank.
  for (const row of statRows) {
    const value = row.cells[1];
    if (value) value.blank = false;
  }

  return `<h2 id="pane-title" class="sr-only">Summary</h2>
    ${p?.bio ? `<p class="mb-7 max-w-[56ch] text-lg leading-relaxed">${escapeHtml(p.bio)}</p>` : ""}
    ${
      facts.length
        ? `<dl class="mb-10 grid max-w-[64ch] grid-cols-[minmax(6.5rem,auto)_minmax(0,1fr)] gap-x-6 text-[0.9375rem]">
            ${facts
              .map(
                ([k, v]) =>
                  `<dt class="border-t border-rule-soft py-2 text-ink-soft">${escapeHtml(k)}</dt>
                   <dd class="border-t border-rule-soft py-2 [overflow-wrap:anywhere]">${v}</dd>`,
              )
              .join("")}
          </dl>`
        : ""
    }
    ${rhythm(r)}
    ${
      statRows.length
        ? `<div class="max-w-[60rem]"><h3 class="mb-3 text-base font-semibold">What the scan counted</h3>${ledger(
            [
              { label: "Measure", role: "title" },
              { label: "Count", role: "aside", num: true, width: "7rem" },
              { label: "What it means", role: "plain", quiet: true },
            ],
            statRows,
            layout,
            { quiet: true },
          )}</div>`
        : nothing("The scan produced no counts. Open Gaps to see what stopped it.")
    }`;
}

function advisories(r: Report, layout: Layout): string {
  const rows: Row[] = (r.advisories ?? []).map((a) => ({
    prov: a._prov,
    cells: [
      raw(link(a.url ?? `https://github.com/advisories/${encodeURIComponent(a.ghsa_id)}`, a.ghsa_id, "data")),
      severityHtml(a.severity),
      code(a.cve_id),
      raw(a.repository ? link(a.repository, repoPath(a.repository)) : "", !a.repository),
      text(a.target_role),
      code(day(a.published_at)),
    ],
  }));
  return (
    heading(
      "Security advisories crediting this account",
      "Each one names this account in its credits. A dashed mark means the advisory was listed by the credit search but its full record was not read.",
      {
        label: "How these were found",
        body: "GitHub has no API for finding advisories by who is credited: its GraphQL advisory type has no credits field, and the credit parameter on the REST list is silently ignored. So the advisory database is searched for the login, and each match is then read through the API for its credits, severity and the repository it affects. Any match whose credits turn out not to include the account is dropped.",
      },
    ) +
    (rows.length
      ? ledger(
          [
            { label: "Advisory", role: "title" },
            { label: "Severity", role: "aside" },
            { label: "CVE", role: "plain" },
            { label: "Affected repository", role: "fact", short: "in" },
            { label: "Role", role: "fact", short: "as" },
            { label: "Published", role: "plain" },
          ],
          rows,
          layout,
        )
      : nothing("No advisory credits. The advisory search ran and matched nothing, which is a real answer and not a gap."))
  );
}

function relations(r: Report, layout: Layout): string {
  const rows: Row[] = (r.relations ?? []).map((v) => {
    const sig = signalCounts(v);
    const follow = v.mutual_follow
      ? "follow each other"
      : v.target_follows_them
        ? "followed by this account"
        : v.they_follow_target
          ? "follows this account"
          : "";
    return {
      prov: v._prov,
      cells: [
        raw(`<span class="data">${num(v.rank)}</span>`),
        raw(
          // The person's name where it is known, with the username beside it.
          // Without a token only the username is available.
          v.name
            ? `${escapeHtml(v.name)} <span class="text-ink-soft">${github(v.login, v.login)}</span>`
            : github(v.login, v.login),
        ),
        raw(
          `${bar(v.normalized, "signal")} <span class="data ml-1.5">${Math.round(v.score)}</span>`,
        ),
        text(strengthOf(v)),
        count(sig["co_author"]),
        count(sig["co_contributor"]),
        count(sig["pr_into_their_repo"]),
        count(sig["reviewed_their_pr"]),
        count(sig["commented_on_their_thread"]),
        count(sig["shared_org"]),
        count(sig["named_target_in_their_thread"]),
        count(sig["starred_their_repos"]),
        count(sig["target_starred_their_repos"]),
        text(follow),
      ],
    };
  });
  return (
    heading(
      "Who this account actually works with",
      "Ranked by a score built from measured interactions. It is a weighted sum, not a measurement of a real relationship, and every count behind it is shown so it can be recomputed or disputed.",
      {
        label: "How the score is worked out",
        body: "Each interaction adds a fixed weight. A commit written together adds 12, following each other 10, a pull request into their repository 6, a review of their pull request 6, a repository both committed to 5, a shared organization 4, a one way follow 3, a comment on a thread they opened 2, and a star in either direction 1. Strength is read straight off the score: 40 or more is strong, 20 moderate, 10 weak. Ten is where weak begins because following each other, with no measured work together, scores exactly that.",
      },
    ) +
    (rows.length
      ? ledger(
          [
            { label: "Rank", role: "fact", width: "3.5rem" },
            { label: "Account", role: "title" },
            { label: "Score", role: "aside", num: true, width: "9.5rem" },
            { label: "Strength", role: "plain" },
            { label: "Co-authored", role: "fact", num: true },
            { label: "Shared repos", role: "fact", num: true },
            { label: "Pull requests", role: "fact", num: true },
            { label: "Reviews", role: "fact", num: true },
            { label: "Threads", role: "fact", num: true },
            { label: "Shared orgs", role: "fact", num: true },
            { label: "Named it", role: "fact", num: true },
            { label: "Stars from them", role: "fact", num: true },
            { label: "Stars to them", role: "fact", num: true },
            { label: "Follow", role: "plain" },
          ],
          rows,
          layout,
        )
      : nothing("No interactions were measured for this account."))
  );
}

function orgs(r: Report, layout: Layout): string {
  const rows: Row[] = (r.orgs ?? []).map((o) => ({
    prov: o._prov,
    cells: [
      raw(github(o.login, o.login)),
      text(o.name),
      text(o.membership === "inferred" ? "inferred from commits" : "listed publicly"),
      count(o.repo_count),
    ],
  }));
  return (
    heading(
      "Organizations",
      "A dashed mark is an inferred membership: the account commits into that organization without listing it publicly. Treat it as a lead, never as a confirmed fact.",
    ) +
    (rows.length
      ? ledger(
          [
            { label: "Organization", role: "title" },
            { label: "Name", role: "plain" },
            { label: "Membership", role: "plain" },
            { label: "Repositories", role: "fact", num: true, short: "repositories" },
          ],
          rows,
          layout,
        )
      : nothing("No organizations surfaced. GitHub hides memberships unless the member publishes them, so this is a floor and not a count."))
  );
}

function repos(r: Report, layout: Layout): string {
  const list = [...(r.repos ?? [])].sort((a, b) => b.stargazers_count - a.stargazers_count);
  const rows: Row[] = list.map((x) => {
    const flags = [x.fork ? "fork" : "", x.archived ? "archived" : ""].filter(Boolean).join(", ");
    const relation =
      x.relation === "org" ? "organization" : x.relation === "contributed" ? "contributed to" : x.relation;
    return {
      prov: x._prov,
      cells: [
        raw(github(x.full_name, x.full_name)),
        count(x.stargazers_count),
        text(relation),
        text(x.language),
        code(day(x.pushed_at)),
        // A repository known only by name says so, instead of showing blank
        // stars and dates that could be read as zero and never.
        text(x.partial ? "details not read" : flags),
      ],
    };
  });
  return (
    heading("Repositories", "Owned, organization and contributed repositories, most starred first. Private repositories are never included.") +
    languages(r) +
    (rows.length
      ? ledger(
          [
            { label: "Repository", role: "title" },
            { label: "Stars", role: "aside", num: true, short: "stars" },
            { label: "Relation", role: "plain" },
            { label: "Language", role: "plain" },
            { label: "Last push", role: "fact", short: "pushed" },
            { label: "State", role: "plain" },
          ],
          rows,
          layout,
        )
      : nothing("No repositories were read."))
  );
}

function contributions(r: Report, layout: Layout): string {
  const years = [...(r.contributions ?? [])].sort((a, b) => b.year - a.year);
  const hidden = years.reduce((sum, c) => sum + (c.private_contributions || 0), 0);
  const rows: Row[] = years.map((c) => ({
    prov: c._prov,
    cells: [
      raw(`<span class="data">${c.year}</span>`),
      count(c.commits),
      count(c.prs),
      count(c.reviews),
      count(c.issues),
      count(c.private_contributions),
      raw(c.saturated ? `<span class="text-caution">over 100 repositories, list cut short</span>` : "", !c.saturated),
    ],
  }));
  const note = hidden
    ? `${num(hidden)} contributions are private. GitHub exposes that count and nothing else: which repositories they belong to is not available at any permission level, not even to the account's owner.`
    : "Yearly volume from the contributions calendar, which also covers repositories this account does not own.";
  return (
    heading("Contributions by year", note) +
    yearly(r) +
    (rows.length
      ? ledger(
          [
            { label: "Year", role: "title" },
            { label: "Commits", role: "aside", num: true, short: "commits" },
            { label: "Pull requests", role: "fact", num: true },
            { label: "Reviews", role: "fact", num: true },
            { label: "Issues", role: "fact", num: true },
            { label: "Private", role: "fact", num: true },
            { label: "Note", role: "plain" },
          ],
          rows,
          layout,
        )
      : nothing("Contribution history could not be read. It comes from GraphQL only, and GitHub gives a caller without a token a GraphQL allowance of zero. Scan again with a token to fill this in."))
  );
}

function commits(r: Report, layout: Layout): string {
  const all = r.commits ?? [];
  const shown = all.slice(0, 1500);
  const rows: Row[] = shown.map((c) => ({
    prov: c._prov,
    cells: [
      raw(
        `${code(c.sha.slice(0, 8)).html}${c.gpg_verified ? ` <span class="text-good">signed</span>` : ""}`,
      ),
      text(c.repo),
      code(day(c.authored_at)),
      code(c.author_email),
      text(subject(c.message).slice(0, 110)),
    ],
  }));
  return (
    heading(
      "Commits",
      `Counted once per commit hash. A commit reachable through many forks is still one commit, which is why this is far smaller than a raw search would claim.${
        all.length > shown.length ? ` Showing the newest ${num(shown.length)} of ${num(all.length)}; the data file has them all.` : ""
      }`,
    ) +
    (rows.length
      ? ledger(
          [
            { label: "Hash", role: "plain" },
            { label: "Repository", role: "plain" },
            { label: "Authored", role: "aside" },
            { label: "Author address", role: "plain" },
            { label: "Subject", role: "title" },
          ],
          rows,
          layout,
        )
      : nothing("Commit detail was not collected. A hosted scan skips it to stay inside the time limit; the command line tool walks it in full."))
  );
}

function pullRequests(r: Report, layout: Layout): string {
  const rows: Row[] = (r.pull_requests ?? []).map((p) => ({
    prov: p._prov,
    cells: [
      text(p.repo),
      raw(link(p.url, `#${p.number}`, "data")),
      raw(
        p.merged
          ? `<span class="text-good">merged</span>`
          : `<span class="text-ink-soft">${escapeHtml(p.state)}</span>`,
      ),
      text(p.title),
      code(day(p.created_at)),
    ],
  }));
  return (
    heading("Pull requests") +
    (rows.length
      ? ledger(
          [
            { label: "Repository", role: "plain" },
            { label: "Number", role: "aside" },
            { label: "State", role: "plain" },
            { label: "Title", role: "title" },
            { label: "Opened", role: "plain" },
          ],
          rows,
          layout,
        )
      : nothing("Pull request history was not collected. It needs the search API, which a hosted scan skips; the command line tool reads it in full."))
  );
}

function releases(r: Report, layout: Layout): string {
  const rows: Row[] = (r.releases ?? []).map((x) => ({
    prov: x._prov,
    cells: [text(x.repo), code(x.tag_name), text(x.name), code(day(x.published_at))],
  }));
  return (
    heading("Releases cut by this account") +
    (rows.length
      ? ledger(
          [
            { label: "Repository", role: "title" },
            { label: "Tag", role: "aside" },
            { label: "Name", role: "plain" },
            { label: "Published", role: "plain" },
          ],
          rows,
          layout,
        )
      : nothing("No releases are attributed to this account in the repositories that were checked."))
  );
}

function starred(r: Report, layout: Layout): string {
  const rows: Row[] = (r.starred ?? []).map((s) => ({
    prov: s._prov,
    cells: [
      raw(github(s.repo, s.repo)),
      code(day(s.starred_at)),
      text(s.language),
      count(s.stargazers_count),
    ],
  }));
  return (
    heading(
      "What this account starred",
      "Newest first, each with the day it was starred. One star says little; the dates show what the account was reading about and when, and whose work it keeps coming back to.",
    ) +
    starTimeline(r) +
    (rows.length
      ? ledger(
          [
            { label: "Repository", role: "title" },
            { label: "Starred on", role: "aside" },
            { label: "Language", role: "plain" },
            { label: "Stars", role: "fact", num: true, short: "stars" },
          ],
          rows,
          layout,
        )
      : nothing("No starred repositories were read. Either the account has starred nothing in public, or this scan did not look."))
  );
}

function activity(r: Report, layout: Layout): string {
  const list = r.recent_activity ?? [];
  const rows: Row[] = list.map((a) => ({
    prov: a._prov,
    cells: [
      text(a.detail ? `${sentence(a.kind)}: ${a.detail}` : sentence(a.kind)),
      code(day(a.at)),
      raw(a.repo ? github(a.repo, a.repo) : "", !a.repo),
    ],
  }));
  const first = list.at(-1);
  const last = list[0];
  const span =
    first && last
      ? // Escaped like every other value from the report. A heading note is
        // written as markup, and these two dates were the one place a value
        // went into it as it came.
        ` ${list.length === 1 ? "This one event is from" : `These ${num(list.length)} events run from`} ${escapeHtml(day(first.at))}${
          list.length === 1 ? "" : ` to ${escapeHtml(day(last.at))}`
        }.`
      : "";
  return (
    heading(
      "Recent public activity",
      `A window, not a history: GitHub keeps only the newest few hundred events, which for a busy account is a matter of days.${span}`,
    ) +
    (rows.length
      ? ledger(
          [
            { label: "What happened", role: "title" },
            { label: "When", role: "aside" },
            { label: "Repository", role: "plain" },
          ],
          rows,
          layout,
        )
      : nothing("No recent public events. The account has been quiet in public lately, or this scan did not read the feed."))
  );
}

function discussions(r: Report, layout: Layout): string {
  const rows: Row[] = (r.discussions ?? []).map((d) => ({
    prov: d._prov,
    cells: [
      raw(
        `${link(d.url, `${d.repo}#${d.number}`, "data")}${
          d.title ? `<div class="mt-0.5 font-normal">${escapeHtml(d.title)}</div>` : ""
        }`,
      ),
      text(d.role === "opened" ? "Opened" : d.role === "commented" ? "Commented" : sentence(d.role)),
      raw(d.author ? github(d.author, d.author) : "", !d.author),
      count(d.comments),
      code(day(d.updated_at)),
    ],
  }));
  return (
    heading(
      "Discussions",
      "Public discussions this account opened, and ones somebody else opened that it commented in. Many projects now hold their questions, proposals and announcements here and not in issues.",
    ) +
    (rows.length
      ? ledger(
          [
            { label: "Discussion", role: "title" },
            { label: "Part taken", role: "aside", width: "7.5rem" },
            { label: "Opened by", role: "fact", short: "by", width: "10rem" },
            { label: "Comments", role: "fact", short: "comments", num: true, width: "6rem" },
            { label: "Last activity", role: "plain", width: "7.5rem" },
          ],
          rows,
          layout,
        )
      : nothing("No public discussion this account opened or commented in was found, as far as this scan read."))
  );
}

const MENTION_KINDS: Record<string, string> = {
  issue: "Issue",
  pull_request: "Pull request",
  discussion: "Discussion",
};

function mentions(r: Report, layout: Layout): string {
  const rows: Row[] = (r.mentions ?? []).map((m) => ({
    prov: m._prov,
    cells: [
      raw(
        `${link(m.url, `${m.repo}#${m.number}`, "data")}${
          m.title ? `<div class="mt-0.5 font-normal">${escapeHtml(m.title)}</div>` : ""
        }${
          // Somebody else's words, quoted only as far as it takes to show
          // the account being named.
          m.excerpt
            ? `<blockquote class="mt-1.5 border-l-2 border-rule pl-2.5 text-sm font-normal leading-relaxed text-ink-soft">${escapeHtml(m.excerpt)}</blockquote>`
            : ""
        }`,
      ),
      text(MENTION_KINDS[m.kind] ?? sentence(m.kind)),
      raw(m.author ? github(m.author, m.author) : "", !m.author),
      code(day(m.updated_at)),
    ],
  }));
  return (
    heading(
      "Named by others",
      "Public threads, opened by someone else, in which this account is named: a maintainer's thanks, a credit for a finding, a request for a review.",
      {
        label: "How to read this",
        body: "The thread is what is listed. A search result does not say where in a thread the account is named or by whom, so the person shown opened the thread and is not always the one who wrote the mention. Issues and pull requests come from GitHub's own index of mentions. Discussions have no such index: they are found by their text, and are marked as inferred unless the passage that matched addresses the account by name.",
      },
    ) +
    (rows.length
      ? ledger(
          [
            { label: "Thread", role: "title" },
            { label: "Kind", role: "aside", width: "7.5rem" },
            { label: "Opened by", role: "fact", short: "by", width: "10rem" },
            { label: "Last activity", role: "plain", width: "7.5rem" },
          ],
          rows,
          layout,
        )
      : nothing("No public thread opened by someone else names this account, as far as this scan read."))
  );
}

function emails(r: Report, layout: Layout): string {
  const rows: Row[] = (r.emails ?? []).map((e) => ({
    prov: e._prov,
    cells: [
      raw(
        `${code(e.address).html}${e.github_noreply ? ` <span class="text-ink-soft">privacy address</span>` : ""}`,
      ),
      count(e.count),
      text((e.names ?? []).join(", ")),
      text(uniq((e.sources ?? []).map((s) => s.kind)).join(", ")),
      code(day(e.first_seen)),
      code(day(e.last_seen)),
    ],
  }));
  return (
    heading(
      "Email addresses",
      "Read from commit metadata, published GPG keys and the profile. A privacy address carries the account's permanent number, which survives a change of username.",
    ) +
    (rows.length
      ? ledger(
          [
            { label: "Address", role: "title" },
            { label: "Sightings", role: "aside", num: true, short: "seen" },
            { label: "Names used", role: "fact", short: "as" },
            { label: "Found in", role: "fact", short: "from" },
            { label: "First seen", role: "fact", short: "first" },
            { label: "Last seen", role: "fact", short: "last" },
          ],
          rows,
          layout,
        )
      : nothing("No addresses surfaced. Commit metadata is the main source, so this fills in once commit detail is collected."))
  );
}

function identities(r: Report, layout: Layout): string {
  const rows: Row[] = (r.identities ?? []).map((i) => ({
    prov: i._prov,
    cells: [raw(github(i.login, i.login)), text(i.pivot), code(i.via)],
  }));
  return (
    heading(
      "Possible other accounts",
      "Every one of these is a lead, not an identity. A name can be shared, and the address on a profile is whatever its owner typed: several accounts can publish the same one. The strongest case is a commit carrying another account's permanent number.",
    ) +
    (rows.length
      ? ledger(
          [
            { label: "Account", role: "title" },
            { label: "Matched on", role: "fact", short: "matched on" },
            { label: "Value", role: "plain" },
          ],
          rows,
          layout,
        )
      : nothing("No other accounts were matched. Identity matching uses the search API and is skipped in a hosted scan."))
  );
}

function keys(r: Report, layout: Layout): string {
  const rows: Row[] = (r.keys ?? []).map((k) => ({
    prov: k._prov,
    cells: [
      text(k.kind.toUpperCase()),
      text(k.algorithm),
      code(k.fingerprint),
      text((k.emails ?? []).join(", ")),
    ],
  }));
  return (
    heading(
      "Published keys",
      "Keys the account publishes itself. They are public by design, and they tie one person to several hosts.",
    ) +
    (rows.length
      ? ledger(
          [
            { label: "Kind", role: "title" },
            { label: "Algorithm", role: "aside" },
            { label: "Fingerprint", role: "plain" },
            { label: "Bound addresses", role: "fact", short: "bound to" },
          ],
          rows,
          layout,
        )
      : nothing("This account publishes no SSH or GPG keys."))
  );
}

/**
 * The three kinds of remark, in the order they matter to a reader, with the
 * words that say what each one means for the rest of the report. Only a gap
 * carries the hatched mark: it is the only kind that says something could
 * not be read.
 */
const REMARKS: { kind: WarningKind; title: string; meaning: string; mark: string }[] = [
  {
    kind: "gap",
    title: "Gaps",
    meaning:
      "Where this scan fell short. A section named here may be missing data, so an empty one is not evidence that there is nothing.",
    mark: "mark mark-blocked",
  },
  {
    kind: "withheld",
    title: "Left out on purpose",
    meaning:
      "Found and deliberately kept out of this report. The sections are as complete as they are meant to be.",
    mark: "mark",
  },
  {
    kind: "note",
    title: "Notes",
    meaning: "Explanations of results that are complete as they stand.",
    mark: "mark",
  },
];

function gaps(r: Report): string {
  const warnings = r.warnings ?? [];
  const clean = `<p class="mark mark-verified max-w-[60ch] py-0.5 text-[0.9375rem] leading-relaxed">Every collector finished without being cut short. Nothing was skipped, capped or blocked.</p>`;
  if (warnings.length === 0) return heading("Gaps") + clean;

  const groups = REMARKS.map((group) => ({
    ...group,
    items: warnings.filter((w) => kindOf(w) === group.kind),
  })).filter((group) => group.items.length > 0);

  return (
    heading(
      "Gaps",
      "What the scan has to say about its own result. Only the first kind means a section may be missing data.",
    ) +
    // With no gaps the reader is told so before anything else, so the notes
    // below are not mistaken for shortfalls.
    (gapCount(r) === 0 ? `<div class="mb-8">${clean}</div>` : "") +
    groups
      .map(
        (group) => `<section class="mb-9 max-w-[70ch]">
          <h3 class="text-base font-semibold">${group.title} <span class="data text-sm font-normal text-ink-soft">${num(group.items.length)}</span></h3>
          <p class="mt-1 mb-4 text-sm leading-relaxed text-ink-soft">${group.meaning}</p>
          <ul class="space-y-4">${group.items
            .map(
              (w) => `<li class="${group.mark}" data-row>
                <div class="text-sm font-medium">${escapeHtml(sentence(w.collector))}</div>
                <p class="mt-0.5 text-[0.9375rem] leading-relaxed text-ink-soft">${escapeHtml(w.message)}</p>
              </li>`,
            )
            .join("")}</ul>
        </section>`,
      )
      .join("")
  );
}
