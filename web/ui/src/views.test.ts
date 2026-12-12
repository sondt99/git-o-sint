// @vitest-environment happy-dom
import { describe, expect, it } from "vitest";
import { SECTIONS, renderRepoHistory, renderSection, sectionByKey } from "./views";
import type { Layout } from "./views";
import type {
  Access,
  CodeMention,
  Commit,
  Issue,
  Package,
  Presence,
  Provenance,
  Relation,
  RepoHistory,
  Report,
  SigningKey,
  Snapshot,
  Star,
  StarList,
  UnlinkedAuthor,
  WebMention,
} from "./types";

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
    issues: [
      {
        // Somebody else's issue: its repository, title, state and the person
        // who opened it are all their text.
        role: "commented",
        repo: t("issue.repo", "acme-corp/platform"),
        number: 44,
        title: t("issue.title", "The loader drops the last plugin"),
        author: t("issue.author", "a-friend"),
        state: t("issue.state", "open"),
        comments: 6,
        created_at: pen.time("2024-04-10T08:00:00Z"),
        updated_at: pen.time("2024-04-12T08:00:00Z"),
        url: pen.url("issue.url", "https://github.com/acme-corp/platform/issues/44"),
        _prov: prov("GET /search/issues"),
      },
      {
        role: "opened",
        repo: "target/widget",
        number: 9,
        title: "Document the retry",
        author: target,
        state: "closed",
        created_at: pen.time("2024-01-05T08:00:00Z"),
        updated_at: pen.time("2024-01-20T08:00:00Z"),
        url: "https://github.com/target/widget/issues/9",
        _prov: prov("GET /search/issues"),
      },
      {
        // The newer of the two it opened, listed after the older one.
        role: t("issue.role", "opened") as "opened",
        repo: "acme-corp/platform",
        number: 51,
        author: target,
        created_at: pen.time("2024-05-01T08:00:00Z"),
        updated_at: pen.time("2024-05-03T08:00:00Z"),
        url: "https://github.com/acme-corp/platform/issues/51",
        _prov: prov("GET /search/issues"),
      },
    ],
    extras: {
      pronouns: t("extras.pronouns", "they/them"),
      status: t("extras.status", "Shipping widgets"),
      flags: [t("extras.flag", "Campus Expert")],
      pinned: [t("extras.pinned", "target/widget"), "notes.md"],
      sponsors: 0,
      sponsoring: [t("extras.sponsoring", "a-friend"), "acme-corp"],
      sponsoring_total: 5,
      watching: 14,
      _prov: prov("POST /graphql"),
    },
    elsewhere: [
      {
        // The weakest tie is listed first and claims to be verified, so the
        // page has to do both the ordering and the marking itself.
        platform: "gitlab",
        handle: "target",
        url: pen.url("presence3.url", "https://gitlab.example.com/target"),
        basis: "same_name",
        via: "gitlab",
        _prov: prov("gitlab.example.com/api/v4/users"),
      },
      {
        platform: t("presence.platform", "website"),
        url: pen.url("presence.url", "https://target.example.com/"),
        detail: t("presence.detail", "Linked from the profile README"),
        basis: t("presence.basis", "declared") as "declared",
        via: t("presence.via", "profile readme"),
        _prov: prov("profile readme"),
      },
      {
        platform: "keybase",
        handle: t("presence.handle", "target_kb"),
        name: t("presence.name", "Target Account"),
        url: pen.url("presence2.url", "https://keybase.example.com/target_kb"),
        basis: "proof",
        via: "keybase",
        _prov: prov("keybase.example.com/lookup"),
      },
      { platform: "npm", handle: "target-npm", basis: "packages", via: "npm registry", _prov: prov("npm registry") },
    ],
    packages: [
      {
        registry: t("package.registry", "npm"),
        name: t("package.name", "widget-loader"),
        version: t("package.version", "2.1.0"),
        description: t("package.description", "Loads widgets on demand"),
        url: pen.url("package.url", "https://registry.example.com/package/widget-loader"),
        repo: t("package.repo", "target/widget"),
        publisher: t("package.publisher", "target-npm"),
        maintainers: [t("package.maintainer", "target-npm"), "a-friend-npm"],
        downloads: 5400,
        updated_at: pen.time("2024-05-11T08:00:00Z"),
        _prov: prov("npm registry"),
      },
      {
        // Tied by the account that publishes it: no repository is named.
        registry: "crates.io",
        name: "gadget",
        url: pen.url("package2.url", "https://crates.example.com/crates/gadget"),
        updated_at: ZERO_TIME,
        _prov: prov("crates.io", "inferred"),
      },
    ],
    removed_commits: [
      {
        repo: t("removed.repo", "target/widget"),
        ref: t("removed.ref", "main"),
        // As with the commits above: attack text inside the eight characters
        // of the id the page keeps.
        sha: t("", "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432"),
        replaced_by: t("removed.replaced", "0123456789abcdef0123456789abcdef01234567"),
        message: `${t("removed.message", "Add the deploy settings")}\n\nA longer body.`,
        author_name: t("removed.author", "Target Account"),
        author_login: t("removed.login", "target"),
        author_email: t("removed.email", "user@example.com"),
        authored_at: pen.time("2024-05-01T08:00:00Z"),
        removed_at: pen.time("2024-05-02T08:00:00Z"),
        url: pen.url("removed.url", "https://github.com/target/widget/commit/9f8e7d6c5b4a39281706f5e4d3c2b1a098765432"),
        _prov: prov("GET /repos/{owner}/{repo}/commits/{sha}"),
      },
      {
        // Somebody else's commit, removed later than the one above.
        repo: "acme-corp/platform",
        ref: "release",
        sha: "1".repeat(40),
        author_name: "A Friend",
        authored_at: pen.time("2024-05-20T08:00:00Z"),
        removed_at: pen.time("2024-05-21T08:00:00Z"),
        url: `https://github.com/acme-corp/platform/commit/${"1".repeat(40)}`,
        _prov: prov("GET /repos/{owner}/{repo}/commits/{sha}"),
      },
    ],
    snapshots: [
      {
        // Older than the account itself: the page then was somebody else's.
        at: pen.time("2012-02-03T00:00:00Z"),
        url: pen.url("snapshot2.url", "https://archive.example.com/web/2012/https://github.com/target"),
        name: t("snapshot2.name", "An Earlier Holder"),
        _prov: prov("web archive", "inferred"),
      },
      {
        at: pen.time("2021-06-01T00:00:00Z"),
        url: pen.url("snapshot.url", "https://archive.example.com/web/2021/https://github.com/target"),
        name: t("snapshot.name", "Target Account"),
        _prov: prov("web archive"),
      },
    ],
    web_mentions: [
      {
        // No title was read, so the address is all there is to show.
        site: "hackernews",
        url: pen.url("web2.url", "https://news.example.com/item?id=2"),
        created_at: pen.time("2023-02-01T08:00:00Z"),
        _prov: prov("news.example.com/search"),
      },
      {
        // Every part of this is text from another site: the title, the
        // address it links to, and the name of whoever posted it.
        site: t("web.site", "hackernews"),
        title: t("web.title", "Show: a widget loader"),
        url: pen.url("web.url", "https://news.example.com/item?id=1"),
        link: pen.url("web.link", "https://github.com/target/widget"),
        author: t("web.author", "someone"),
        points: 120,
        comments: 45,
        created_at: pen.time("2024-03-01T08:00:00Z"),
        _prov: prov("news.example.com/search"),
      },
    ],
    access: [
      {
        // The finding: a standing of collaborator on an organization that
        // does not show the account as a member.
        repo: t("access.repo", "acme-corp/platform"),
        owner: t("access.owner", "acme-corp"),
        standing: "collaborator",
        threads: 31,
        first_seen: pen.time("2021-03-04T10:00:00Z"),
        last_seen: pen.time("2024-05-01T10:00:00Z"),
        org_public: false,
        _prov: prov("GET /search/issues?q=author:target"),
      },
      {
        // A membership the account shows publicly.
        repo: "acme-corp/tools",
        owner: "acme-corp",
        standing: "member",
        threads: 4,
        first_seen: pen.time("2022-01-04T10:00:00Z"),
        last_seen: pen.time("2023-01-04T10:00:00Z"),
        org_public: true,
        _prov: prov("GET /search/issues?q=author:target"),
      },
      {
        // The owner is not an organization, so there is no member list to
        // be in. The standing is written by the pen: a standing this page
        // does not know has to read as a lead and not as a finding.
        repo: "target/widget",
        owner: target,
        standing: t("access.standing", "owner"),
        threads: 9,
        first_seen: pen.time("2019-02-01T10:00:00Z"),
        last_seen: pen.time("2024-04-01T10:00:00Z"),
        _prov: prov("GET /search/issues?q=author:target"),
      },
    ],
    unlinked_authors: [
      {
        // Taken for the account, so the address is shown and the row leads.
        repo: t("unlinked.repo", "target/widget"),
        name: t("unlinked.name", "Target Account"),
        email: t("unlinked.email", "user@example.com"),
        commits: 42,
        match: "address",
        _prov: prov("GET /repos/{owner}/{repo}/contributors?anon=1", "inferred"),
      },
      {
        // Nothing ties it to the account: a name and a count, no address.
        repo: "target/gadget",
        name: t("unlinked2.name", "A Friend"),
        commits: 3,
        _prov: prov("GET /repos/{owner}/{repo}/contributors?anon=1"),
      },
      {
        // The name was an address, so it was dropped with the address.
        repo: "target/gadget",
        commits: 1,
        _prov: prov("GET /repos/{owner}/{repo}/contributors?anon=1"),
      },
    ],
    signing_keys: [
      {
        // Signed with and no longer shown: the lead of this section.
        kind: "pgp",
        key: t("signing.key", "3AA5C34371567BD2"),
        commits: 120,
        first_used: pen.time("2019-02-01T10:00:00Z"),
        last_used: pen.time("2021-02-01T10:00:00Z"),
        listed: false,
        _prov: prov("commit signatures"),
      },
      {
        kind: "ssh",
        key: "SHA256:0a1b2c3d4e5f60718293a4b5c6d7e8f9",
        commits: 18,
        first_used: pen.time("2023-02-01T10:00:00Z"),
        last_used: pen.time("2024-05-01T10:00:00Z"),
        listed: true,
        _prov: prov("commit signatures"),
      },
      {
        // GitHub's own key: never the account's to list, so `listed` is
        // absent and must not read as "could not be checked".
        kind: "web",
        key: "4AEE18F83AFDEB23",
        commits: 7,
        first_used: pen.time("2022-02-01T10:00:00Z"),
        last_used: pen.time("2022-03-01T10:00:00Z"),
        _prov: prov("commit signatures"),
      },
      {
        // A kind written by the pen, with nothing known about the listing.
        kind: t("signing.kind", "x509"),
        key: t("signing2.key", "C=GB, O=Acme"),
        commits: 2,
        first_used: pen.time("2020-02-01T10:00:00Z"),
        last_used: pen.time("2020-03-01T10:00:00Z"),
        _prov: prov("commit signatures"),
      },
    ],
    // One day a month over two and a half years: enough for a chart of
    // months and for a row per year, without a fixture of a thousand days.
    calendar: Array.from({ length: 30 }, (_, i) => ({
      date: pen.time(`${2022 + Math.floor(i / 12)}-${String((i % 12) + 1).padStart(2, "0")}-15`),
      count: i % 7,
    })),
    circle: {
      following_total: 61,
      following_read: 61,
      followers_total: 120,
      // Read in part: the counts below cover the newest of the list only.
      followers_read: 35,
      following_locations: [
        { value: t("circle.location", "Somewhere"), count: 12 },
        { value: "Elsewhere", count: 4 },
      ],
      following_companies: [{ value: t("circle.company", "@acme-corp"), count: 9 }],
      follower_locations: [{ value: "Elsewhere", count: 6 }],
      follower_companies: [{ value: "Acme Corporation", count: 3 }],
      _prov: prov("POST /graphql following", "inferred"),
    },
    deployments: [
      {
        repo: t("deployment.repo", "target/widget"),
        environment: t("deployment.environment", "production"),
        host: t("deployment.host", "widget.example.com"),
        by: t("deployment.by", "a-deploy-app"),
        count: 46,
        last_at: pen.time("2024-05-28T08:00:00Z"),
        _prov: prov("GET /repos/{owner}/{repo}/deployments"),
      },
      {
        // Nothing says where it was served: the row is an environment and
        // a count, and claims no host.
        repo: "target/gadget",
        environment: "preview",
        count: 2,
        last_at: pen.time("2023-01-02T08:00:00Z"),
        _prov: prov("GET /repos/{owner}/{repo}/deployments", "inferred"),
      },
    ],
    star_lists: [
      {
        name: t("starlist.name", "Widgets to read"),
        slug: t("starlist.slug", "widgets-to-read"),
        url: pen.url("starlist.url", "https://github.com/stars/target/lists/widgets-to-read"),
        description: t("starlist.description", "Things worth a second look"),
        repos: 14,
        _prov: prov("GET /{login}?tab=stars"),
      },
      {
        // No description and no count: the list has a name and nothing else.
        name: "Unsorted",
        slug: "unsorted",
        url: pen.url("starlist2.url", "https://github.com/stars/target/lists/unsorted"),
        _prov: prov("GET /{login}?tab=stars"),
      },
    ],
    code_mentions: [
      {
        repo: t("code.repo", "acme-corp/platform"),
        owner: t("code.owner", "acme-corp"),
        path: t("code.path", ".github/CODEOWNERS"),
        url: pen.url("code.url", "https://github.com/acme-corp/platform/blob/HEAD/.github/CODEOWNERS"),
        kind: "codeowners",
        excerpt: t("code.excerpt", "/loader/ @target"),
        _prov: prov("GET /search/code"),
      },
      {
        repo: "a-friend/notes",
        owner: "a-friend",
        path: "AUTHORS",
        url: pen.url("code2.url", "https://github.com/a-friend/notes/blob/HEAD/AUTHORS"),
        kind: "address",
        excerpt: t("code2.excerpt", "Target Account <user@example.com>"),
        _prov: prov("GET /search/code", "inferred"),
      },
      {
        // No passage came back, so nothing was checked and it is a lead.
        repo: "a-friend/notes",
        owner: "a-friend",
        path: "MAINTAINERS.md",
        url: pen.url("code3.url", "https://github.com/a-friend/notes/blob/HEAD/MAINTAINERS.md"),
        kind: "login",
        _prov: prov("GET /search/code", "inferred"),
      },
      {
        // A kind written by the pen: one this page has no meaning for.
        repo: "a-friend/notes",
        owner: "a-friend",
        path: "vendor/widget/README.md",
        url: pen.url("code4.url", "https://github.com/a-friend/notes/blob/HEAD/vendor/widget/README.md"),
        kind: t("code.kind", "readme"),
        _prov: prov("GET /search/code", "inferred"),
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
  code: 4,
  web: 2,
  relations: 3,
  circle: 5,
  orgs: 2,
  access: 3,
  repos: 5,
  deployments: 2,
  packages: 2,
  contributions: 3,
  calendar: 30,
  commits: 6,
  signing: 4,
  unlinked: 3,
  removed: 2,
  prs: 2,
  issues: 3,
  discussions: 2,
  releases: 2,
  starred: 9,
  starlists: 2,
  activity: 3,
  emails: 2,
  identities: 2,
  elsewhere: 4,
  snapshots: 2,
  keys: 2,
  warnings: 2,
};

/**
 * Sections that draw a row per something other than a record of the list
 * they are counted by. The summary lists the scan's own counters; the
 * calendar is counted in days and lists a row per year.
 */
const ROWS: Record<string, number> = { summary: 3, calendar: 3 };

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
      "Named in code",
      "On the web",
      "Relationships",
      "Circle",
      "Organizations",
      "Access",
      "Repositories",
      "Deployments",
      "Packages",
      "Contributions",
      "Calendar",
      "Commits",
      "Signing keys",
      "Unlinked authors",
      "Removed commits",
      "Pull requests",
      "Issues",
      "Discussions",
      "Releases",
      "Starred",
      "Star lists",
      "Recent activity",
      "Email addresses",
      "Other accounts",
      "Elsewhere",
      "Archived profile",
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
      issues: [],
      elsewhere: [],
      packages: [],
      removed_commits: [],
      snapshots: [],
      web_mentions: [],
      access: [],
      unlinked_authors: [],
      signing_keys: [],
      calendar: [],
      deployments: [],
      star_lists: [],
      code_mentions: [],
      // A circle that was read and found nothing to tally is still a circle,
      // and must count as nothing rather than as one row.
      circle: {
        following_total: 0,
        following_read: 0,
        followers_total: 0,
        followers_read: 0,
        _prov: { source: "POST /graphql following", fetched_at: "2024-06-01T08:00:00Z", confidence: "inferred" },
      },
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
    const reasons = all(pane, "p[data-nothing]");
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
    const expected = ROWS[key] ?? FULL_COUNTS[key];
    expect(all(pane, "[data-row]")).toHaveLength(expected ?? -1);
    expect(all(pane, "#pane-title")).toHaveLength(1);
    expect(all(pane, "p[data-nothing]")).toHaveLength(0);
    expect(html).not.toMatch(/undefined|NaN|Infinity/);
  });

  it("draws the charts that have enough data behind them", () => {
    expect(all(render("summary", report, "table"), "figure")).toHaveLength(1);
    expect(all(render("repos", report, "table"), "figure")).toHaveLength(1);
    expect(all(render("contributions", report, "table"), "figure")).toHaveLength(2);
    expect(all(render("starred", report, "table"), "figure")).toHaveLength(1);
    expect(all(render("calendar", report, "table"), "figure")).toHaveLength(1);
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

/* ----------------------------------- beyond GitHub's own record of it --- */

/** The values of one column of a section's table, by its heading, across every table in the pane. */
function columnOf(key: string, report: Report, label: string): string[] {
  const pane = render(key, report, "table");
  return all(pane, "table.ledger").flatMap((table) => {
    const at = all(table, "thead th").findIndex((th) => (th.textContent ?? "").trim() === label);
    return at < 0 ? [] : all(table, "tbody tr").map((tr) => shownText(all(tr, "td")[at] as Element));
  });
}

/** The summary's list of facts about the account, label to value. */
function factsOf(report: Report): Record<string, string> {
  const pane = render("summary", report, "table");
  const labels = all(pane, "dl > dt").map(shownText);
  const values = all(pane, "dl > dd").map(shownText);
  return Object.fromEntries(labels.map((label, i) => [label, values[i] ?? ""]));
}

describe("accounts elsewhere", () => {
  const report = build(PLAIN);
  const one = (report.elsewhere ?? [])[2] as Presence;
  const tied = (list: Array<Partial<Presence>>): Report => ({
    ...EMPTY,
    elsewhere: list.map((p, i) => ({ ...one, handle: `account-${i}`, ...p })),
  });

  it("puts the strongest tie first and says on every row what the tie rests on", () => {
    expect(columnOf("elsewhere", report, "Tie")).toEqual([
      "proved on both sides",
      "the account links to it",
      "publishes this account's packages",
      "Lead same name only: a lead to check, nothing ties the two",
    ]);
    // Every basis the Go model defines, handed over weakest first.
    const every = tied(
      ["same_name", "address", "packages", "declared", "github_login", "proof"].map((basis) => ({ basis: basis as Presence["basis"] })),
    );
    expect(columnOf("elsewhere", every, "Tie")).toEqual([
      "proved on both sides",
      "signs in with this GitHub account",
      "the account links to it",
      "publishes this account's packages",
      "registered to an address the account commits under",
      "Lead same name only: a lead to check, nothing ties the two",
    ]);
  });

  it("keeps the order the scan gave among rows on the same basis", () => {
    const same = tied([{ basis: "declared" }, { basis: "proof" }, { basis: "declared" }, { basis: "proof" }]);
    const names = all(render("elsewhere", same, "table"), "tbody tr td:first-child a").map((a) => a.textContent);
    expect(names).toEqual(["account-1", "account-3", "account-0", "account-2"]);
  });

  // Each of these claims to be verified. A row that rests on a shared name,
  // or on a basis this page has never heard of, is a lead whatever it says of
  // itself, and has to look like one.
  const leads: Array<[what: string, basis: string, words: string]> = [
    ["a shared name", "same_name", "same name only: a lead to check, nothing ties the two"],
    ["a basis this page does not know", "friend_of_a_friend", 'unrecognised basis "friend_of_a_friend": a lead to check'],
    ["a basis named after something every object has", "constructor", 'unrecognised basis "constructor": a lead to check'],
    ["no basis at all", "", "no basis recorded: a lead to check"],
  ];

  it.each(leads)("draws a row resting on %s as a lead, in both layouts, whatever its record claims", (_what, basis, words) => {
    const verified: Provenance = { source: "another service", fetched_at: "2024-06-01T08:00:00Z", confidence: "verified" };
    const claimed = tied([{ basis: basis as Presence["basis"], _prov: verified }, { basis: "proof", _prov: verified }]);

    const rows = all(render("elsewhere", claimed, "table"), "tbody tr");
    const [proof, lead] = [rows[0], rows[1]];
    expect(lead?.querySelector("td")?.className).toContain("mark-inferred");
    expect(lead?.querySelector("td")?.className).not.toContain("mark-verified");
    expect(lead?.querySelector("td")?.textContent).toContain("Inferred, not confirmed");
    expect(lead?.textContent).toContain("Lead");
    expect(lead?.textContent).toContain(words);
    expect(proof?.querySelector("td")?.className).toContain("mark-verified");
    expect(proof?.textContent).not.toContain("Lead");
    expect(proof?.textContent).not.toContain("Inferred");

    const entries = all(render("elsewhere", claimed, "entries"), "li.entry");
    expect(entries[1]?.className).toContain("mark-inferred");
    expect(entries[1]?.className).not.toContain("mark-verified");
    expect(entries[1]?.textContent).toContain("Lead");
    expect(entries[1]?.textContent).toContain(words);
    expect(entries[0]?.className).toContain("mark-verified");
    expect(entries[0]?.textContent).not.toContain("Lead");
  });

  it("still shows a row as inferred when its own record says so, without calling it a lead", () => {
    const unsure = tied([{ basis: "declared", _prov: { ...one._prov, confidence: "inferred" } }]);
    const row = all(render("elsewhere", unsure, "table"), "tbody tr")[0];
    expect(row?.querySelector("td")?.className).toContain("mark-inferred");
    expect(row?.textContent).not.toContain("Lead");
  });

  it("links a handle to the address the record gives and never to GitHub", () => {
    const pane = render("elsewhere", tied([{ handle: "octocat", url: "https://social.example.com/@octocat" }, { handle: "octocat", url: undefined }]), "table");
    const links = all(pane, "a").map((a) => [a.textContent, a.getAttribute("href")]);
    expect(links).toEqual([["octocat", "https://social.example.com/@octocat"]]);
    // The second row has no address: its handle is text.
    expect(all(pane, "tbody tr")[1]?.textContent).toContain("octocat");
  });

  it("shows an address it will not link, so the reader sees what the record holds", () => {
    const pane = render("elsewhere", tied([{ handle: "octocat", url: "javascript:alert(1)" }]), "table");
    expect(all(pane, "a")).toHaveLength(0);
    expect(pane.textContent).toContain("octocat");
    expect(pane.textContent).toContain("javascript:alert(1)");
  });
});

describe("removed commits", () => {
  const report = build(PLAIN);

  it("says what a removed commit is, and that it may have been pushed again", () => {
    const note = render("removed", report, "table").querySelector("header p")?.textContent ?? "";
    expect(note).toContain("These are commits a later push took out of a branch: a force push, an amend or a reset.");
    expect(note).toContain("One of them may have been rewritten and pushed again under another id");
    // Said for an empty list as well, where it matters most.
    expect(render("removed", EMPTY, "table").querySelector("header p")?.textContent).toContain("pushed again under another id");
  });

  it("lists the newest removal first and links the short id to the commit", () => {
    const pane = render("removed", report, "table");
    expect(columnOf("removed", report, "Removed")).toEqual(["2024-05-21", "2024-05-02"]);
    expect(columnOf("removed", report, "Written")).toEqual(["2024-05-20", "2024-05-01"]);
    const ids = all(pane, "tbody tr td:first-child a").map((a) => [a.textContent, a.getAttribute("href")]);
    expect(ids).toEqual([
      ["11111111", `https://github.com/acme-corp/platform/commit/${"1".repeat(40)}`],
      ["9f8e7d6c", "https://github.com/target/widget/commit/9f8e7d6c5b4a39281706f5e4d3c2b1a098765432"],
    ]);
  });

  it("shows the repository, the branch, the first line of the message and who wrote it", () => {
    expect(tableRecords(render("removed", report, "table"))[1]).toEqual(
      ["9f8e7d6c", "target/widget", "main", "Add the deploy settings", "Target Account target", "user@example.com", "2024-05-01", "2024-05-02"].sort(),
    );
    // The other commit is somebody else's: a name, no account, and no address.
    expect(columnOf("removed", report, "Author")).toEqual(["A Friend", "Target Account target"]);
    expect(columnOf("removed", report, "Author address")).toEqual(["", "user@example.com"]);
  });
});

describe("issues", () => {
  const report = build(PLAIN);
  const groups = (r: Report): Array<[string, string[]]> =>
    all(render("issues", r, "table"), "section").map((section) => [
      shownText(section.querySelector("h3") as Element),
      all(section, "tbody tr td:first-child a").map((a) => a.textContent ?? ""),
    ]);

  it("splits them by the part the account took, each group newest first", () => {
    expect(groups(report)).toEqual([
      ["Opened 2", ["acme-corp/platform#51", "target/widget#9"]],
      ["Commented in 1", ["acme-corp/platform#44"]],
    ]);
  });

  it("names who opened an issue only where that is somebody else", () => {
    const tables = all(render("issues", report, "table"), "table.ledger");
    expect(all(tables[0] as Element, "thead th").map((th) => th.textContent)).not.toContain("Opened by");
    expect(columnOf("issues", report, "Opened by")).toEqual(["a-friend"]);
  });

  it("shows no group that has nothing in it", () => {
    const opened: Report = { ...report, issues: (report.issues ?? []).filter((i) => i.role === "opened") };
    expect(groups(opened).map(([title]) => title)).toEqual(["Opened 2"]);
  });

  it("claims no part for an issue whose role it does not know", () => {
    const one = (report.issues ?? [])[0] as Issue;
    const odd: Report = { ...report, issues: [{ ...one, role: "assigned" as Issue["role"] }, ...(report.issues ?? []).slice(1)] };
    expect(groups(odd)).toEqual([
      ["Opened 2", ["acme-corp/platform#51", "target/widget#9"]],
      ["Part taken not recorded 1", ["acme-corp/platform#44"]],
    ]);
  });

  it("orders by when an issue was opened where its last activity was never recorded", () => {
    const one = (report.issues ?? [])[1] as Issue;
    const undated: Report = {
      ...EMPTY,
      issues: [
        { ...one, number: 1, created_at: "2022-01-01T00:00:00Z", updated_at: ZERO_TIME },
        { ...one, number: 2, created_at: "2023-01-01T00:00:00Z", updated_at: ZERO_TIME },
        { ...one, number: 3, created_at: "2021-01-01T00:00:00Z", updated_at: "2024-01-01T00:00:00Z" },
      ],
    };
    expect(groups(undated)).toEqual([["Opened 3", ["target/widget#3", "target/widget#2", "target/widget#1"]]]);
    expect(columnOf("issues", undated, "Last activity")).toEqual(["2024-01-01", "2023-01-01", "2022-01-01"]);
  });
});

describe("packages", () => {
  const report = build(PLAIN);

  it("lists them by registry, with the repository each is built from and its maintainers by name", () => {
    expect(columnOf("packages", report, "Registry")).toEqual(["crates.io", "npm"]);
    expect(columnOf("packages", report, "Built from")).toEqual(["tied by its publisher", "target/widget"]);
    expect(columnOf("packages", report, "Maintainers")).toEqual(["", "target-npm, a-friend-npm"]);
    const links = all(render("packages", report, "table"), "a").map((a) => [a.textContent, a.getAttribute("href")]);
    expect(links).toEqual([
      ["gadget", "https://crates.example.com/crates/gadget"],
      ["widget-loader", "https://registry.example.com/package/widget-loader"],
      ["target/widget", "https://github.com/target/widget"],
    ]);
  });

  it("never takes a registry account for a GitHub account", () => {
    const one = (report.packages ?? [])[0] as Package;
    const named: Report = { ...EMPTY, packages: [{ ...one, publisher: "octocat", maintainers: ["octocat", "a-friend"] }] };
    for (const layout of LAYOUTS) {
      const pane = render("packages", named, layout);
      expect(pane.textContent).toContain("octocat");
      expect(all(pane, "a").map((a) => a.getAttribute("href"))).toEqual([
        "https://registry.example.com/package/widget-loader",
        "https://github.com/target/widget",
      ]);
    }
  });
});

/* --------------------------- what GitHub says in passing --- */

const FULL = build(PLAIN);

/** The least a record can say about where it came from. */
const BARE_PROV: Provenance = { source: "", fetched_at: "", confidence: "verified" };

/** The text of each row of the one table a section drew, marks and labels left out. */
function rowTexts(key: string, report: Report, layout: Layout = "table"): string[] {
  const pane = render(key, report, layout);
  const rows = layout === "table" ? all(pane, "tbody tr") : all(pane, "li.entry");
  return rows.map(shownText);
}

describe("access", () => {
  const one = (FULL.access ?? [])[0] as Access;
  const given = (list: Array<Partial<Access>>): Report => ({
    ...EMPTY,
    access: list.map((a, i) => ({ ...one, repo: `acme-corp/repo-${i}`, standing: "member", org_public: true, ...a })),
  });

  it("leads with a collaborator row whose owner does not list the account", () => {
    // The hidden row has the fewest threads behind it and still leads: it is
    // the finding, and the rest are ordered by how much was read of them.
    const mixed = given([
      { repo: "acme-corp/listed", standing: "member", org_public: true, threads: 10 },
      { repo: "target/own", standing: "owner", org_public: undefined, threads: 5 },
      { repo: "acme-corp/hidden", standing: "collaborator", org_public: false, threads: 1 },
      { repo: "a-friend/notes", standing: "collaborator", org_public: undefined, threads: 20 },
    ]);
    expect(columnOf("access", mixed, "Repository")).toEqual([
      "acme-corp/hidden",
      "a-friend/notes",
      "acme-corp/listed",
      "target/own",
    ]);
  });

  // The whole point of the section: GitHub shows the same mark for an outside
  // collaborator and for a member who conceals the membership, so the page
  // must never settle it on GitHub's behalf.
  it.each(LAYOUTS)("never reads a collaborator row as a membership, as %s", (layout) => {
    const every = given(
      [false, true, undefined].map((org_public) => ({ standing: "collaborator", org_public })),
    );
    for (const row of rowTexts("access", every, layout)) {
      expect(row).toContain("has been given access here");
      expect(row).not.toMatch(/\bmember of\b|\bis a member\b|\bmembership\b/i);
    }
  });

  it("tells listed, not listed and not known apart", () => {
    const every = given([{ org_public: true }, { org_public: false }, { org_public: undefined }]);
    expect(columnOf("access", every, "Membership")).toEqual([
      "listed publicly",
      "not listed publicly",
      "not known",
    ]);
    // Only the one that is the finding is set apart by colour.
    const marked = all(render("access", every, "table"), "td .text-caution").map(shownText);
    expect(marked).toEqual(["not listed publicly"]);
  });

  it("says the dates are the threads' and not the access's", () => {
    const pane = render("access", FULL, "table");
    expect(pane.textContent).toContain(
      "the dates on a row are those of the threads that were read and not of when access was given",
    );
    expect(columnOf("access", FULL, "First seen")).toEqual(["2021-03-04", "2019-02-01", "2022-01-04"]);
  });

  it("draws a standing it does not know as a lead, and never as a finding", () => {
    const strange = given([{ standing: "benefactor" }, { standing: "" }]);
    const rows = all(render("access", strange, "table"), "tbody tr");
    expect(rows[0]?.textContent).toContain('Lead unrecognised standing "benefactor": a lead to check');
    expect(rows[1]?.textContent).toContain("Lead no standing recorded: a lead to check");
    for (const row of rows) expect(row.querySelector("td")?.className).toContain("mark-inferred");
    // A standing it does know keeps the mark its own record carries.
    expect(
      all(render("access", given([{ standing: "owner" }]), "table"), "tbody tr td")[0]?.className,
    ).toContain("mark-verified");
  });
});

describe("unlinked authors", () => {
  const one = (FULL.unlinked_authors ?? [])[0] as UnlinkedAuthor;
  const authors = (list: Array<Partial<UnlinkedAuthor>>): Report => ({
    ...EMPTY,
    // Verified by its own record, so that a row drawn as a lead was drawn so
    // by this page and not by the report.
    unlinked_authors: list.map((u) => ({
      ...one,
      match: undefined,
      email: undefined,
      _prov: { ...one._prov, confidence: "verified" as const },
      ...u,
    })),
  });

  it("says once that a name on a commit is free text anyone can write", () => {
    for (const report of [FULL, EMPTY]) {
      expect(render("unlinked", report, "table").querySelector("header p")?.textContent).toContain(
        "A name on a commit is free text that anyone can write",
      );
    }
  });

  it.each(LAYOUTS)("never shows an address on a row that ties to nothing, as %s", (layout) => {
    // A row carrying an address with no reason to: the server does not write
    // one, and if a report ever did, the address is still not this report's.
    const stray = authors([{ name: "A Friend", email: "a-friend@example.com", commits: 3 }]);
    const text = rowTexts("unlinked", stray, layout).join(" ");
    expect(text).toContain("A Friend");
    expect(text).toContain("3");
    expect(text).not.toContain("a-friend@example.com");
    expect(text).toContain("nothing ties this author to the account");
  });

  it("shows the address and why, as a lead, on a row taken for the account", () => {
    const taken = authors([
      { name: "A Friend", commits: 90 },
      { name: "Target Account", email: "user@example.com", commits: 2, match: "address" },
      { name: "Target Account", email: "other@example.com", commits: 1, match: "name" },
    ]);
    // A matched row leads, however few commits it has behind it.
    expect(columnOf("unlinked", taken, "Address")).toEqual(["user@example.com", "other@example.com", ""]);
    expect(columnOf("unlinked", taken, "Why")).toEqual([
      "Lead these commits carry an address this report already holds as this account's",
      "Lead these commits are in the account's own repository, under a name it commits under",
      "nothing ties this author to the account: somebody else, or unknown",
    ]);
    const marks = all(render("unlinked", taken, "table"), "tbody tr td:first-child").map((td) => td.className);
    expect(marks[0]).toContain("mark-inferred");
    expect(marks[2]).toContain("mark-verified");
  });

  it("says so rather than showing a blank when the name was dropped with the address", () => {
    expect(rowTexts("unlinked", authors([{ name: undefined, commits: 1 }]))[0]).toContain("name not recorded");
  });

  it("holds a reason it does not know to the same standard as one it does", () => {
    const strange = authors([{ match: "a-hunch", email: "user@example.com" }]);
    expect(rowTexts("unlinked", strange)[0]).toContain('Lead unrecognised reason "a-hunch": a lead to check');
  });
});

describe("signing keys", () => {
  const one = (FULL.signing_keys ?? [])[1] as SigningKey;
  const signed = (list: Array<Partial<SigningKey>>): Report => ({
    ...EMPTY,
    signing_keys: list.map((k, i) => ({ ...one, key: `key-${i}`, listed: undefined, ...k })),
  });

  it("tells listed, not listed and could not be checked apart", () => {
    const every = signed([{ listed: true }, { listed: false }, { listed: undefined }]);
    expect(columnOf("signing", every, "On the profile")).toEqual([
      // The one that leads comes first.
      "not listed on the profile now",
      "listed on the profile now",
      "could not be checked",
    ]);
  });

  it("marks a key the profile no longer lists as a lead and puts it first", () => {
    const every = signed([
      { key: "still-there", listed: true, commits: 900 },
      { key: "gone", listed: false, commits: 1 },
    ]);
    const rows = all(render("signing", every, "table"), "tbody tr");
    expect(rows[0]?.textContent).toContain("gone");
    expect(rows[0]?.textContent).toContain(
      "Lead signed with and no longer shown: rotated, removed, or never uploaded",
    );
    expect(rows[0]?.querySelector("td")?.className).toContain("mark-inferred");
    expect(rows[1]?.querySelector("td")?.className).toContain("mark-verified");
    expect(rows[1]?.textContent).not.toContain("Lead");
  });

  it("says GitHub's own key was committed in a browser, and never that it went unchecked", () => {
    const web = signed([{ kind: "web", key: "4AEE18F83AFDEB23" }]);
    const row = rowTexts("signing", web)[0] ?? "";
    expect(row).toContain("GitHub web flow");
    expect(row).toContain("not a key of this account's");
    expect(row).toContain("committed in a browser");
    expect(row).not.toContain("could not be checked");
  });

  it("shows a kind it does not know as the word the report used", () => {
    expect(rowTexts("signing", signed([{ kind: "sigstore" }]))[0]).toContain("sigstore");
  });

  it("never calls GitHub's own key a lead, whatever a report says of its listing", () => {
    // Nothing the server writes sets this, and if something ever did, the
    // key was still never the account's to rotate or to take down.
    const every = signed([
      { kind: "web", key: "github-web", listed: false, commits: 1 },
      { kind: "pgp", key: "gone", listed: false, commits: 1 },
    ]);
    const rows = all(render("signing", every, "table"), "tbody tr");
    expect(rows[0]?.textContent).toContain("gone");
    expect(rows[1]?.textContent).toContain("github-web");
    expect(rows[1]?.textContent).not.toContain("Lead");
    expect(rows[1]?.querySelector("td")?.className).toContain("mark-verified");
  });
});

describe("the calendar", () => {
  it("lists a row per year, with the days it holds and the busiest of them", () => {
    expect(columnOf("calendar", FULL, "Year")).toEqual(["2024", "2023", "2022"]);
    expect(columnOf("calendar", FULL, "Days read")).toEqual(["6", "12", "12"]);
    // One day a month, counts cycling 0 to 6: the first of each year is the
    // only day that can carry nothing at all.
    expect(columnOf("calendar", FULL, "Days with activity")).toEqual(["5", "10", "10"]);
    expect(columnOf("calendar", FULL, "On that day")).toEqual(["6", "6", "6"]);
  });

  it("says a day's count is activity and not a number of public commits", () => {
    for (const report of [FULL, EMPTY]) {
      expect(render("calendar", report, "table").querySelector("header p")?.textContent).toContain(
        "A day's count is activity and not a number of public commits",
      );
    }
  });

  it("leaves out a day whose date is not one, rather than drawing it", () => {
    const broken: Report = {
      ...EMPTY,
      calendar: [
        { date: "2024-02-30", count: 5 },
        { date: "2024-13-01", count: 5 },
        { date: "0001-01-01", count: 5 },
        { date: "not a date", count: 5 },
        { date: "2024-03-01", count: 4 },
      ],
    };
    expect(columnOf("calendar", broken, "Year")).toEqual(["2024"]);
    expect(columnOf("calendar", broken, "Days read")).toEqual(["1"]);
    expect(columnOf("calendar", broken, "Contributions")).toEqual(["4"]);
  });
});

describe("the circle", () => {
  it("puts the followed accounts first and says how much of each list was read", () => {
    const pane = render("circle", FULL, "table");
    expect(all(pane, "h3").map(shownText)).toEqual([
      "Where the accounts it follows say they are 2",
      "Who the accounts it follows say they work for 1",
      "Where its followers say they are 1",
      "Who its followers say they work for 1",
    ]);
    expect(all(pane, "section > p").map(shownText)).toEqual([
      "read 61 of 61 accounts this one follows",
      "read 61 of 61 accounts this one follows",
      "read 35 of 120 followers, so these counts cover part of that list and not all of it",
      "read 35 of 120 followers, so these counts cover part of that list and not all of it",
    ]);
  });

  it("marks only the lists that were read in part", () => {
    const marked = all(render("circle", FULL, "table"), "section > p.mark-blocked").map(shownText);
    expect(marked).toHaveLength(2);
    for (const line of marked) expect(line).toContain("cover part of that list");
  });

  it("shows the larger of GitHub's count and the number it handed over", () => {
    // GitHub's own count lags the list it then serves. A list read to its end
    // must never read as "read 61 of 40".
    const lagging: Report = {
      ...EMPTY,
      circle: {
        ...(FULL.circle as NonNullable<Report["circle"]>),
        following_total: 40,
        following_read: 61,
        follower_locations: [],
        follower_companies: [],
      },
    };
    const lines = all(render("circle", lagging, "table"), "section > p").map(shownText);
    expect(lines[0]).toBe("read 61 of 61 accounts this one follows");
    expect(all(render("circle", lagging, "table"), "p.mark-blocked")).toHaveLength(0);
  });

  it("is a lead on every line, whatever the record claims of itself", () => {
    const claimed: Report = {
      ...EMPTY,
      circle: {
        ...(FULL.circle as NonNullable<Report["circle"]>),
        _prov: { source: "POST /graphql following", fetched_at: "2024-06-01T08:00:00Z", confidence: "verified" },
      },
    };
    for (const report of [FULL, claimed]) {
      const cells = all(render("circle", report, "table"), "tbody tr td:first-child");
      expect(cells.length).toBeGreaterThan(0);
      for (const td of cells) expect(td.className).toContain("mark-inferred");
      for (const entry of all(render("circle", report, "entries"), "li.entry")) {
        expect(entry.className).toContain("mark-inferred");
      }
    }
    expect(render("circle", FULL, "table").querySelector("header p")?.textContent).toContain(
      "near spellings counted apart",
    );
  });
});

describe("deployments and star lists", () => {
  it("shows the host as data and never as a link, and says the address was not opened", () => {
    const pane = render("deployments", FULL, "table");
    expect(columnOf("deployments", FULL, "Served at")).toEqual(["widget.example.com", ""]);
    expect(all(pane, "a").map((a) => a.getAttribute("href"))).toEqual([
      "https://github.com/target/widget",
      "https://github.com/target/gadget",
    ]);
    expect(pane.querySelector("header p")?.textContent).toContain("the address was never opened");
  });

  it("lists the newest deployment first with who made it", () => {
    expect(columnOf("deployments", FULL, "Repository")).toEqual(["target/widget", "target/gadget"]);
    expect(columnOf("deployments", FULL, "Deployed by")).toEqual(["a-deploy-app", ""]);
  });

  it("links a star list by its name and says what the account called it", () => {
    const links = all(render("starlists", FULL, "table"), "a").map((a) => [a.textContent, a.getAttribute("href")]);
    expect(links).toEqual([
      ["Widgets to read", "https://github.com/stars/target/lists/widgets-to-read"],
      ["Unsorted", "https://github.com/stars/target/lists/unsorted"],
    ]);
    expect(columnOf("starlists", FULL, "Description")).toEqual(["Things worth a second look", ""]);
  });

  it("falls back to the slug when a list came back with no name", () => {
    const list = (FULL.star_lists ?? [])[0] as StarList;
    const unnamed: Report = { ...EMPTY, star_lists: [{ ...list, name: "" }] };
    expect(all(render("starlists", unnamed, "table"), "a")[0]?.textContent).toBe("widgets-to-read");
  });
});

describe("named in code", () => {
  const one = (FULL.code_mentions ?? [])[0] as CodeMention;
  const found = (list: Array<Partial<CodeMention>>): Report => ({
    ...EMPTY,
    code_mentions: list.map((m, i) => ({ ...one, path: `file-${i}`, ...m })),
  });

  it("groups the files by what was searched for, in the order the kinds are worth", () => {
    const groups = all(render("code", FULL, "table"), "section").map((section) => [
      shownText(section.querySelector("h3") as Element),
      shownText(section.querySelector("p") as Element),
    ]);
    expect(groups.map(([title]) => title)).toEqual([
      "Named in a CODEOWNERS file 1",
      "A file carrying one of its addresses 1",
      "Named in an authors or maintainers file 1",
      "Matched some other way 1",
    ]);
    expect(groups[0]?.[1]).toContain("a maintainer role the repository itself states");
    // The address group states the three readings and settles none of them.
    expect(groups[1]?.[1]).toContain("a credit in an authors file, a vendored copy of its work, or another account");
    expect(groups[1]?.[1]).toContain("the three look alike from here, and this settles none of them");
    expect(groups[2]?.[1]).toContain("can be somebody else of the same name");
  });

  it("sets the passage as data and never as markup", () => {
    const sneaky = found([{ excerpt: "<b>/loader/</b> @target", kind: "codeowners" }]);
    const cell = all(render("code", sneaky, "table"), "tbody tr td")[2];
    expect(cell?.querySelector("span.data")?.textContent).toBe("<b>/loader/</b> @target");
    expect(cell?.querySelector("b")).toBeNull();
  });

  it("cuts a passage long enough to bury the file it came from", () => {
    const long = found([{ excerpt: "x".repeat(900), kind: "codeowners" }]);
    expect(shownText(all(render("code", long, "table"), "tbody tr td")[2] as Element)).toBe("x".repeat(160));
  });

  it("lists a file matched some way it does not know, claiming nothing about why", () => {
    const strange = found([{ kind: "a-hunch", path: "README.md" }]);
    const pane = render("code", strange, "table");
    expect(shownText(pane.querySelector("h3") as Element)).toBe("Matched some other way 1");
    expect(pane.textContent).toContain("nothing is claimed about what the match means");
    expect(all(pane, "[data-row]")).toHaveLength(1);
  });
});

describe("the sections added for what GitHub says in passing", () => {
  const KEYS_ADDED = ["access", "unlinked", "signing", "calendar", "circle", "deployments", "starlists", "code"];

  /** One record in each new list, with nothing in it but what the type demands. */
  const BARE: Report = {
    ...EMPTY,
    access: [{ repo: "", owner: "", standing: "", threads: 0, first_seen: "", last_seen: "", _prov: BARE_PROV }],
    unlinked_authors: [{ repo: "", commits: 0, _prov: BARE_PROV }],
    signing_keys: [{ kind: "", key: "", commits: 0, first_used: "", last_used: "", _prov: BARE_PROV }],
    calendar: [{ date: "2024-01-01", count: 0 }],
    circle: {
      following_total: 0,
      following_read: 0,
      followers_total: 0,
      followers_read: 0,
      following_locations: [{ value: "", count: 0 }],
      _prov: BARE_PROV,
    },
    deployments: [{ repo: "", environment: "", count: 0, last_at: "", _prov: BARE_PROV }],
    star_lists: [{ name: "", slug: "", url: "", _prov: BARE_PROV }],
    code_mentions: [{ repo: "", owner: "", path: "", url: "", kind: "", _prov: BARE_PROV }],
  };

  const cases = KEYS_ADDED.flatMap((key) => LAYOUTS.map((layout) => [key, layout] as const));

  it.each(cases)("%s as %s draws a record missing every field it can do without", (key, layout) => {
    const html = renderSection(key, BARE, layout);
    expect(html).not.toMatch(/undefined|NaN|Infinity|\[object/);
    expect(all(mount(html), "[data-row]").length).toBeGreaterThan(0);
    expect(all(mount(html), "p[data-nothing]")).toHaveLength(0);
  });

  // A control character is not markup and is not escaped by escapeHtml, and a
  // field long enough to be a page of its own must not become one.
  const CONTROL = "\u0000\u0008\u001b[31m\u007f ";
  const HUGE = "x".repeat(20_000);

  it.each(cases)("%s as %s holds a control character and a very long value as text", (key, layout) => {
    const pen: Pen = { text: (field) => `${field}${CONTROL}${HUGE}`, url: PLAIN.url, time: PLAIN.time };
    const html = renderSection(key, build(pen), layout);
    expect(html).not.toMatch(/<script|<img|<svg|onerror|onload/i);
    const pane = mount(html);
    expect(all(pane, "script, img, svg, iframe, style")).toHaveLength(0);
    for (const el of all(pane, "*")) {
      for (const attr of Array.from(el.attributes)) expect(attr.name).not.toMatch(/^on/i);
    }
  });
});

describe("archived copies of the profile", () => {
  const report = build(PLAIN);

  it("lists the newest first, each linked by its date, with the name the page showed", () => {
    const pane = render("snapshots", report, "table");
    const dates = all(pane, "tbody tr td:first-child a").map((a) => [a.textContent, a.getAttribute("href")]);
    expect(dates).toEqual([
      ["2021-06-01", "https://archive.example.com/web/2021/https://github.com/target"],
      ["2012-02-03", "https://archive.example.com/web/2012/https://github.com/target"],
    ]);
    expect(columnOf("snapshots", report, "Name shown then")).toEqual(["Target Account", "An Earlier Holder"]);
  });

  it("marks a copy from before the account existed and says so in words, in both layouts", () => {
    const rows = all(render("snapshots", report, "table"), "tbody tr");
    expect(rows[0]?.querySelector("td")?.className).toContain("mark-verified");
    expect(rows[0]?.textContent).not.toContain("before this account existed");
    expect(rows[1]?.querySelector("td")?.className).toContain("mark-inferred");
    expect(rows[1]?.textContent).toContain("From before this account existed");

    const entries = all(render("snapshots", report, "entries"), "li.entry");
    expect(entries[0]?.className).toContain("mark-verified");
    expect(entries[1]?.className).toContain("mark-inferred");
    expect(entries[1]?.textContent).toContain("From before this account existed");
  });

  it("does not say when a copy is from if its date was never recorded", () => {
    const one = (report.snapshots ?? [])[1] as Snapshot;
    const pane = render("snapshots", { ...EMPTY, snapshots: [{ ...one, at: ZERO_TIME }] }, "table");
    expect(all(pane, "tbody tr td:first-child a").map((a) => a.textContent)).toEqual(["Undated copy"]);
  });
});

describe("pages on the web", () => {
  const report = build(PLAIN);

  it("lists the newest first, the title linked to the page and what it links to beside it", () => {
    const pane = render("web", report, "table");
    const links = all(pane, "a").map((a) => [a.textContent, a.getAttribute("href")]);
    expect(links).toEqual([
      ["Show: a widget loader", "https://news.example.com/item?id=1"],
      ["target/widget", "https://github.com/target/widget"],
      // With no title read, the address stands in for one.
      ["https://news.example.com/item?id=2", "https://news.example.com/item?id=2"],
    ]);
    expect(tableRecords(pane)[0]).toEqual(["Show: a widget loader", "hackernews", "target/widget", "someone", "120", "45", "2024-03-01"].sort());
  });

  it("never takes the person who posted a page for a GitHub account", () => {
    const one = (report.web_mentions ?? [])[1] as WebMention;
    for (const layout of LAYOUTS) {
      const pane = render("web", { ...EMPTY, web_mentions: [{ ...one, author: "octocat" }] }, layout);
      expect(pane.textContent).toContain("octocat");
      expect(all(pane, "a").map((a) => a.getAttribute("href"))).not.toContain("https://github.com/octocat");
      expect(all(pane, "a").map((a) => a.textContent)).not.toContain("octocat");
    }
  });
});

describe("addresses in the records read from outside GitHub", () => {
  const report = build(PLAIN);

  /** The words each section links with its record's own address. */
  const LINKED: Record<string, string> = {
    web: "Show: a widget loader",
    packages: "widget-loader",
    removed: "9f8e7d6c",
    issues: "acme-corp/platform#44",
    elsewhere: "target_kb",
    snapshots: "2021-06-01",
  };

  /** The report with one address in every place these records carry one. */
  const pointedAt = (url: string): Report => ({
    ...report,
    issues: (report.issues ?? []).map((v) => ({ ...v, url })),
    elsewhere: (report.elsewhere ?? []).map((v) => ({ ...v, url })),
    packages: (report.packages ?? []).map((v) => ({ ...v, url })),
    removed_commits: (report.removed_commits ?? []).map((v) => ({ ...v, url })),
    snapshots: (report.snapshots ?? []).map((v) => ({ ...v, url })),
    web_mentions: (report.web_mentions ?? []).map((v) => ({ ...v, url, link: url })),
  });

  it("links each record by its own address when that address is an ordinary one", () => {
    // The control for the cases below: without it they would pass on a page
    // that linked nothing at all.
    const pointed = pointedAt("https://example.com/somewhere");
    for (const [key, label] of Object.entries(LINKED)) {
      for (const layout of LAYOUTS) {
        const found = all(render(key, pointed, layout), "a").find((a) => a.textContent === label);
        expect(found?.getAttribute("href"), `${key} as ${layout}`).toBe("https://example.com/somewhere");
      }
    }
  });

  it.each([
    "javascript:alert(1)",
    "JaVaScRiPt:alert(1)",
    "java\tscript:alert(1)",
    "data:text/html,<script>alert(1)</script>",
    "vbscript:msgbox(1)",
    "file:///etc/passwd",
    "localhost",
    "http://localhost:8080/admin",
    "127.0.0.1",
    "http://2130706433/",
    "http://[::1]/",
    "http://192.168.1.1/",
    "https://github.com@evil.example/x",
  ])("shows a record whose address is %j as text, with no link made from it", (url) => {
    const pointed = pointedAt(url);
    for (const [key, label] of Object.entries(LINKED)) {
      for (const layout of LAYOUTS) {
        const pane = render(key, pointed, layout);
        const links = all(pane, "a");
        // What is left is what the page builds itself from a name, and that
        // only ever leads to GitHub.
        for (const a of links) expect(new URL(a.getAttribute("href") ?? "").origin, `${key} as ${layout}`).toBe("https://github.com");
        expect(links.map((a) => a.textContent), `${key} as ${layout}`).not.toContain(label);
        expect(pane.textContent, `${key} as ${layout}`).toContain(label);
      }
    }
  });
});

describe("what the account says about itself", () => {
  const report = build(PLAIN);

  it("is shown with the profile, after the profile's own facts", () => {
    const facts = factsOf(report);
    expect(facts["Pronouns"]).toBe("they/them");
    expect(facts["Status"]).toBe("Shipping widgets");
    expect(facts["In GitHub programmes"]).toBe("Campus Expert");
    expect(facts["Pinned"]).toBe("target/widget, notes.md");
    expect(facts["Sponsoring"]).toBe("a-friend, acme-corp 2 of 5 listed");
    expect(facts["Repositories watched"]).toBe("14");
    const labels = Object.keys(facts);
    expect(labels.indexOf("Pronouns")).toBeGreaterThan(labels.indexOf("Name"));
  });

  it("is shown when the profile itself was not read", () => {
    const facts = factsOf({ ...EMPTY, extras: report.extras });
    expect(Object.keys(facts)).toEqual(["Pronouns", "Status", "In GitHub programmes", "Pinned", "Public sponsors", "Sponsoring", "Repositories watched"]);
  });

  it("adds nothing when the scan read none of it", () => {
    expect(factsOf({ ...report, extras: undefined })).toEqual(factsOf({ ...report, extras: { _prov: report.extras!._prov } }));
    expect(Object.keys(factsOf({ ...EMPTY, extras: { _prov: report.extras!._prov } }))).toEqual([]);
  });

  it("shows a sponsor count of zero, which was read, and not one that never was", () => {
    expect(factsOf(report)["Public sponsors"]).toBe("0");
    expect(factsOf({ ...report, extras: { ...report.extras!, sponsors: 1200 } })["Public sponsors"]).toBe("1,200");
    expect(factsOf({ ...report, extras: { ...report.extras!, sponsors: undefined } })).not.toHaveProperty("Public sponsors");
  });

  it("says how many it sponsors when the list is shorter than the count, or missing", () => {
    const sponsoring = (list: string[] | undefined, total: number | undefined) =>
      factsOf({ ...report, extras: { ...report.extras!, sponsoring: list, sponsoring_total: total } })["Sponsoring"];
    expect(sponsoring(["a-friend"], 1)).toBe("a-friend");
    expect(sponsoring(["a-friend"], undefined)).toBe("a-friend");
    expect(sponsoring([], 4)).toBe("4 none of them listed");
    expect(sponsoring(undefined, 0)).toBeUndefined();
  });

  it("links a pinned repository and an account it sponsors to GitHub, and leaves a gist's file name as text", () => {
    const links = all(render("summary", { ...EMPTY, extras: report.extras }, "table"), "a").map((a) => [a.textContent, a.getAttribute("href")]);
    expect(links).toEqual([
      ["target/widget", "https://github.com/target/widget"],
      ["a-friend", "https://github.com/a-friend"],
      ["acme-corp", "https://github.com/acme-corp"],
    ]);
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
      // What the account pins and sponsors is linked to GitHub by name, which
      // is not what this test is about: it counts the links the profile's
      // own addresses produce.
      extras: undefined,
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
      summary: [
        "profile.name", "profile.company", "profile.location", "profile.bio", "profile.email", "social.provider", "stat.label", "stat.note", "stat.text",
        "extras.pronouns", "extras.status", "extras.flag", "extras.pinned", "extras.sponsoring",
      ],
      advisories: ["advisory.ghsa", "advisory2.ghsa", "advisory.severity", "advisory.cve", "advisory.role"],
      web: ["web.site", "web.title", "web.author"],
      packages: ["package.name", "package.registry", "package.version", "package.description", "package.repo", "package.publisher", "package.maintainer"],
      removed: ["removed.repo", "removed.ref", "removed.message", "removed.author", "removed.login", "removed.email"],
      issues: ["issue.repo", "issue.title", "issue.author", "issue.state"],
      elsewhere: ["presence.platform", "presence.handle", "presence.name", "presence.detail", "presence.via", "presence.basis"],
      access: ["access.repo", "access.standing"],
      unlinked: ["unlinked.repo", "unlinked.name", "unlinked.email", "unlinked2.name"],
      signing: ["signing.key", "signing.kind", "signing2.key"],
      circle: ["circle.location", "circle.company"],
      deployments: ["deployment.repo", "deployment.environment", "deployment.host", "deployment.by"],
      starlists: ["starlist.name", "starlist.description"],
      code: ["code.repo", "code.path", "code.excerpt", "code2.excerpt"],
      snapshots: ["snapshot.name", "snapshot2.name"],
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

/* --------------------------------------------- one repository's commits --- */

/**
 * One repository's commit history, written with the same pens the report is,
 * so the attack reading below has a harmless twin to compare against.
 *
 * An empty author means the history was read for everyone: then it carries no
 * address and no commit, which is the rule this section must not break.
 */
function buildHistory(pen: Pen, author: string): RepoHistory {
  const t = pen.text;
  const prov: Provenance = {
    source: "GET /repos/{owner}/{repo}/commits?author={login}",
    fetched_at: pen.time("2026-03-04T10:00:00Z"),
    confidence: "verified",
    note: t("history.prov", "listed by the repository for this author"),
  };
  const history: RepoHistory = {
    schema: 2,
    tool: "gosint",
    repo: t("history.repo", "acme-corp/engine"),
    repo_id: 4242,
    started_at: pen.time("2026-03-04T10:00:00Z"),
    finished_at: pen.time("2026-03-04T10:02:00Z"),
    commits_read: 3,
    complete: false,
    oldest: pen.time("2021-01-02T10:00:00Z"),
    newest: pen.time("2026-03-04T10:00:00Z"),
    authors: [
      {
        login: t("history.login", "a-friend"),
        names: [t("history.name", "A Friend")],
        commits: 2,
        signed: 1,
        first: pen.time("2021-01-02T10:00:00Z"),
        last: pen.time("2026-03-04T10:00:00Z"),
      },
      {
        // Linked to no account: the name the committer typed is all there is.
        names: [t("history.unlinked", "Somebody")],
        commits: 1,
        signed: 0,
        first: pen.time("2024-06-01T10:00:00Z"),
        last: pen.time("2024-06-01T10:00:00Z"),
      },
    ],
    warnings: [
      {
        collector: "repo",
        kind: "gap",
        message: t("history.gap", "read the newest 3 commits and stopped at the cap"),
        at: pen.time("2026-03-04T10:02:00Z"),
      },
      {
        collector: "hosted",
        kind: "note",
        message: t("history.note", "dates here are in UTC"),
        at: pen.time("2026-03-04T10:02:00Z"),
      },
    ],
  };
  if (!author) return history;
  return {
    ...history,
    author: t("history.author", author),
    addresses: [
      {
        address: t("history.address", "old.address@example.com"),
        names: [t("history.address.name", "T. Arget")],
        commits: 2,
        github_noreply: false,
        first: pen.time("2021-01-02T10:00:00Z"),
        last: pen.time("2022-01-02T10:00:00Z"),
      },
      {
        address: t("history.privacy", "1001+target@users.noreply.github.com"),
        commits: 1,
        github_noreply: true,
        first: pen.time("2026-03-04T10:00:00Z"),
        last: pen.time("2026-03-04T10:00:00Z"),
      },
    ],
    commits: [
      {
        sha: t("", "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567"),
        repo: t("history.commit.repo", "acme-corp/engine"),
        message: `${t("history.commit.message", "Fix the engine loader")}\n\nA longer body.`,
        author_name: t("history.commit.author", "T. Arget"),
        author_email: t("history.commit.email", "old.address@example.com"),
        authored_at: pen.time("2021-01-02T10:00:00Z"),
        url: pen.url("history.commit.url", "https://github.com/acme-corp/engine/commit/0a1b2c3d"),
        _prov: prov,
      },
    ],
  };
}

describe("one repository's commit history", () => {
  const forOne = buildHistory(PLAIN, "target");
  const forEveryone = buildHistory(PLAIN, "");

  it("shows the addresses and commits of the account that was asked about", () => {
    for (const layout of LAYOUTS) {
      const text = mount(renderRepoHistory(forOne, layout)).textContent ?? "";
      expect(text).toContain("old.address@example.com");
      expect(text).toContain("privacy address");
      expect(text).toContain("Fix the engine loader");
      // The subject of a commit, not its body.
      expect(text).not.toContain("A longer body");
      expect(text).toContain("0a1b2c3d");
    }
  });

  it("counts authors and lists nobody's address when no account was named", () => {
    for (const layout of LAYOUTS) {
      const text = mount(renderRepoHistory(forEveryone, layout)).textContent ?? "";
      expect(text).not.toContain("@example.com");
      expect(text).not.toContain("users.noreply.github.com");
      expect(text).toContain("a-friend");
      expect(text).toContain("no account linked");
      // A count of commits is also shown as a share of the whole.
      expect(text).toContain("67%");
    }
  });

  it("says that what is shown is not the whole history", () => {
    const text = mount(renderRepoHistory(forOne, "table")).textContent ?? "";
    expect(text).toContain("not the whole of it");
    expect(text).toContain("stopped at the cap");
    // The three kinds of remark keep their meaning here too.
    expect(text).toContain("Gaps");
    expect(text).toContain("Notes");
  });

  it("says a history that read everything read everything", () => {
    const whole: RepoHistory = { ...forOne, complete: true, warnings: [] };
    const text = mount(renderRepoHistory(whole, "table")).textContent ?? "";
    expect(text).toContain("the whole of it");
    expect(text).not.toContain("not the whole of it");
  });

  it("says why a history with nothing in it is empty", () => {
    const empty: RepoHistory = { ...forOne, commits_read: 0, addresses: [], commits: [], authors: [] };
    const text = mount(renderRepoHistory(empty, "table")).textContent ?? "";
    expect(text).toContain("GitHub links no commit in this repository to that account");
  });

  it("links a commit only to an inert address", () => {
    const linked = mount(renderRepoHistory(forOne, "table"));
    expect(all(linked, "a").map((a) => a.getAttribute("href"))).toEqual([
      "https://github.com/acme-corp/engine/commit/0a1b2c3d",
    ]);
    // A refused scheme is not linked, and the commit is still shown.
    const pane = mount(renderRepoHistory(buildHistory(ATTACK, "target"), "table"));
    for (const a of all(pane, "a")) expect(a.getAttribute("href")).toMatch(/^https?:\/\//);
  });

  it("keeps text the repository controls as text", () => {
    for (const author of ["target", ""]) {
      for (const layout of LAYOUTS) {
        expectInert(
          renderRepoHistory(buildHistory(ATTACK, author), layout),
          renderRepoHistory(buildHistory(ATTACK_TWIN, author), layout),
        );
      }
    }
  });

  it("keeps attack text in the timestamps as text as well", () => {
    for (const author of ["target", ""]) {
      expectInert(
        renderRepoHistory(buildHistory(TIMESTAMP_ATTACK, author), "table"),
        renderRepoHistory(buildHistory(TIMESTAMP_TWIN, author), "table"),
      );
    }
  });
});
