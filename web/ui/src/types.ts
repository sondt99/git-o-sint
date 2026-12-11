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

/** One scan in the local store. */
export interface RunInfo {
  id: number;
  target: string;
  started_at: string;
  finished_at: string;
  complete: boolean;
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
  gists?: Gist[];
  stats?: Stat[];
  warnings?: Warning[];
}

export type Mode = "local" | "hosted";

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
  max_duration_s?: number;
  notice?: string;
  whoami?: string;
}

export interface QuotaBucket {
  bucket: string;
  limit: number;
  remaining: number;
  reset_at: string;
}
