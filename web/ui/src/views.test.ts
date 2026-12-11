// @vitest-environment happy-dom
import { describe, expect, it } from "vitest";
import { SECTIONS, renderSection, sectionByKey } from "./views";
import type { Layout } from "./views";
import type { Commit, Provenance, Relation, Report, Star } from "./types";

/* ----------------------------------------------------------- fixtures --- */

/**
 * One report, written three ways. Every string a scanned account controls
 * goes through a pen, so the same report can be produced with ordinary
 * values, with attack text in every field, or with harmless text of the same
 * layout to compare the attack against.
 */
interface Pen {
  /** Free text: names, descriptions, messages, labels. */
  text(field: string, plain: string): string;
  /** An address the page may turn into a link. */
  url(field: string, plain: string): string;
  /** A timestamp. The server writes these from a typed value. */
  time(plain: string): string;
}

const PLAIN: Pen = {
  text: (_field, plain) => plain,
  url: (_field, plain) => plain,
  time: (plain) => plain,
};

const ZERO_TIME = "0001-01-01T00:00:00Z";

function build(pen: Pen): Report {
  const t = pen.text;
  const target = t("target", "target");

  const prov = (source: string, confidence: Provenance["confidence"] = "verified"): Provenance => ({
    source,
    fetched_at: pen.time("2024-06-01T08:00:00Z"),
    confidence,
    note: t("prov.note", "read straight from the API"),
  });

  // Five commits from the commit search, each with the author's own offset,
  // are what the rhythm chart on the summary needs before it draws.
  const searched = (n: number, authored_at: string): Commit => ({
    // An empty field name puts the attack text at the very start of the
    // hash, inside the eight characters the page keeps.
    sha: n === 0 ? t("", "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567") : `${n}`.repeat(40),
    repo: n === 0 ? t("commit.repo", "target/widget") : "target/widget",
    message: n === 0 ? `${t("commit.message", "Fix the widget loader")}\n\nA longer body.` : "Tidy up",
    author_name: t("commit.author", "Target Account"),
    author_email: n === 0 ? t("commit.email", "user@example.com") : "user@example.com",
    authored_at: pen.time(authored_at),
    gpg_verified: false,
    co_authors: [t("commit.coauthor", "A Friend <a-friend@example.com>")],
    url: pen.url("commit.url", "https://github.com/target/widget/commit/0a1b2c3d"),
    _prov: prov(`GET /search/commits?q=${t("commit.query", "author:target")}`),
  });

  const starredOn = (n: number, starred_at: string): Star => ({
    repo: n === 0 ? t("star.repo", "acme-corp/platform") : `acme-corp/project-${n}`,
    owner: t("star.owner", "acme-corp"),
    starred_at: pen.time(starred_at),
    language: n === 0 ? t("star.language", "Go") : undefined,
    stargazers_count: n * 100,
    _prov: prov("GET /users/{login}/starred"),
  });

  return {
    target,
    started_at: pen.time("2024-06-01T08:00:00Z"),
    finished_at: pen.time("2024-06-01T08:02:30Z"),
    tool: t("tool", "gosint"),
    profile: {
      login: target,
      id: 1000001,
      name: t("profile.name", "Target Account"),
      company: t("profile.company", "@acme-corp"),
      blog: pen.url("profile.blog", "https://target.example.com/about"),
      location: t("profile.location", "Somewhere"),
      email: t("profile.email", "user@example.com"),
      bio: t("profile.bio", "Builds widgets and writes about them."),
      twitter_username: t("profile.twitter", "target"),
      avatar_url: pen.url("profile.avatar", "https://avatars.example.com/u/1000001"),
      public_repos: 12,
      public_gists: 1,
      followers: 34,
      following: 5,
      created_at: pen.time("2015-04-01T09:00:00Z"),
      updated_at: pen.time("2024-05-30T09:00:00Z"),
      _prov: prov("GET /users/{login}"),
    },
    orgs: [
      {
        login: t("org.login", "acme-corp"),
        name: t("org.name", "Acme Corporation"),
        description: t("org.description", "Makes everything"),
        public_repos: 40,
        membership: t("org.membership", "public"),
        repo_count: 3,
        _prov: prov("GET /users/{login}/orgs"),
      },
      {
        login: "quiet-org",
        public_repos: 0,
        membership: "inferred",
        repo_count: 0,
        _prov: prov("commit history", "inferred"),
      },
    ],
    repos: [
      {
        full_name: `${target}/${t("repo.name", "widget")}`,
        owner: target,
        name: t("repo.name", "widget"),
        description: t("repo.description", "A widget"),
        private: false,
        fork: false,
        archived: false,
        stargazers_count: 120,
        forks_count: 4,
        language: t("repo.language", "Go"),
        license: t("repo.license", "MIT"),
        topics: [t("repo.topic", "widgets")],
        created_at: pen.time("2019-01-01T00:00:00Z"),
        pushed_at: pen.time("2024-05-20T10:00:00Z"),
        relation: t("repo.relation", "owned"),
        _prov: prov("GET /users/{login}/repos"),
      },
      {
        full_name: `${target}/gadget`,
        owner: target,
        name: "gadget",
        private: false,
        fork: false,
        archived: true,
        stargazers_count: 7,
        forks_count: 0,
        language: t("repo2.language", "Rust"),
        created_at: pen.time("2020-01-01T00:00:00Z"),
        pushed_at: pen.time("2021-02-03T10:00:00Z"),
        relation: "owned",
        _prov: prov("GET /users/{login}/repos"),
      },
      {
        full_name: `${target}/forked-tool`,
        owner: target,
        name: "forked-tool",
        private: false,
        fork: true,
        archived: false,
        stargazers_count: 0,
        forks_count: 0,
        language: "C",
        created_at: pen.time("2022-01-01T00:00:00Z"),
        pushed_at: pen.time("2022-02-03T10:00:00Z"),
        relation: "owned",
        _prov: prov("GET /users/{login}/repos"),
      },
      {
        full_name: "acme-corp/platform",
        owner: "acme-corp",
        name: "platform",
        private: false,
        fork: false,
        archived: false,
        stargazers_count: 950,
        forks_count: 80,
        language: "TypeScript",
        created_at: pen.time("2018-01-01T00:00:00Z"),
        pushed_at: pen.time("2024-05-29T10:00:00Z"),
        relation: "org",
        _prov: prov("GET /orgs/{org}/repos"),
      },
      {
        // Seen only in a commit search result: nothing but the name is known.
        full_name: "a-friend/notes",
        owner: "a-friend",
        name: "notes",
        private: false,
        fork: false,
        archived: false,
        stargazers_count: 0,
        forks_count: 0,
        created_at: ZERO_TIME,
        pushed_at: ZERO_TIME,
        relation: "contributed",
        partial: true,
        _prov: prov("GET /search/commits", "inferred"),
      },
    ],
    contributions: [
      { year: 2022, commits: 310, prs: 12, reviews: 4, issues: 9, repos_created: 2, private_contributions: 0, _prov: prov("POST /graphql") },
      { year: 2024, commits: 0, prs: 0, reviews: 0, issues: 0, repos_created: 0, private_contributions: 15, _prov: prov("POST /graphql") },
      { year: 2023, commits: 420, prs: 30, reviews: 0, issues: 2, repos_created: 1, private_contributions: 6688, saturated: true, _prov: prov("POST /graphql") },
    ],
    commits: [
      searched(0, "2024-03-05T23:30:00+07:00"),
      searched(1, "2024-03-05T00:30:00+07:00"),
      searched(2, "2024-03-06T09:00:00+07:00"),
      searched(3, "2024-03-09T15:00:00-08:00"),
      searched(4, "2024-03-10T11:00:00Z"),
      {
        sha: "f".repeat(40),
        repo: "acme-corp/platform",
        message: "Sign the release",
        authored_at: pen.time("2024-02-01T10:00:00Z"),
        gpg_verified: true,
        _prov: prov("GET /repos/{owner}/{repo}/commits"),
      },
    ],
    pull_requests: [
      {
        repo: t("pr.repo", "acme-corp/platform"),
        number: 12,
        title: t("pr.title", "Add a retry to the fetcher"),
        state: "closed",
        merged: true,
        created_at: pen.time("2024-01-15T10:00:00Z"),
        url: pen.url("pr.url", "https://github.com/acme-corp/platform/pull/12"),
        _prov: prov("GET /search/issues"),
      },
      {
        repo: "a-friend/notes",
        number: 3,
        title: "Fix a typo",
        state: t("pr.state", "open"),
        merged: false,
        created_at: pen.time("2024-04-02T10:00:00Z"),
        url: pen.url("pr2.url", "https://github.com/a-friend/notes/pull/3"),
        _prov: prov("GET /search/issues"),
      },
    ],
    releases: [
      {
        repo: t("release.repo", "target/widget"),
        tag_name: t("release.tag", "v1.2.0"),
        name: t("release.name", "Spring release"),
        published_at: pen.time("2024-04-10T10:00:00Z"),
        _prov: prov("GET /repos/{owner}/{repo}/releases"),
      },
      {
        repo: "target/widget",
        tag_name: "v1.1.0",
        published_at: pen.time("2023-11-10T10:00:00Z"),
        _prov: prov("GET /repos/{owner}/{repo}/releases"),
      },
    ],
    advisories: [
      {
        ghsa_id: t("advisory.ghsa", "GHSA-aaaa-bbbb-cccc"),
        cve_id: t("advisory.cve", "CVE-0000-00000"),
        summary: t("advisory.summary", "The fetcher follows redirects to internal hosts"),
        severity: t("advisory.severity", "critical"),
        cvss_score: 9.8,
        repository: pen.url("advisory.repository", "https://github.com/acme-corp/platform"),
        url: pen.url("advisory.url", "https://github.com/advisories/GHSA-aaaa-bbbb-cccc"),
        published_at: pen.time("2024-02-20T10:00:00Z"),
        credits: [{ login: target, type: t("advisory.credit", "reporter") }],
        target_role: t("advisory.role", "reporter"),
        _prov: prov("GET /advisories/{ghsa_id}"),
      },
      {
        // Listed by the credit search and never read in full: no address of
        // its own, so the page builds one from the identifier.
        ghsa_id: t("advisory2.ghsa", "GHSA-dddd-eeee-ffff"),
        summary: "",
        severity: "medium",
        published_at: ZERO_TIME,
        _prov: prov("advisory credit search", "inferred"),
      },
    ],
    emails: [
      {
        address: t("email.address", "user@example.com"),
        names: [t("email.name", "Target Account"), "target"],
        count: 41,
        github_noreply: false,
        sources: [{ kind: t("email.source", "commit"), ref: t("email.ref", "target/widget") }, { kind: "gpg" }],
        first_seen: pen.time("2019-02-03T10:00:00Z"),
        last_seen: pen.time("2024-05-01T10:00:00Z"),
        _prov: prov("commit metadata"),
      },
      {
        address: "1000001+target@users.noreply.github.com",
        count: 7,
        github_noreply: true,
        github_user_id: 1000001,
        sources: [{ kind: "commit" }],
        _prov: prov("commit metadata"),
      },
    ],
    keys: [
      {
        kind: t("key.kind", "ssh"),
        algorithm: t("key.algorithm", "ssh-ed25519"),
        fingerprint: t("key.fingerprint", "SHA256:examplefingerprintexamplefingerprint"),
        _prov: prov("GET /users/{login}/keys"),
      },
      {
        kind: "gpg",
        bit_length: 4096,
        fingerprint: "0123456789ABCDEF",
        emails: [t("key.email", "user@example.com")],
        _prov: prov("GET /users/{login}/gpg_keys"),
      },
    ],
    social: [
      { provider: t("social.provider", "mastodon"), url: pen.url("social.url", "https://social.example.com/@target") },
      { provider: "generic", url: pen.url("social2.url", "https://target.example.com") },
    ],
    identities: [
      {
        login: t("identity.login", "target-alt"),
        name: t("identity.name", "Target Account"),
        pivot: t("identity.pivot", "email"),
        via: t("identity.via", "user@example.com"),
        _prov: prov("GET /search/users", "inferred"),
      },
      { login: "octocat", pivot: "noreply-id", _prov: prov("commit metadata", "inferred") },
    ],
    relations: [
      {
        login: t("relation.login", "a-friend"),
        name: t("relation.name", "A Friend"),
        rank: 1,
        score: 46,
        normalized: 100,
        strength: t("relation.strength", "strong"),
        mutual_follow: true,
        target_follows_them: true,
        they_follow_target: true,
        shared_repos: [t("relation.repo", "a-friend/notes")],
        shared_orgs: [t("relation.org", "acme-corp")],
        signals: [
          { kind: "co_author", count: 2, weight: 12, score: 24, detail: t("relation.detail", "two commits") },
          { kind: "shared_org", count: 3, weight: 4, score: 12 },
          { kind: t("relation.signal", "mutual_follow"), count: 1, weight: 10, score: 10 },
        ],
        _prov: prov("measured interactions", "inferred"),
      },
      {
        // No band from the server: the page falls back to its own thresholds.
        login: "octocat",
        rank: 2,
        score: 13,
        normalized: 28.3,
        mutual_follow: false,
        target_follows_them: true,
        they_follow_target: false,
        signals: [{ kind: "pr_into_their_repo", count: 1, weight: 6, score: 6 }],
        _prov: prov("measured interactions", "inferred"),
      },
      {
        login: "someone-else",
        rank: 3,
        score: 3,
        normalized: 6.5,
        strength: "peripheral",
        mutual_follow: false,
        target_follows_them: false,
        they_follow_target: true,
        _prov: prov("measured interactions", "inferred"),
      },
    ],
    starred: [
      starredOn(0, "2024-03-20T10:00:00Z"),
      starredOn(1, "2024-03-18T10:00:00Z"),
      starredOn(2, "2024-03-11T10:00:00Z"),
      starredOn(3, "2024-03-02T10:00:00Z"),
      starredOn(4, "2024-02-25T10:00:00Z"),
      starredOn(5, "2024-02-14T10:00:00Z"),
      starredOn(6, "2024-01-30T10:00:00Z"),
      starredOn(7, "2024-01-12T10:00:00Z"),
      starredOn(8, "2024-01-03T10:00:00Z"),
    ],
    recent_activity: [
      {
        kind: t("activity.kind", "push"),
        repo: t("activity.repo", "target/widget"),
        at: pen.time("2024-05-30T08:00:00Z"),
        detail: t("activity.detail", "3 commits to main"),
        _prov: prov("GET /users/{login}/events/public"),
      },
      { kind: "star", repo: "acme-corp/platform", at: pen.time("2024-05-29T08:00:00Z"), _prov: prov("GET /users/{login}/events/public") },
      { kind: "issue", repo: "", at: pen.time("2024-05-28T08:00:00Z"), _prov: prov("GET /users/{login}/events/public") },
    ],
    discussions: [
      {
        role: "commented",
        repo: t("discussion.repo", "acme-corp/platform"),
        number: 31,
        title: t("discussion.title", "How should plugins load?"),
        author: t("discussion.author", "a-friend"),
        comments: 9,
        created_at: pen.time("2024-03-01T08:00:00Z"),
        updated_at: pen.time("2024-03-04T08:00:00Z"),
        url: pen.url("discussion.url", "https://github.com/acme-corp/platform/discussions/31"),
        _prov: prov("github.com/search?type=discussions"),
      },
      {
        role: t("discussion.role", "opened") as "opened",
        repo: "target/widget",
        number: 2,
        created_at: pen.time("2024-02-01T08:00:00Z"),
        updated_at: pen.time("2024-02-02T08:00:00Z"),
        url: "https://github.com/target/widget/discussions/2",
        _prov: prov("github.com/search?type=discussions"),
      },
    ],
    mentions: [
      {
        // Every part of this record is somebody else's text: the thread's
        // title, the repository, the person who opened it, and the passage
        // quoted from it.
        kind: t("mention.kind", "discussion") as "discussion",
        repo: t("mention.repo", "acme-corp/platform"),
        number: 12,
        title: t("mention.title", "Release notes"),
        author: t("mention.author", "a-friend"),
        excerpt: t("mention.excerpt", "Thanks @target for the report"),
        comments: 4,
        created_at: pen.time("2024-05-01T08:00:00Z"),
        updated_at: pen.time("2024-05-02T08:00:00Z"),
        url: pen.url("mention.url", "https://github.com/acme-corp/platform/discussions/12"),
        _prov: prov("github.com/search?type=discussions", "inferred"),
      },
      {
        kind: "issue",
        repo: "acme-corp/platform",
        number: 7,
        created_at: pen.time("2024-04-01T08:00:00Z"),
        updated_at: pen.time("2024-04-02T08:00:00Z"),
        url: "https://github.com/acme-corp/platform/issues/7",
        _prov: prov("GET /search/issues"),
      },
    ],
    gists: [
      {
        id: t("gist.id", "aa11bb22"),
        description: t("gist.description", "Notes"),
        files: [t("gist.file", "notes.md")],
        created_at: pen.time("2023-03-03T10:00:00Z"),
        url: pen.url("gist.url", "https://gist.github.com/target/aa11bb22"),
      },
    ],
    stats: [
      { label: t("stat.label", "public repositories"), value: 12, note: t("stat.note", "as the profile states"), collector: t("stat.collector", "profile") },
      { label: "top language", value: 6, text: t("stat.text", "Go") },
      { label: "advisories credited", value: 0 },
    ],
    warnings: [
      {
        collector: t("warning.collector", "commits"),
        message: t("warning.message", "the search allowance ran out after 3 pages, so the sample is short"),
        at: pen.time("2024-06-01T08:01:00Z"),
      },
      { collector: "stars", message: "read the newest 300 and stopped there", at: pen.time("2024-06-01T08:02:00Z") },
    ],
  };
}

const EMPTY: Report = {
  target: "target",
  started_at: "2024-06-01T08:00:00Z",
  finished_at: "2024-06-01T08:00:05Z",
  tool: "gosint",
};

/** How many records the plain report holds for each section that lists records. */
const FULL_COUNTS: Record<string, number> = {
  summary: 0,
  advisories: 2,
  mentions: 2,
  relations: 3,
  orgs: 2,
  repos: 5,
  contributions: 3,
  commits: 6,
  prs: 2,
  discussions: 2,
  releases: 2,
  starred: 9,
  activity: 3,
  emails: 2,
  identities: 2,
  keys: 2,
  warnings: 2,
};

const LAYOUTS: Layout[] = ["table", "entries"];
const KEYS = Object.keys(FULL_COUNTS);
/** Sections whose records go through the shared table and entry layouts. */
const LEDGERS = KEYS.filter((key) => key !== "warnings");

/* ------------------------------------------------------------ readers --- */

function mount(html: string): HTMLElement {
  const host = document.createElement("div");
  host.innerHTML = html;
  return host;
}

function render(key: string, report: Report, layout: Layout): HTMLElement {
  return mount(renderSection(key, report, layout));
}

function all(root: Element, selector: string): Element[] {
  return Array.from(root.querySelectorAll(selector));
}

function headers(root: Element): string[] {
  return all(root, "table.ledger thead th").map((th) => (th.textContent ?? "").trim());
}

/** What a sighted reader is shown in a cell: no screen reader text, no entry labels. */
function shownText(node: Element): string {
  const copy = node.cloneNode(true) as Element;
  for (const extra of all(copy, ".sr-only, .k")) extra.remove();
  return (copy.textContent ?? "").replace(/\s+/g, " ").trim();
}

/** Each table row as the sorted list of its non empty values. */
function tableRecords(root: Element): string[][] {
  return all(root, "table.ledger tbody tr").map((tr) =>
    all(tr, "td").map(shownText).filter(Boolean).sort(),
  );
}

/** Each entry as the sorted list of its values: title, aside, then the facts. */
function entryRecords(root: Element): string[][] {
  return all(root, "ul.entries > li.entry").map((li) =>
    [...all(li, ".entry-title"), ...all(li, ".entry-aside"), ...all(li, ".entry-facts > li")]
      .map(shownText)
      .filter(Boolean)
      .sort(),
  );
}

function deepFreeze<T>(value: T): T {
  if (value !== null && typeof value === "object") {
    for (const inner of Object.values(value)) deepFreeze(inner);
    Object.freeze(value);
  }
  return value;
}

/* ----------------------------------------------------- the section list --- */

describe("the section list", () => {
  it("lists the sections in the order the report is read", () => {
    expect(SECTIONS.map((s) => s.key)).toEqual(KEYS);
    expect(SECTIONS.map((s) => s.title)).toEqual([
      "Summary",
      "Advisories",
      "Named by others",
      "Relationships",
      "Organizations",
      "Repositories",
      "Contributions",
      "Commits",
      "Pull requests",
      "Discussions",
      "Releases",
      "Starred",
      "Recent activity",
      "Email addresses",
      "Other accounts",
      "Published keys",
      "Gaps",
    ]);
  });

  it("finds a section by its key and falls back to the summary for an unknown one", () => {
    for (const section of SECTIONS) expect(sectionByKey(section.key)).toBe(section);
    // The key comes from the address bar, so anything can arrive here.
    expect(sectionByKey("no-such-section").key).toBe("summary");
    expect(sectionByKey("").key).toBe("summary");
    expect(sectionByKey("__proto__").key).toBe("summary");
  });

  it("counts nothing in an empty report, with the lists missing or present and empty", () => {
    const emptied: Report = {
      ...EMPTY,
      orgs: [],
      repos: [],
      contributions: [],
      commits: [],
      pull_requests: [],
      releases: [],
      advisories: [],
      emails: [],
      keys: [],
      identities: [],
      relations: [],
      starred: [],
      recent_activity: [],
      warnings: [],
    };
    for (const section of SECTIONS) {
      expect(section.count(EMPTY), section.key).toBe(0);
      expect(section.count(emptied), section.key).toBe(0);
    }
  });

  it("counts the records of a full report, one per record", () => {
    const report = build(PLAIN);
    const counted = Object.fromEntries(SECTIONS.map((s) => [s.key, s.count(report)]));
    expect(counted).toEqual(FULL_COUNTS);
  });
});

/* ------------------------------------------------------ an empty report --- */

describe("an empty report", () => {
  const cases = KEYS.flatMap((key) => LAYOUTS.map((layout) => [key, layout] as const));

  it.each(cases)("%s as %s renders a titled pane with no records", (key, layout) => {
    const html = renderSection(key, EMPTY, layout);
    const pane = mount(html);
    // The page labels the pane by this id, so every section has to carry it.
    expect(all(pane, "#pane-title")).toHaveLength(1);
    expect(all(pane, "[data-row]")).toHaveLength(0);
    expect(all(pane, "table.ledger, ul.entries")).toHaveLength(0);
    expect(all(pane, "figure")).toHaveLength(0);
    expect(html).not.toMatch(/undefined|NaN|Infinity/);
  });

  it.each(LEDGERS)("%s says why it is empty instead of showing a blank", (key) => {
    const pane = render(key, EMPTY, "table");
    const reasons = all(pane, "p.mark-blocked");
    expect(reasons).toHaveLength(1);
    expect((reasons[0]?.textContent ?? "").trim().length).toBeGreaterThan(20);
  });
});

/* -------------------------------------------------------- a full report --- */

describe("a full report", () => {
  const report = build(PLAIN);
  const cases = KEYS.flatMap((key) => LAYOUTS.map((layout) => [key, layout] as const));

  it.each(cases)("%s as %s shows one row per record", (key, layout) => {
    const html = renderSection(key, report, layout);
    const pane = mount(html);
    // The summary lists the scan's counters, not records of the account.
    const expected = key === "summary" ? (report.stats ?? []).length : FULL_COUNTS[key];
    expect(all(pane, "[data-row]")).toHaveLength(expected ?? -1);
    expect(all(pane, "#pane-title")).toHaveLength(1);
    expect(all(pane, "p.mark-blocked")).toHaveLength(0);
    expect(html).not.toMatch(/undefined|NaN|Infinity/);
  });

  it("draws the charts that have enough data behind them", () => {
    expect(all(render("summary", report, "table"), "figure")).toHaveLength(1);
    expect(all(render("repos", report, "table"), "figure")).toHaveLength(1);
    expect(all(render("contributions", report, "table"), "figure")).toHaveLength(2);
    expect(all(render("starred", report, "table"), "figure")).toHaveLength(1);
  });

  it("does not change the report it is given", () => {
    // The page keeps one report in memory, posts it back to the server between
    // the steps of a hosted scan and offers it as the data download. A render
    // that sorted or patched it in place would corrupt all three.
    const frozen = deepFreeze(build(PLAIN));
    const before = JSON.stringify(frozen);
    for (const key of KEYS) for (const layout of LAYOUTS) renderSection(key, frozen, layout);
    expect(JSON.stringify(frozen)).toBe(before);
  });

  it("puts the most starred repository first and the newest year first", () => {
    const repoNames = all(render("repos", report, "table"), "tbody tr td:first-child").map(shownText);
    expect(repoNames).toEqual([
      "acme-corp/platform",
      "target/widget",
      "target/gadget",
      "target/forked-tool",
      "a-friend/notes",
    ]);
    const years = all(render("contributions", report, "table"), "tbody tr td:first-child").map(shownText);
    expect(years).toEqual(["2024", "2023", "2022"]);
  });

  it("says a repository known only by name was not read, instead of showing it as empty", () => {
    const rows = tableRecords(render("repos", report, "table"));
    expect(rows.at(-1)).toEqual(["a-friend/notes", "contributed to", "details not read"].sort());
  });

  it("shows a zero counter in the summary, because there a zero is a finding", () => {
    const rows = tableRecords(render("summary", report, "table"));
    expect(rows).toContainEqual(["0", "Advisories credited"]);
    expect(entryRecords(render("summary", report, "entries"))).toContainEqual(["0", "Advisories credited"]);
  });

  it("shows only the first 1,500 commits and says how many there are", () => {
    const one = (report.commits ?? [])[0] as Commit;
    const many: Report = {
      ...report,
      commits: Array.from({ length: 1501 }, (_, i) => ({ ...one, sha: String(i).padStart(40, "0"), message: `Commit number ${i}` })),
    };
    expect(sectionByKey("commits").count(many)).toBe(1501);
    const pane = render("commits", many, "table");
    expect(all(pane, "[data-row]")).toHaveLength(1500);
    expect(pane.textContent).toContain("Showing the newest 1,500 of 1,501");
    const subjects = all(pane, "tbody tr td:last-child").map(shownText);
    expect(subjects[0]).toBe("Commit number 0");
    expect(subjects.at(-1)).toBe("Commit number 1499");
  });
});

/* ------------------------------------------------------ the table layout --- */

describe("the table layout", () => {
  const report = build(PLAIN);

  it("drops a column that is empty in every row", () => {
    const unnamed: Report = { ...report, orgs: (report.orgs ?? []).map((o) => ({ ...o, name: undefined, repo_count: 0 })) };
    const pane = render("orgs", unnamed, "table");
    expect(headers(pane)).toEqual(["Organization", "Membership"]);
    for (const tr of all(pane, "tbody tr")) expect(all(tr, "td")).toHaveLength(2);
  });

  it("keeps a column that has a value in at least one row", () => {
    const pane = render("orgs", report, "table");
    expect(headers(pane)).toEqual(["Organization", "Name", "Membership", "Repositories"]);
    for (const tr of all(pane, "tbody tr")) expect(all(tr, "td")).toHaveLength(4);
    // The organization with no name keeps its cell, so the columns still line up.
    expect(tableRecords(pane)[1]).toEqual(["inferred from commits", "quiet-org"]);
  });

  it("never drops the first column, even when it is empty in every row", () => {
    const nameless: Report = { ...report, pull_requests: (report.pull_requests ?? []).map((p) => ({ ...p, repo: "" })) };
    expect(headers(render("prs", nameless, "table"))).toEqual(["Repository", "Number", "State", "Title", "Opened"]);
  });

  it("drops every count column nothing was measured for", () => {
    expect(headers(render("relations", report, "table"))).toEqual([
      "Rank",
      "Account",
      "Score",
      "Strength",
      "Co-authored",
      "Pull requests",
      "Shared orgs",
      "Follow",
    ]);
  });

  it("leaves a zero in a kept count column blank to the eye and spoken to a screen reader", () => {
    const pane = render("contributions", report, "table");
    expect(headers(pane)).toEqual(["Year", "Commits", "Pull requests", "Reviews", "Issues", "Private", "Note"]);
    // 2024, the newest year and so the first row, is all zeros apart from its
    // private count.
    const quiet = all(pane, "tbody tr")[0];
    const cells = quiet ? all(quiet, "td") : [];
    expect(cells.map(shownText)).toEqual(["2024", "", "", "", "", "15", ""]);
    expect(cells.slice(1, 5).map((td) => (td.textContent ?? "").trim())).toEqual(["0", "0", "0", "0"]);
  });

  it("marks a row by its provenance and says so in words for a screen reader", () => {
    const rows = all(render("orgs", report, "table"), "tbody tr");
    const [listed, inferred] = [rows[0]?.querySelector("td"), rows[1]?.querySelector("td")];
    expect(listed?.className).toContain("mark-verified");
    expect(listed?.textContent).not.toContain("Inferred");
    expect(inferred?.className).toContain("mark-inferred");
    expect(inferred?.textContent).toContain("Inferred, not confirmed");
  });
});

/* -------------------------------------------------------- relationships --- */

describe("relationship strength and score", () => {
  const base = (build(PLAIN).relations ?? [])[2] as Relation;
  const related = (list: Array<Partial<Relation>>): Report => ({
    ...EMPTY,
    relations: list.map((r, i) => ({ ...base, login: `account-${i}`, rank: i + 1, strength: undefined, ...r })),
  });
  const column = (report: Report, label: string): string[] => {
    const pane = render("relations", report, "table");
    const at = headers(pane).indexOf(label);
    return all(pane, "tbody tr").map((tr) => shownText(all(tr, "td")[at] as Element));
  };

  it("falls back to the server's own bands when a saved report has none", () => {
    // The same thresholds as Relation.Strength() in the Go model. If the two
    // drift, an old report and a new one label the same score differently.
    const scores = [40, 39.9, 20, 19.9, 10, 9.9, 0];
    expect(column(related(scores.map((score) => ({ score }))), "Strength")).toEqual([
      "strong",
      "moderate",
      "moderate",
      "weak",
      "weak",
      "peripheral",
      "peripheral",
    ]);
  });

  it("takes the server's band over its own arithmetic", () => {
    expect(column(related([{ score: 99, strength: "weak" }]), "Strength")).toEqual(["weak"]);
  });

  it("keeps the score bar inside its track whatever the normalised value", () => {
    const pane = render(
      "relations",
      related([0, 2.4, 50, 100, 250, -5].map((normalized) => ({ normalized, score: 12.5 }))),
      "table",
    );
    const widths = all(pane, ".meter > span").map((bar) => bar.getAttribute("style"));
    // A floor of 3 so the smallest bar is still visible, a ceiling of 100.
    expect(widths).toEqual(["width:3%", "width:3%", "width:50%", "width:100%", "width:100%", "width:3%"]);
    expect(column(related([{ score: 12.5 }]), "Score")).toEqual(["13"]);
  });

  it("says who follows whom in words", () => {
    const report = related([
      { mutual_follow: true, target_follows_them: true, they_follow_target: true },
      { mutual_follow: false, target_follows_them: true, they_follow_target: false },
      { mutual_follow: false, target_follows_them: false, they_follow_target: true },
    ]);
    expect(column(report, "Follow")).toEqual(["follow each other", "followed by this account", "follows this account"]);
  });
});

/* ----------------------------------------------------- the entry layout --- */

describe("the narrow screen entry layout", () => {
  const report = build(PLAIN);

  it.each(LEDGERS)("%s carries the same records, with the same values, as the table", (key) => {
    const fromTable = tableRecords(render(key, report, "table"));
    const fromEntries = entryRecords(render(key, report, "entries"));
    expect(fromTable.length).toBeGreaterThan(0);
    expect(fromEntries).toEqual(fromTable);
  });

  it("names each entry by its title column and labels the facts", () => {
    const pane = render("advisories", report, "entries");
    const first = all(pane, "li.entry")[0];
    expect(first ? shownText(first.querySelector(".entry-title") as Element) : "").toBe("GHSA-aaaa-bbbb-cccc");
    expect(first ? shownText(first.querySelector(".entry-aside") as Element) : "").toBe("critical");
    expect(first ? all(first, ".entry-facts .k").map((k) => k.textContent) : []).toEqual(["in", "as"]);
  });

  it("leaves out a fact that has no value instead of showing an empty label", () => {
    const bare = all(render("advisories", report, "entries"), "li.entry")[1];
    // Listed by the credit search only: no CVE, repository, role or date.
    expect(bare ? all(bare, ".entry-facts > li") : [null]).toHaveLength(0);
    expect(bare ? shownText(bare.querySelector(".entry-aside") as Element) : "").toBe("medium");
  });

  it("carries the provenance mark and its spoken form on the entry", () => {
    const entries = all(render("orgs", report, "entries"), "li.entry");
    expect(entries[0]?.className).toContain("mark-verified");
    expect(entries[1]?.className).toContain("mark-inferred");
    expect(entries[1]?.querySelector(".entry-title")?.textContent).toContain("Inferred, not confirmed");
  });
});

/* ---------------------------------------------------------------- links --- */

describe("links", () => {
  const report = build(PLAIN);

  function anchors(root: Element): HTMLAnchorElement[] {
    return all(root, "a") as HTMLAnchorElement[];
  }

  it("opens every link in a new tab without handing the page over to it", () => {
    let seen = 0;
    for (const key of KEYS) {
      for (const a of anchors(render(key, report, "table"))) {
        seen++;
        expect(a.getAttribute("href")).toMatch(/^https?:\/\//);
        expect(a.getAttribute("target")).toBe("_blank");
        expect((a.getAttribute("rel") ?? "").split(" ").sort()).toEqual(["noopener", "noreferrer"]);
      }
    }
    expect(seen).toBeGreaterThan(20);
  });

  it("links accounts and repositories to GitHub by name", () => {
    const hrefOf = (key: string, text: string): string | null | undefined =>
      anchors(render(key, report, "table"))
        .find((a) => a.textContent === text)
        ?.getAttribute("href");
    expect(hrefOf("orgs", "acme-corp")).toBe("https://github.com/acme-corp");
    expect(hrefOf("repos", "target/widget")).toBe("https://github.com/target/widget");
    expect(hrefOf("relations", "a-friend")).toBe("https://github.com/a-friend");
    expect(hrefOf("starred", "acme-corp/platform")).toBe("https://github.com/acme-corp/platform");
    expect(hrefOf("activity", "target/widget")).toBe("https://github.com/target/widget");
    expect(hrefOf("identities", "target-alt")).toBe("https://github.com/target-alt");
    expect(hrefOf("prs", "#12")).toBe("https://github.com/acme-corp/platform/pull/12");
  });

  it("builds an advisory address from the identifier when the record has none", () => {
    const found = anchors(render("advisories", report, "table")).map((a) => [a.textContent, a.getAttribute("href")]);
    expect(found).toContainEqual(["GHSA-aaaa-bbbb-cccc", "https://github.com/advisories/GHSA-aaaa-bbbb-cccc"]);
    expect(found).toContainEqual(["GHSA-dddd-eeee-ffff", "https://github.com/advisories/GHSA-dddd-eeee-ffff"]);
    expect(found).toContainEqual(["acme-corp/platform", "https://github.com/acme-corp/platform"]);
  });

  it("cannot be steered off github.com, or into a query, by a name", () => {
    const names = [
      "acme-corp/a b?c=d#e",
      "//evil.example/x",
      "@evil.example",
      "..\\..\\evil.example",
      "../../../settings/tokens",
      "evil.example:443/x",
      "%2e%2e/%2f%2fevil.example",
    ];
    const crafted: Report = {
      ...report,
      starred: names.map((name) => ({ ...((report.starred ?? [])[0] as Star), repo: name })),
    };
    const links = anchors(render("starred", crafted, "table"));
    expect(links).toHaveLength(names.length);
    for (const a of links) {
      const url = new URL(a.getAttribute("href") ?? "");
      expect(url.origin, a.textContent ?? "").toBe("https://github.com");
      expect(url.search).toBe("");
      expect(url.hash).toBe("");
      expect(url.username).toBe("");
    }
    expect(links[0]?.getAttribute("href")).toBe("https://github.com/acme-corp/a%20b%3Fc%3Dd%23e");
  });

  it("links the website and social accounts through safeUrl, with the typed text as the label", () => {
    const pane = render("summary", { ...report, profile: { ...report.profile!, blog: "target.example.com/about me" } }, "table");
    const site = anchors(pane).find((a) => a.textContent === "target.example.com/about me");
    expect(site?.getAttribute("href")).toBe("https://target.example.com/about%20me");
    expect(anchors(pane).find((a) => a.textContent === "mastodon")?.getAttribute("href")).toBe(
      "https://social.example.com/@target",
    );
  });

  it.each([
    "javascript:alert(1)",
    "JaVaScRiPt:alert(1)",
    "java\tscript:alert(1)",
    "\u0001javascript:alert(1)",
    "data:text/html,<script>alert(1)</script>",
    "vbscript:msgbox(1)",
    "file:///etc/passwd",
    "localhost",
  ])("shows a website of %j as text, not as a link", (blog) => {
    const hostile: Report = {
      ...report,
      profile: { ...report.profile!, blog },
      social: [{ provider: "generic", url: blog }],
    };
    const pane = render("summary", hostile, "table");
    expect(anchors(pane)).toHaveLength(0);
    // Still shown, so the reader sees what the account typed.
    expect(pane.textContent).toContain(blog.trim());
    expect(pane.textContent).toContain("generic");
  });
});

/* --------------------------------------------------- hostile account text --- */

/**
 * Closes a double quoted attribute, opens three kinds of element, closes a
 * single quoted attribute, and ends with text that is already escaped. If the
 * last part reaches the reader as "<b>" the page has unescaped it for them.
 */
const BREAKOUT = `"><img src=x onerror=alert(1)><script>alert(1)</script>'><svg/onload=alert(1)>&lt;b&gt;`;
const HARMLESS = " plain words";

const REFUSED_ADDRESSES = [
  "javascript:alert(1)",
  "JaVaScRiPt:alert(1)",
  "java\tscript:alert(1)",
  "\u0001javascript:alert(1)",
  "data:text/html,",
  " vbscript:msgbox(1)",
];
let rotation = 0;

/** Attack text in every field, and addresses with a scheme that must not be linked. */
const ATTACK: Pen = {
  text: (field) => `${field}${BREAKOUT}`,
  url: (field) => `${REFUSED_ADDRESSES[rotation++ % REFUSED_ADDRESSES.length] ?? ""}//${field}${BREAKOUT}`,
  time: (plain) => plain,
};

/** The same report with nothing in it that could be markup. */
const ATTACK_TWIN: Pen = {
  text: (field) => `${field}${HARMLESS}`,
  url: (field) => `javascript:void(0)//${field}${HARMLESS}`,
  time: (plain) => plain,
};

/** Attack text in every field, inside addresses that do get linked. */
const LINKED_ATTACK: Pen = {
  text: ATTACK.text,
  url: (field) =>
    field === "profile.blog"
      ? // A quote is legal in a host name, so this one survives safeUrl intact.
        'https://x"onmouseover="alert(1)".example.com/'
      : `https://example.com/${field}?q=${BREAKOUT}#${BREAKOUT}`,
  time: (plain) => plain,
};

const LINKED_TWIN: Pen = {
  text: ATTACK_TWIN.text,
  url: (field) => (field === "profile.blog" ? "https://xplain.example.com/" : `https://example.com/${field}?q=plain#words`),
  time: (plain) => plain,
};

const TIME_ATTACKS = ["<img src=x onerror=alert(1)>", "<script>alert(1)</script>", "onerror=a>", '"><svg/onload=alert(1)>'];

/** As ATTACK, and every timestamp is attack text too. */
const TIMESTAMP_ATTACK: Pen = {
  text: ATTACK.text,
  url: ATTACK_TWIN.url,
  time: () => TIME_ATTACKS[rotation++ % TIME_ATTACKS.length] ?? "",
};

const TIMESTAMP_TWIN: Pen = {
  text: ATTACK_TWIN.text,
  url: ATTACK_TWIN.url,
  time: () => "plain words, not a timestamp",
};

interface Tag {
  name: string;
  /** The attribute text with every quoted value blanked: names and syntax only. */
  bare: string;
}

/**
 * Every tag in a piece of markup, found by pattern and by no HTML parser, so
 * this reading cannot share a blind spot with the parser used further down.
 * A quoted attribute value is taken whole, as a browser takes it.
 */
function tagsOf(html: string): Tag[] {
  return [...html.matchAll(/<(\/?[a-zA-Z][^\s/>]*)((?:"[^"]*"|[^">])*)>/g)].map((m) => ({
    name: (m[1] ?? "").toLowerCase(),
    bare: (m[2] ?? "").replace(/"[^"]*"/g, '""'),
  }));
}

/** Attributes whose value is allowed to carry account text. */
const TEXT_ATTRIBUTES = new Set(["href", "data-tip-value", "data-tip-label", "aria-label"]);

/**
 * The element tree as the parser built it: one line per element with its
 * depth, tag and attributes. Account text may fill a text node or one of the
 * attributes above. It must never add an element, add an attribute, or change
 * a class, a style or an id.
 */
function shape(root: Element): string[] {
  const out: string[] = [];
  const walk = (node: Element, depth: number): void => {
    for (const child of Array.from(node.children)) {
      const attrs = Array.from(child.attributes)
        .map((a) => (TEXT_ATTRIBUTES.has(a.name) ? a.name : `${a.name}=${a.value}`))
        .sort();
      out.push(`${depth} ${child.tagName.toLowerCase()} ${attrs.join(" ")}`);
      walk(child, depth + 1);
    }
  };
  walk(root, 0);
  return out;
}

function expectInert(html: string, twin: string): void {
  // 1. The plain reading of the task: none of the payload's tags is live.
  expect(html).not.toMatch(/<script/i);
  expect(html).not.toMatch(/<img/i);
  expect(html).not.toMatch(/<svg/i);

  // 2. By pattern. The attack must not add, remove or alter a single tag
  //    compared with harmless text in the same fields.
  const tags = tagsOf(html);
  expect(tags.length).toBeGreaterThan(0);
  expect(tags).toEqual(tagsOf(twin));
  for (const tag of tags) {
    // No event handler attribute, and every attribute value double quoted,
    // which is what makes escaping five characters enough.
    expect(tag.bare, tag.name).not.toMatch(/(^|[\s"])on[a-z]+\s*=/i);
    expect(tag.bare, tag.name).not.toMatch(/=(?!"")/);
    expect(tag.bare, tag.name).not.toContain("'");
  }

  // 3. By parser. The same claim, checked on the tree a DOM builds.
  const tree = mount(html);
  expect(shape(tree)).toEqual(shape(mount(twin)));
  expect(all(tree, "script, img, svg, iframe, object, embed, style, base, form")).toHaveLength(0);
  for (const el of all(tree, "*")) {
    for (const attr of Array.from(el.attributes)) expect(attr.name).not.toMatch(/^on/i);
  }
  for (const a of all(tree, "a")) expect(a.getAttribute("href")).toMatch(/^https?:\/\//);
}

describe("the inertness check itself", () => {
  // A check that cannot fail proves nothing. It is handed one harmless render
  // and then the same render with a leak cut into it by hand, one leak per
  // way a renderer can go wrong, and it has to reject every one of them.
  const twin = renderSection("orgs", build(ATTACK_TWIN), "table");

  it("accepts a harmless render", () => {
    expect(() => expectInert(twin, twin)).not.toThrow();
  });

  const leaks: Array<[what: string, cut: (html: string) => string]> = [
    ["the attack text left unescaped", (html) => html.replaceAll(HARMLESS, BREAKOUT)],
    ["one harmless looking element made from account text", (html) => html.replace(HARMLESS, "<b>bold</b>")],
    ["an event handler on an element the page wrote", (html) => html.replace("<td", '<td onclick="alert(1)"')],
    ["an attribute value closed early", (html) => html.replace('class="link"', 'class="link" title="" onfocus="alert(1)"')],
    ["an attribute value with no quotes", (html) => html.replace('<table class="ledger"', "<table class=ledger")],
    ["a single quoted attribute value", (html) => html.replace('<table class="ledger"', "<table class='ledger'")],
    ["a class that account text reached", (html) => html.replace('class="link"', 'class="link fixed inset-0"')],
    ["a script address in a link", (html) => html.replace(/href="[^"]*"/, 'href="javascript:alert(1)"')],
  ];

  it.each(leaks)("rejects %s", (_what, cut) => {
    const leaky = cut(twin);
    expect(leaky).not.toBe(twin);
    expect(() => expectInert(leaky, twin)).toThrow();
  });
});

describe("text a scanned account controls stays text", () => {
  const cases = KEYS.flatMap((key) => LAYOUTS.map((layout) => [key, layout] as const));

  describe("attack text in every field, addresses with a refused scheme", () => {
    const attack = build(ATTACK);
    const twin = build(ATTACK_TWIN);

    it.each(cases)("%s as %s", (key, layout) => {
      expectInert(renderSection(key, attack, layout), renderSection(key, twin, layout));
    });

    it("links nothing but GitHub, since every address the account supplied was refused", () => {
      let seen = 0;
      for (const key of KEYS) {
        for (const a of all(render(key, attack, "table"), "a")) {
          seen++;
          expect(new URL(a.getAttribute("href") ?? "").origin).toBe("https://github.com");
        }
      }
      expect(seen).toBeGreaterThan(10);
    });

    // What the reader must be able to read back, character for character.
    // Lower case throughout: the page capitalises some labels.
    const shown: Record<string, string[]> = {
      summary: ["profile.name", "profile.company", "profile.location", "profile.bio", "profile.email", "social.provider", "stat.label", "stat.note", "stat.text"],
      advisories: ["advisory.ghsa", "advisory2.ghsa", "advisory.severity", "advisory.cve", "advisory.role"],
      relations: ["relation.login", "relation.name", "relation.strength"],
      orgs: ["org.login", "org.name"],
      repos: ["repo.name", "repo.relation", "repo.language"],
      commits: ["commit.repo", "commit.email", "commit.message"],
      prs: ["pr.repo", "pr.title", "pr.state"],
      releases: ["release.repo", "release.tag", "release.name"],
      starred: ["star.repo", "star.language"],
      activity: ["activity.kind", "activity.detail", "activity.repo"],
      emails: ["email.address", "email.name", "email.source"],
      identities: ["identity.login", "identity.pivot", "identity.via"],
      keys: ["key.kind", "key.algorithm", "key.fingerprint", "key.email"],
      warnings: ["warning.collector", "warning.message"],
    };

    it.each(cases)("%s as %s shows the attack text exactly as it was typed", (key, layout) => {
      const text = (render(key, attack, layout).textContent ?? "").toLowerCase();
      for (const field of shown[key] ?? []) {
        // Escaped once and only once: twice would show "&lt;" to the reader,
        // and not at all is the injection the other tests look for.
        expect(text, field).toContain(`${field}${BREAKOUT}`.toLowerCase());
      }
    });

    it("keeps the attack text inert in the charts drawn from it", () => {
      const html = renderSection("repos", attack, "table");
      expect(all(mount(html), "figure")).toHaveLength(1);
      expect(html).toContain(`data-tip-label="repo.language&quot;&gt;&lt;img src=x onerror=alert(1)&gt;`);
      expect(all(render("summary", attack, "table"), "figure")).toHaveLength(1);
    });
  });

  describe("attack text inside addresses that are linked", () => {
    const attack = build(LINKED_ATTACK);
    const twin = build(LINKED_TWIN);

    it.each(cases)("%s as %s", (key, layout) => {
      expectInert(renderSection(key, attack, layout), renderSection(key, twin, layout));
    });

    it("links only to the hosts the addresses name", () => {
      const hosts = new Set<string>();
      for (const key of KEYS) {
        for (const a of all(render(key, attack, "table"), "a")) hosts.add(new URL(a.getAttribute("href") ?? "").hostname);
      }
      expect([...hosts].sort()).toEqual(['x"onmouseover="alert(1)".example.com', "example.com", "github.com"].sort());
    });

    it("escapes the quote that a host name is allowed to contain", () => {
      const html = renderSection("summary", attack, "table");
      expect(html).toContain('href="https://x&quot;onmouseover=&quot;alert(1)&quot;.example.com/"');
      const site = all(mount(html), "a").find((a) => (a.textContent ?? "").startsWith("https://x"));
      expect(site?.getAttribute("onmouseover")).toBeNull();
      expect(Array.from(site?.attributes ?? []).map((a) => a.name).sort()).toEqual(["class", "href", "rel", "target"]);
    });
  });

  describe("attack text in the timestamp fields as well", () => {
    const attack = build(TIMESTAMP_ATTACK);
    const twin = build(TIMESTAMP_TWIN);

    // BUG: views.ts activity() writes day(first.at) and day(last.at) into the
    // heading note, and heading() puts the note into the page unescaped. day()
    // returns the first ten characters of whatever it is given, so an `at` of
    // "<img src=x onerror=alert(1)>" becomes a live <img src=x element, and
    // "<img src=x" in the oldest event with "onerror=a>" in the newest becomes
    // one element with an onerror attribute. Every other date in the page goes
    // through code(), which escapes. Go writes `at` from a time.Time, so today
    // this takes a report that did not come from the server unchanged.
    const broken = new Set<string>();

    for (const [key, layout] of cases) {
      const run = broken.has(key) ? it.skip : it;
      run(`${broken.has(key) ? "BUG: " : ""}${key} as ${layout}`, () => {
        expectInert(renderSection(key, attack, layout), renderSection(key, twin, layout));
      });
    }
  });
});
