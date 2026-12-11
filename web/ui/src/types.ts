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
  gpg_verified: boolean;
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

export interface Stat {
  label: string;
  value: number;
  /** A value that is not a number, such as a language name. */
  text?: string;
  note?: string;
  collector?: string;
}

export interface Warning {
  collector: string;
  message: string;
  at: string;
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
