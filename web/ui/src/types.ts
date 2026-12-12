// Mirrors internal/model. The Go side is the source of truth; this file exists
// so the UI cannot silently read a field that does not exist.

export type Confidence = "verified" | "inferred";

export interface Provenance {
  source: string;
  fetched_at: string;
  confidence: Confidence;
  note?: string;
}

export interface Profile {
  login: string;
  id: number;
  name?: string;
  company?: string;
  blog?: string;
  location?: string;
  email?: string;
  bio?: string;
  twitter_username?: string;
  avatar_url?: string;
  public_repos: number;
  public_gists: number;
  followers: number;
  following: number;
  created_at: string;
  updated_at: string;
  _prov: Provenance;
}

export interface Repo {
  full_name: string;
  owner: string;
  name: string;
  description?: string;
  private: boolean;
  fork: boolean;
  archived: boolean;
  stargazers_count: number;
  forks_count: number;
  language?: string;
  license?: string;
  topics?: string[];
  created_at: string;
  pushed_at: string;
  relation: string;
  /** Only the name is known: stars, language and dates were never fetched. */
  partial?: boolean;
  _prov: Provenance;
}

export interface Org {
  login: string;
  name?: string;
  description?: string;
  public_repos: number;
  membership: string;
  repo_count: number;
  _prov: Provenance;
}

export interface ContribYear {
  year: number;
  commits: number;
  prs: number;
  reviews: number;
  issues: number;
  repos_created: number;
  private_contributions: number;
  saturated?: boolean;
  _prov: Provenance;
}

export interface Commit {
  sha: string;
  repo: string;
  message: string;
  author_name?: string;
  author_email?: string;
  authored_at: string;
  /** Absent when the signature was not checked, which is not the same as unsigned. */
  gpg_verified?: boolean;
  co_authors?: string[];
  url?: string;
  _prov: Provenance;
}

export interface PullRequest {
  repo: string;
  number: number;
  title: string;
  state: string;
  merged: boolean;
  created_at: string;
  url: string;
  _prov: Provenance;
}

export interface Release {
  repo: string;
  tag_name: string;
  name?: string;
  published_at: string;
  _prov: Provenance;
}

export interface AdvisoryCredit {
  login: string;
  type: string;
}

export interface Advisory {
  ghsa_id: string;
  cve_id?: string;
  summary: string;
  severity: string;
  cvss_score?: number;
  repository?: string;
  url?: string;
  published_at: string;
  credits?: AdvisoryCredit[];
  target_role?: string;
  _prov: Provenance;
}

export interface EmailSource {
  kind: string;
  ref?: string;
}

export interface Email {
  address: string;
  names?: string[];
  count: number;
  github_noreply: boolean;
  github_user_id?: number;
  sources?: EmailSource[];
  first_seen?: string;
  last_seen?: string;
  _prov: Provenance;
}

export interface Key {
  kind: string;
  algorithm?: string;
  bit_length?: number;
  fingerprint?: string;
  emails?: string[];
  _prov: Provenance;
}

export interface Identity {
  login: string;
  name?: string;
  pivot: string;
  via?: string;
  _prov: Provenance;
}

export interface RelationSignal {
  kind: string;
  count: number;
  weight: number;
  score: number;
  detail?: string;
}

export interface Relation {
  login: string;
  name?: string;
  rank: number;
  score: number;
  normalized: number;
  /** Set by the server, so the page never re-derives the band. */
  strength?: string;
  mutual_follow: boolean;
  target_follows_them: boolean;
  they_follow_target: boolean;
  shared_repos?: string[];
  shared_orgs?: string[];
  signals?: RelationSignal[];
  _prov: Provenance;
}

export interface Star {
  repo: string;
  owner: string;
  starred_at: string;
  language?: string;
  stargazers_count: number;
  _prov: Provenance;
}

export interface Activity {
  kind: string;
  repo: string;
  at: string;
  detail?: string;
  _prov: Provenance;
}

/**
 * A public thread, opened by someone else, in which the account is named.
 * The thread is what is recorded: `author` opened it and may not be who wrote
 * the mention.
 */
export interface Mention {
  kind: "issue" | "pull_request" | "discussion";
  repo: string;
  number: number;
  title?: string;
  author?: string;
  state?: string;
  comments?: number;
  /** The passage that matched, when the source gave one. */
  excerpt?: string;
  created_at: string;
  updated_at: string;
  url: string;
  _prov: Provenance;
}

/** A public discussion the account opened, or commented in. */
export interface Discussion {
  role: "opened" | "commented";
  repo: string;
  number: number;
  title?: string;
  /** Who opened it: the account itself when role is "opened". */
  author?: string;
  comments?: number;
  created_at: string;
  updated_at: string;
  url: string;
  _prov: Provenance;
}

/** An issue the account opened, or one it commented in without having opened it. */
export interface Issue {
  repo: string;
  number: number;
  title?: string;
  role: "opened" | "commented";
  /** Who opened it: the account itself when role is "opened". */
  author?: string;
  state?: string;
  comments?: number;
  created_at: string;
  updated_at: string;
  url: string;
  _prov: Provenance;
}

/**
 * Why an account elsewhere is tied to this one, strongest first. The same
 * values as the Basis constants in the Go model.
 */
export type Basis = "proof" | "github_login" | "declared" | "packages" | "address" | "same_name";

/** An account, a profile or a page outside GitHub that is tied to the target. */
export interface Presence {
  /** The service, in lower case: "keybase", "npm", "website". */
  platform: string;
  /** The name it goes by there. Not a GitHub login. */
  handle?: string;
  url?: string;
  /** The display name it carries there. */
  name?: string;
  detail?: string;
  basis: Basis;
  /** Where the tie was read: "keybase", "profile readme", "funding file". */
  via?: string;
  _prov: Provenance;
}

/** Something published to a package registry from one of the account's repositories. */
export interface Package {
  registry: string;
  name: string;
  version?: string;
  description?: string;
  url: string;
  /** "owner/name". Absent when the tie is the publishing account, not a repository. */
  repo?: string;
  /** Account names on the registry, not GitHub logins. */
  publisher?: string;
  maintainers?: string[];
  downloads?: number;
  updated_at: string;
  _prov: Provenance;
}

/** A commit that a later push took out of a branch. GitHub keeps serving it by its id. */
export interface RemovedCommit {
  repo: string;
  ref: string;
  sha: string;
  /** Where the branch pointed after the push. */
  replaced_by?: string;
  message?: string;
  author_name?: string;
  author_login?: string;
  /** Set only on a commit GitHub attributes to the target. */
  author_email?: string;
  authored_at: string;
  /** When the push that removed it happened. */
  removed_at: string;
  url: string;
  _prov: Provenance;
}

/** An archived copy of the account's profile page. */
export interface Snapshot {
  at: string;
  url: string;
  /** The display name the page carried then, when it was read. */
  name?: string;
  _prov: Provenance;
}

/** A page outside GitHub that links to the account or to one of its repositories. */
export interface WebMention {
  site: string;
  title?: string;
  /** The page on that site. */
  url: string;
  /** What it points to on GitHub. */
  link?: string;
  /** Who posted it, by their name on that site. Not a GitHub login. */
  author?: string;
  points?: number;
  comments?: number;
  created_at: string;
  _prov: Provenance;
}

/**
 * What the account says about itself beyond the profile record. All of it
 * needs the GraphQL API, so a scan with no token has none.
 */
export interface Extras {
  pronouns?: string;
  status?: string;
  /** The programmes GitHub says the account is in, in words. */
  flags?: string[];
  /** "owner/name" for a repository, the file name for a gist. */
  pinned?: string[];
  /** Absent when it was not read, which is not the same as zero. */
  sponsors?: number;
  sponsoring?: string[];
  sponsoring_total?: number;
  watching?: number;
  _prov: Provenance;
}

/**
 * The standings a row of Access can record, weakest first. The same values as
 * the Standing constants in the Go model.
 */
export type Standing = "collaborator" | "member" | "owner";

/**
 * A repository where GitHub marks this account as standing above a
 * contributor. The mark is stamped on every thread and comment, and it is
 * public.
 */
export interface Access {
  repo: string;
  owner: string;
  /** One of the Standing values. Typed wide: a report can carry anything. */
  standing: string;
  /** How many threads or comments carried the mark. */
  threads: number;
  first_seen: string;
  last_seen: string;
  /**
   * Whether the account is in the owner's public member list. Three states:
   * absent when the owner is not an organization or it was not checked, false
   * beside a standing of collaborator is the finding, true is a membership
   * the account shows.
   */
  org_public?: boolean;
  _prov: Provenance;
}

/**
 * A commit author in one of the account's own repositories whose address
 * belongs to no GitHub account at all.
 */
export interface UnlinkedAuthor {
  repo: string;
  name?: string;
  /** Recorded only on a row taken for the account itself. */
  email?: string;
  commits: number;
  /**
   * Why the row is taken for the account: "name" or "address". Absent when
   * nothing ties it, which leaves it somebody else or unknown.
   */
  match?: string;
  _prov: Provenance;
}

/** One key the account's commits were signed with, read out of the signatures. */
export interface SigningKey {
  /** "pgp", "ssh", "x509", or "web" for GitHub's own browser key. */
  kind: string;
  key: string;
  commits: number;
  first_used: string;
  last_used: string;
  /**
   * Whether the profile lists the key now. Three states: absent when it could
   * not be checked, false for a key the account signed with and no longer
   * shows, true for one it still does.
   */
  listed?: boolean;
  _prov: Provenance;
}

/**
 * One day of the contribution calendar. The count is GitHub's own and
 * includes private contributions where the account shows them.
 */
export interface CalendarDay {
  /** The day as GitHub names it, YYYY-MM-DD. */
  date: string;
  count: number;
}

/** One value and how many times it was seen. */
export interface Tally {
  value: string;
  count: number;
}

/**
 * What the accounts around this one say about themselves, added up. No
 * account is named.
 */
export interface Circle {
  following_total: number;
  following_read: number;
  followers_total: number;
  followers_read: number;
  following_locations?: Tally[];
  following_companies?: Tally[];
  follower_locations?: Tally[];
  follower_companies?: Tally[];
  _prov: Provenance;
}

/** Where one of the account's repositories is deployed to, as GitHub records it. */
export interface Deployment {
  repo: string;
  environment: string;
  /** The host of the address the deployment was served at. Only the host. */
  host?: string;
  /** The account or app that made the deployments. */
  by?: string;
  count: number;
  last_at: string;
  _prov: Provenance;
}

/** One of the named lists the account sorts its stars into. */
export interface StarList {
  name: string;
  slug: string;
  url: string;
  description?: string;
  repos?: number;
  _prov: Provenance;
}

/** A file in somebody else's repository that names the account or an address of its. */
export interface CodeMention {
  repo: string;
  owner: string;
  path: string;
  url: string;
  /** What was searched for: "codeowners", "address" or "login". */
  kind: string;
  excerpt?: string;
  _prov: Provenance;
}

export interface Stat {
  label: string;
  value: number;
  /** A value that is not a number, such as a language name. */
  text?: string;
  note?: string;
  collector?: string;
}

/**
 * What a remark from the scan means for the section it is about.
 *   gap       the scan fell short there, so the section may be missing data
 *   note      the scan did what it meant to and is explaining the result
 *   withheld  something was found and deliberately kept out of the report
 */
export type WarningKind = "gap" | "note" | "withheld";

export interface Warning {
  collector: string;
  /** Absent only on a report from a server that predates the field. */
  kind?: WarningKind;
  message: string;
  at: string;
}

/**
 * What a stored run holds. A repository history and an account scan share one
 * run history, and only this says which of the two a row is.
 */
export type RunKind = "scan" | "repo_history";

/** One run in the local store. */
export interface RunInfo {
  id: number;
  target: string;
  /** Absent only on a listing from a server that predates the field. */
  kind?: RunKind;
  started_at: string;
  finished_at: string;
  complete: boolean;
}

/** One author of a repository's commits, by the account GitHub linked them to. */
export interface RepoAuthor {
  /** Empty when GitHub linked the commits to no account: then names is all there is. */
  login?: string;
  names?: string[];
  commits: number;
  signed: number;
  first: string;
  last: string;
}

/** One address the account asked about committed under in the repository. */
export interface RepoAddress {
  address: string;
  names?: string[];
  commits: number;
  github_noreply: boolean;
  first: string;
  last: string;
}

/**
 * One repository's commit history. It is not a Report: a report is about an
 * account and takes a little from each of its repositories, this is about one
 * repository and reads it to the end.
 *
 * `addresses` and `commits` are filled only when an account was asked about.
 * Read for everyone, the history lists authors by account and nobody's
 * address: the tool was not asked about those people.
 */
export interface RepoHistory {
  schema: number;
  tool: string;
  repo: string;
  repo_id?: number;
  fork?: boolean;
  /** The account whose commits were read in full. Absent means every author. */
  author?: string;
  started_at: string;
  finished_at: string;
  commits_read: number;
  /** False when the read stopped at its cap, or ran out of time, with more behind it. */
  complete: boolean;
  oldest?: string;
  newest?: string;
  authors?: RepoAuthor[];
  addresses?: RepoAddress[];
  commits?: Commit[];
  warnings?: Warning[];
}

/** One verdict of a comparison: a part that was looked at, and how it came out. */
export interface ChangeSection {
  id: string;
  label: string;
  status: "changed" | "identical" | "not_compared";
  note?: string;
}

/**
 * What changed between a stored scan and the one before it. `previous` is
 * null when the account has only been scanned once. `markdown` is the written
 * account, worded by the same code the command line prints.
 */
export interface Changes {
  previous: RunInfo | null;
  diff?: { sections: ChangeSection[]; caveats: { text: string }[] };
  markdown?: string;
}

/** How a scan was asked to run. Absent on a report that predates the field. */
export interface Plan {
  collectors: string[];
  skipped?: string[];
  anonymous?: boolean;
  options?: Record<string, number | boolean>;
}

export interface SocialAccount {
  provider: string;
  url: string;
}

export interface Gist {
  id: string;
  description?: string;
  files?: string[];
  created_at: string;
  url: string;
}

export interface Report {
  /** The version of the report format. Absent before the field existed. */
  schema?: number;
  /** The id the scan is stored under on the machine that ran it. */
  run_id?: number;
  plan?: Plan;
  target: string;
  started_at: string;
  finished_at: string;
  tool: string;
  profile?: Profile;
  orgs?: Org[];
  repos?: Repo[];
  contributions?: ContribYear[];
  commits?: Commit[];
  pull_requests?: PullRequest[];
  releases?: Release[];
  advisories?: Advisory[];
  emails?: Email[];
  keys?: Key[];
  social?: SocialAccount[];
  identities?: Identity[];
  relations?: Relation[];
  starred?: Star[];
  recent_activity?: Activity[];
  mentions?: Mention[];
  discussions?: Discussion[];
  issues?: Issue[];
  extras?: Extras;
  elsewhere?: Presence[];
  packages?: Package[];
  removed_commits?: RemovedCommit[];
  snapshots?: Snapshot[];
  web_mentions?: WebMention[];
  access?: Access[];
  unlinked_authors?: UnlinkedAuthor[];
  signing_keys?: SigningKey[];
  calendar?: CalendarDay[];
  circle?: Circle;
  deployments?: Deployment[];
  star_lists?: StarList[];
  code_mentions?: CodeMention[];
  forks?: Fork[];
  gists?: Gist[];
  stats?: Stat[];
  warnings?: Warning[];
}

/**
 * One account whose scan this deployment kept and published, as the listing
 * at /api/stored returns one. It mirrors pgstore.Profile on the Go side.
 */
export interface PublishedProfile {
  login: string;
  display_name?: string;
  avatar_url?: string;
  first_seen: string;
  updated_at: string;
  scan_count: number;
  published: boolean;
}

/**
 * A scan this deployment kept, as /api/stored returns one: the report in the
 * shape the page already renders, and beside it what only the store knows.
 *
 * `scanned_at` is when the scan itself finished. It is the whole difference
 * between this and a live scan, and the page says it out loud.
 */
export interface StoredScan {
  mode: "stored";
  login: string;
  id: number;
  scanned_at: string;
  stored_at: string;
  /** False on a page nobody deliberately published, which then asks not to be indexed. */
  published: boolean;
  anonymous?: boolean;
  gaps?: number;
  display_name?: string;
  report: Report;
}

/**
 * One scan this deployment kept, without its report, as
 * /api/stored?login=X&scans=1 lists them. The counts come from their own
 * columns, which is why a listing never has to carry a report.
 */
export interface StoredScanInfo {
  id: number;
  login: string;
  kind?: string;
  started_at?: string;
  finished_at?: string;
  created_at?: string;
  anonymous?: boolean;
  collectors?: string[];
  gaps?: number;
  report_bytes?: number;
  published?: boolean;
  display_name?: string;
  summary?: Record<string, unknown>;
}

/** The answer to a listing of one account's kept scans. */
export interface StoredScanList {
  mode: "stored";
  login: string;
  scans: StoredScanInfo[];
}

/** One branch of a fork, compared against the parent's default branch. */
export interface ForkBranch {
  name: string;
  ahead?: number;
  listed?: number;
  by_target?: number;
  unrelated?: boolean;
}

/**
 * One fork the account owns, and whether it holds commits its parent does
 * not. "unknown" is a third answer and never means the same as "same": a
 * fork whose branches were not all compared cannot be called unchanged.
 */
export interface Fork {
  repo: string;
  parent?: string;
  parent_default_branch?: string;
  state: "ahead" | "same" | "unknown" | string;
  reason?: string;
  branches_seen?: number;
  branches_checked?: number;
  ahead?: number;
  by_target?: number;
  branches?: ForkBranch[];
  _prov: Provenance;
}

export type Mode = "local" | "hosted";

/**
 * What a hosted deployment has left of its own GitHub allowance, as the meta
 * route measures it. It mirrors hosted.Allowance on the Go side.
 *
 * The count that matters is `scans`: a request count means nothing to a
 * reader, so the server turns it into whole scans, rounded down.
 */
export interface Allowance {
  /** How many full scans the remaining requests would cover. */
  scans: number;
  /** The request count that was worked out from. */
  requests: number;
  /** The whole allowance for the hour. */
  limit: number;
  /** When GitHub refills it. The year 1 when GitHub did not say. */
  reset_at: string;
  /** True when everybody using the deployment spends this same allowance. */
  shared: boolean;
}

export interface Meta {
  mode: Mode;
  version?: string;
  target?: string;
  collectors: string[];
  deep?: boolean;
  server_token?: boolean;
  anonymous_ok?: boolean;
  /** The server can run a scan one collector at a time. */
  steps?: boolean;
  /** The server reads one repository's commit history at /api/repo. */
  repo_history?: boolean;
  max_duration_s?: number;
  notice?: string;
  whoami?: string;
  /**
   * What the deployment has left, absent when the server could not measure
   * it. Typed as unknown on purpose: the page prints a number out of this
   * before any scan runs, so it is read through allowanceOf in allowance.ts,
   * which refuses anything that is not a count, and never straight from here.
   */
  allowance?: unknown;
}

export interface QuotaBucket {
  bucket: string;
  limit: number;
  remaining: number;
  reset_at: string;
}
