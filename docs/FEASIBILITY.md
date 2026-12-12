# gosint: Feasibility Analysis

Scope: given one GitHub username, collect everything reachable without AI, and expose it through a TUI and a Web UI.

All findings below were verified empirically against the live GitHub API on 2026-12-11 with a classic token holding `repo, read:org, gist, workflow, write:packages`. The probe subject was a long standing open source maintainer's account (since 2012, 173 owned repositories, a heavy cross organization contributor, credited on real advisories). It is not named here: the measurements matter, the person does not, and nobody consented to being this document's worked example. Nothing here is quoted from memory.

## 1. Verdict

About 85 percent of the stated goal is fully achievable with deterministic tooling. The remaining 15 percent is blocked by GitHub itself, not by engineering effort, and no amount of code or AI changes that.

What makes this project non-trivial is not fetching data. It is three measured traps that will silently wreck the output if ignored:

1. **Fork pollution.** `search/commits?q=author:<login>` returned **410,364** results for the probe account. The real number is in the low thousands. The inflation comes from forks: the account has commits in the Linux kernel, so every one of them is counted again in every fork of every tree that contains them. A naive tool reports 410k commits and is worthless.
2. **The 1000 result ceiling.** Every Search API query dies at page 1001 with HTTP 422 (`Only the first 1000 search results are available`), verified. With 410k matches you see 0.2 percent of them.
3. **The events window.** `users/{u}/events/public` is capped at 3 pages of 100, verified (page 4 returns HTTP 422). For an active user that is **about 5 days** of history (probe returned 2026-12-05 to 2026-12-10). Events are a live feed, not an archive.

The architecture below is built around avoiding all three.

## 2. Verified capability matrix

Legend: FULL = complete and reliable, PARTIAL = obtainable but bounded, BLOCKED = not available at any price.

### 2.1 Identity and profile

| Data | Source | Status | Notes |
|---|---|---|---|
| Login, name, company, blog, location, bio, hireable | `GET /users/{u}` | FULL | 1 core call |
| Account creation and last profile update | `GET /users/{u}` | FULL | `created_at`, `updated_at` |
| Follower and following graph | `GET /users/{u}/followers`, `/following` | FULL | paginated |
| Social links (X, Mastodon, LinkedIn, ...) | `GET /users/{u}/social_accounts` | FULL | verified, empty for probe subject |
| Public SSH keys | `GET /users/{u}/keys` | FULL | verified, returns full key material |
| GPG keys and the emails bound to them | `GET /users/{u}/gpg_keys` | FULL | strong email source when present |
| Profile email | `GET /users/{u}` `.email` | PARTIAL | null unless user opted in. Use section 2.5 instead |
| Avatar hash | `GET /users/{u}` | FULL | usable for cross-platform reverse image pivot |

### 2.2 Repositories owned

| Data | Source | Status | Notes |
|---|---|---|---|
| All public repos including forks and archived | `GET /users/{u}/repos?type=all` | FULL | verified 173 rows for probe subject, paginated 100 per page |
| Per repo: stars, forks, language, topics, license, size, default branch, created and pushed timestamps | same payload | FULL | no extra calls |
| Full language breakdown | `GET /repos/{o}/{r}/languages` | FULL | 1 call per repo, this is the main core-quota consumer |
| Branches, tags, releases, contributors | REST or GraphQL | FULL | GraphQL batches many repos per call |
| Workflow files, dependabot config, CI secrets names | `GET /repos/{o}/{r}/contents` | FULL | secret names only, never values |
| Private repos | any | BLOCKED | invisible without the target's own token |

### 2.3 Organizations

| Data | Source | Status | Notes |
|---|---|---|---|
| Public org memberships | `GET /users/{u}/orgs` | FULL | verified 6 orgs for probe subject |
| All repos inside those orgs | `GET /orgs/{org}/repos?type=all` | FULL | verified 27 for `opencontainers` |
| Org member roster | `GET /orgs/{org}/members` | PARTIAL | public members only |
| **Private org memberships** | any | **BLOCKED directly** | but see next row |
| Private org membership, inferred | GraphQL `contributionsCollection` | PARTIAL | an org the user commits to but does not publicly list is a strong signal. This is the highest value inference in the whole tool |
| Org billing, teams, internal repos | any | BLOCKED | needs org admin |

### 2.4 Cross-repo contributions, the core of the goal

This is where the tool is won or lost. The correct backbone is **not** the Search API.

Verified GraphQL query, 1 call per year window:

```graphql
user(login:$u){ contributionsCollection(from:$from,to:$to){
  totalCommitContributions
  restrictedContributionsCount
  totalPullRequestContributions
  totalPullRequestReviewContributions
  commitContributionsByRepository(maxRepositories:100){
    repository{ nameWithOwner isFork isPrivate } contributions{ totalCount } }
  pullRequestContributionsByRepository(maxRepositories:100){ ... }
}}
```

Verified output for the probe account, window 2024:

```
totalCommits 604   restricted(private) 652   PRs 104   reviews 169
<own-repo-a> 324 | <own-repo-b> 98 | <org-x>/<repo> 76
<org-x>/<repo-2> 15 | <org-y>/<repo> 10 | torvalds/linux 7 | <org-y>/<repo-2> 7 | ...
```

Why this beats the Search API: it returns repos the user does **not** own (the Linux kernel, for one), it is already deduplicated, it excludes fork noise, it has no 1000 cap, and it costs roughly 1 GraphQL point per year. Full history for an account created in 2012 is about 14 calls. Probe confirmed the 2013 window works and returned 922 commits across 9 repos.

| Data | Source | Status | Notes |
|---|---|---|---|
| Which repos the user ever committed to, per year, with counts | GraphQL `commitContributionsByRepository` | FULL | capped at 100 repos per year window, split to half-year if a year saturates |
| Individual commit SHAs, messages, dates, diffs | `GET /repos/{o}/{r}/commits?author={u}` | FULL | run per repo discovered above. This is the correct way to get commit detail, not search |
| PRs authored, with merge state | `GET /search/issues?q=author:{u} type:pr` | PARTIAL | verified `all_prs=1131`, `merged_prs=943`. Capped at 1000 per query, needs date slicing |
| PRs reviewed | GraphQL `pullRequestReviewContributions` | FULL | per year window |
| Issues opened and commented | `search/issues` plus GraphQL | PARTIAL | same 1000 cap |
| **Private contribution volume** | `restrictedContributionsCount` | PARTIAL | verified **652** for 2024. You get the count, never the repo, never the content. This is a real signal: it proves activity you cannot see |
| Co-authored-by trailers | commit message regex | PARTIAL | only on commits you already fetched. No global index exists |
| Releases and tags the user cut | GraphQL `releases.author.login` | FULL | verified on `opencontainers/runc` |

### 2.5 Email and identity pivot

| Channel | Status | Evidence |
|---|---|---|
| `commit.author.email` from `GET /repos/{o}/{r}/commits?author={u}` | FULL | verified: returns the author name and address with `verified=true` |
| `commit.author.email` inside `search/commits` results | FULL | verified, same address, no extra call |
| `https://github.com/{o}/{r}/commit/{sha}.patch` | FULL | verified, HTTP only, **costs zero API quota** |
| GPG key bound emails | FULL | structured, high confidence |
| Reverse lookup: email to other accounts | PARTIAL | `search/users?q=<email> in:email` finds accounts that publish the address, but a profile address is self declared: one well known address was found on seven accounts. It is a lead, never proof. Ownership is only shown by which account GitHub attributes commits from that address to |
| Alias discovery by real name | FULL | verified: a search by the profile's real name returned **2** accounts. A name match is a lead, never an identity: the second account may simply be another person with the same name |
| `noreply@users.noreply.github.com` addresses | FULL | parse the numeric prefix, it is the immutable GitHub user ID, survives username changes |

### 2.6 Security advisories credited

The user explicitly asked for advisories with the repo named. This works, but **not** the way the docs suggest.

Measured results:

- GraphQL `SecurityAdvisory` has **no credits field at all**. Verified by introspection: the field list is `classification, cveId, cvssSeverities, cwes, databaseId, description, epss, ghsaId, githubReviewedAt, id, identifiers, notificationsPermalink, nvdPublishedAt, origin, permalink, publishedAt, references, repositoryAdvisoryUrl, severity, sourceCodeLocation, summary, updatedAt, vulnerabilities, withdrawnAt`. GraphQL is a dead end for this requirement.
- REST `GET /advisories?credit=<user>` is **silently ignored**. Verified: it returned 100 advisories, none of which credit the user. Any tool trusting this parameter produces garbage.
- The working path is two steps:
  1. `https://github.com/advisories?query=credit%3A<user>` over plain HTTP, parse out `GHSA-xxxx-xxxx-xxxx` ids. Verified: returned exactly 7 ids for the probe subject, page 2 empty, so pagination terminates cleanly.
  2. `GET /advisories/{ghsa_id}` per id for the structured record.

Verified step 2 output, which contains exactly what was asked for including the repo:

```
GHSA-xxxx-xxxx-xxxx | repo=https://github.com/<org>/<repo> | sev=high | cve=CVE-2025-NNNNN
  credits = <a>:finder, <b>:analyst, <c>:remediation_developer,
            <d>:finder, <probe account>:remediation_developer
GHSA-yyyy-yyyy-yyyy | repo=https://github.com/<org>/<repo> | sev=high | cve=CVE-2024-NNNNN
  credits = <e>:reporter, <probe account>:reporter, <d>:reporter
```

Status: **FULL**, including the credit role (`finder`, `reporter`, `analyst`, `remediation_developer`) and `source_code_location`. Caveat: step 1 is HTML parsing, so it is the one component that can break on a GitHub UI change. Mitigate by pinning the GHSA regex, asserting a non-zero parse on a known-good control user, and failing loudly instead of silently returning an empty list.

### 2.7 Hard walls, not worth attempting

| Target | Why blocked |
|---|---|
| Private repos, private commits, private issues | Server side authorization, no bypass |
| Which repos the private contributions belong to | Only the aggregate count is exposed. Scoping it to one organization was tried and returns zero to a third party: see section 7 |
| Private org membership stated as fact | Still never a fact. What GitHub does state in public is access: a concealed member's threads read `COLLABORATOR` to an outsider. Recorded as access, never as membership |
| Deleted or force-pushed commits | No index of all of them. The public events feed is one for about 90 days: it names where each push started from, and GitHub still serves those commits |
| Email of a user with no public commits and no GPG key | No surface exists |
| IP addresses, login times, session data, 2FA state | Never exposed, not even to the account owner via API |
| Full-text code search at scale | `code_search` quota is **10 per minute**, verified. Usable for spot checks only |

## 3. Rate limit budget, measured

Verified from `GET /rate_limit` on this token:

| Bucket | Limit | Window |
|---|---|---|
| core | 5000 | per hour |
| graphql | 5000 points | per hour |
| search | 30 | **per minute** (reset verified at 60s) |
| code_search | 10 | **per minute** |
| Unauthenticated | 60 | per hour, unusable for this tool |

Cost of the full probe suite used to write this document: **core 39, graphql 6, search 2**. Collection is cheap if the design is right.

Estimated full scan of a heavy target such as the probe account (173 owned repos, 20 contributed repos, 14 years):

- Profile, orgs, keys, social: about 10 core
- Repo inventory with pagination: about 4 core
- Languages for 173 repos: about 173 core (the dominant cost, and it is optional)
- Contributions, 14 year windows: about 14 graphql
- Commit detail on roughly 40 interesting repos: about 120 core
- PR slicing: about 10 search, so about 20 seconds of wall clock
- Advisories: 1 HTML fetch plus 7 core

Total: well under 400 core calls, about 15 graphql, about 10 search. **A complete scan fits inside one hourly quota with room to spare.** The bottleneck is the 30 per minute search bucket, which is exactly why the design must push work onto GraphQL and core.

## 4. Beating the 1000 result ceiling

The only correct technique is recursive bisection of the time range, no AI needed:

```
slice(query, from, to):
    n = total_count(query + " created:from..to")
    if n == 0: return
    if n <= 1000: fetch all pages; return
    mid = midpoint(from, to)
    slice(query, from, mid); slice(query, mid + 1 second, to)
```

A plan costs one count for the range and two more for every cut, against 30 searches a minute.

**The range goes down to the second.** This document first said a window could not be narrower than a day, and the tool was built on that for a while: a day with more than 1000 results was read from both ends and the middle declared out of reach. It was an assumption, and it was wrong. Measured on 2026-12-11:

| Query window | Results |
|---|---|
| `created:2026-06-01..2026-06-01` | 72,490 |
| `created:2026-06-01T00:00:00Z..2026-06-01T11:59:59Z` | 36,965 |
| `created:2026-06-01T12:00:00Z..2026-06-01T23:59:59Z` | 35,525 |
| one minute of that day | 41 |

The halves sum exactly. A real day of 8,988 pull requests planned into 14 windows for 27 counts, none over the ceiling, covering the day to the second: all 8,988 read where 2,000 had been.

What is still out of reach: more than 1000 results inside a single second, and a history whose plan would cost more than the budget of 240 counts (an account opening thousands of pull requests a day, which is automation). Both are reported as gaps with the numbers.

## 5. Killing fork pollution

Measured problem: 410,364 raw hits against a true value three orders of magnitude lower. Deduplication rules, applied in order:

1. Drop any result whose repo has `fork: true`, unless the fork is owned by the target.
2. Deduplicate globally by commit SHA. A commit cherry-picked into 200 forks is still one commit.
3. For upstream mirrors such as `torvalds/linux`, trust `contributionsCollection` counts over search counts.
4. Report two separate numbers in the UI and never conflate them: `authored_unique_commits` and `commits_reachable_in_forks`.

## 6. Architecture as built

Go, for the reasons the plan gave: one static binary ships the terminal UI and the web UI with no runtime to install, and `embed.FS` puts the web assets inside it.

```
cmd/gosint          CLI: scan, tui, serve, runs, show, diff, cache, version
tui/                bubbletea terminal UI
web/                local HTTP server (loopback only) and the embedded page
  ui/               page source: TypeScript, Tailwind v4, Vite. Built into web/assets
hosted/             the stateless handlers a serverless deployment runs
api/                one thin entrypoint per route, for Vercel's Go runtime
internal/
  ghclient/         the only transport: auth, retry, ETag, which host gets the token
  limiter/          one bucket per rate limit pool, with pauses kept apart from allowance
  collect/          one file per collector, each writing typed records into a Task
  scan/             the runner: pipeline, resume from checkpoints, stepped scans
  dedupe/           commit set by hash, best home attribution, address merge
  slice/            time window bisection for the 1000 result ceiling
  store/            SQLite: HTTP cache, run history, checkpoints
  history/          which stored scan came before which, and comparing them
  diff/             what changed between two reports, and what may be claimed
  model/            the report: typed records, provenance, format version, upgrade
  export/           JSON, NDJSON, CSV, Markdown
  reqbody/          request bodies, gzipped or not, under a hard size limit
```

Design rules that turned out to carry the weight:

- **Every record carries provenance**: source endpoint, fetch time, and a confidence of `verified` or `inferred`. A guess never renders like a fact, and a record that states no confidence is drawn as a guess.
- **Everything the scan says about itself has a kind**: a gap, something left out on purpose, or a note. Only a gap makes a section untrustworthy.
- **A report describes public data only**, whoever runs the scan. One gate refuses private repositories, and every query that answers relative to the caller asks for public data by name.
- **One wording.** The comparison of two scans is worded once, in Go. The page prints that text instead of composing its own.
- **The hosted path is stateless.** The page holds the report and posts it back with each step, so what the server is handed is untrusted and is cleaned before any collector builds a request from it.

## 7. What building it found

The plan in this document was six phases, all done. These are the things that were not in it, each measured:

| Found | What it changed |
|---|---|
| Search results keep the author's UTC offset; the commits endpoint rewrites it to UTC | Reports state the time zone, and the commit rhythm chart is drawn on the author's own clock |
| Several surfaces answer relative to the caller: an organization's repositories, the pull request search, the commit search, the starred list | With a privileged token, private work appeared in reports as public findings. Every query now asks for public data explicitly |
| A profile address is self declared: seven accounts publish one well known address | Accounts sharing an address with the target are leads, never the same person |
| The commit search attributes a commit only to an account that verified the address | Used to tie a co-author address to an account, where a profile search proves nothing |
| A search range goes down to the second | Section 4 |
| GitHub uses 403 for "no" as well as for "slow down" | A refusal no longer closes the rate limit pool |
| The repository listing includes repositories the account was only added to | They are not counted as owned |
| `.patch` of a merge commit carries the merged series, with other people's addresses | Not used as a source of addresses |
| A push whose two sides share no commit answers the comparison with a 404 whose only tell is its message | The client keeps GitHub's message with a 404, and such a push is read from the old tip of the branch: it removed everything the branch held |
| Every thread and comment carries its author's standing in the repository. For a concealed organization membership the same threads read `MEMBER` to the account's own token and `COLLABORATOR` to a caller with none, while the public membership check answers 404 | Standing is read and recorded as the public sees it. Access to an organization's repositories with no public membership is the most direct public evidence of where an account works, and it is reported as access and nothing more |
| `contributionsCollection(organizationID:)` returns zero restricted contributions to a third party, for members who show thousands (checked on eight public members of one organization) | There is no oracle for private work inside an organization, and nothing is built as if there were |
| The account's own comments, asked for over GraphQL, come back with rows from private repositories when the token can see them | Another caller relative surface: private rows are dropped and counted |
| A repository lists the authors of its commits whose address belongs to no account, apart from the rest, to anyone | In a person's own repository those are often the person on another machine. Matched to the account by name or address they are leads; unmatched, the address is never recorded |
| A commit's signature is in the answer, and the key it was made with can be read from it with no library. GitHub's own key signs what is committed in the browser | Signing keys are read from the signatures, compared with what the profile lists now, and browser commits are told from the rest. Only the full commit walk returns signatures, so only a scan with a token has them |
| A deployment with no token gets 60 core requests an hour as one bucket for every visitor, and a scan spends about 28 | About two scans an hour for a whole deployment. The page is told what is left before a scan starts, and everything added since is off or cut to one request in the anonymous plan |
| The Postgres wire port is refused from some networks; the database's HTTPS endpoint is not | The shared store speaks HTTPS, which was the only transport that could be verified, and suits a serverless function that has no connection to pool |
| Achievements are not in the signed out profile page, and watched repositories answer 204, for the accounts tried | Nothing is built on either |

## 8. Operating constraints

- A token gives the full picture. Without one the tool still runs, on a plan sized to what GitHub allows anyone (60 core requests an hour, 10 searches a minute, no GraphQL), and the report says what that plan could not read.
- Respect `Retry-After` and secondary rate limits. Aggressive parallelism gets a token flagged for abuse.
- This tool aggregates public data into a profile of a real person. Keep it to authorized use: your own exposure review, consented assessments, or a scoped engagement. The aggregation is what makes it sensitive, not any single field.
- Cache aggressively. Re-running a full scan when ETags would have served 304s is wasted quota and avoidable load on GitHub.
