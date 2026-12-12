# gosint

Name a GitHub account and read what it has left in public: its repositories, the organizations it quietly works inside, the advisories that credit it, the addresses in its commits, and the people it actually builds with.

**No AI anywhere.** Every record comes from a measured probe against a real endpoint, and every record says whether it was stated by GitHub or inferred by this tool.

Three faces, one engine: a CLI, a terminal UI and a web UI all read the same typed records.

## Install

Download a binary for Linux, macOS or Windows from the [releases page](https://github.com/sondt99/gosint/releases). Each release carries a `checksums.txt` to check the download against, and the binary needs nothing installed beside it.

With a Go toolchain:

```bash
go install github.com/sondt99/gosint/cmd/gosint@latest
```

Or build from source:

```bash
git clone https://github.com/sondt99/gosint && cd gosint
go build -o gosint ./cmd/gosint    # binary in this directory: run it as ./gosint
go install ./cmd/gosint            # or put it on your PATH, in $(go env GOPATH)/bin
```

No Node is needed to build. The web UI's compiled assets are committed and embedded in the binary.

## Use

```bash
gosint scan octocat                       # markdown report to stdout
gosint scan octocat --format json         # full JSON
gosint scan octocat --format csv --section relations
gosint tui octocat                        # interactive terminal UI
gosint serve octocat                      # local web UI on 127.0.0.1:7788
gosint runs                               # previous runs held in the cache
gosint show 3 --format md                 # re-render a stored run
gosint diff octocat                       # what changed since the previous scan
gosint repo acme/engine --author octocat  # every commit one account made in one repository
gosint repo acme/engine                   # who committed to a repository, how much and when
gosint scan octocat --resume              # continue a scan that was cut short
gosint publish octocat                    # push the newest stored scan to a shared database
```

`gosint` reads `GITHUB_TOKEN`, `GH_TOKEN` or `GOSINT_TOKEN`, and falls back to `gh auth token`. It also runs with no token at all, described below.

### Looking into one repository

A scan spreads over an account and takes a little from each repository: the account's own commits, the newest 300, in 25 repositories. `gosint repo` reads one repository to the end.

With `--author` it is one account's commits there, every one of them, with the names and addresses it committed under and when each was in use. That is where an address from years ago, before the account switched to a privacy address, is still written. Without `--author` it is the repository's own picture: who committed, how much, over what period, and how much of it is signed. Other people are counted by the account GitHub links their commits to, and their addresses are not listed.

It costs one request for every hundred commits, so the default cap is 10,000 commits with a token and 3,000 without. `--max` moves it. Dates come back in UTC from this endpoint, so unlike a scan it cannot say what time zone a commit was made in.

### Reading what the scan says about itself

A report never leaves an empty section to speak for itself. Everything the scan has to say about its own result is listed, in three kinds that mean different things:

| Kind | Meaning | Example |
|---|---|---|
| **Gap** | The scan fell short there. The section may be missing data, so an empty one is not evidence of anything | "the newest 300 of 1518 commits" |
| **Left out on purpose** | Found, and deliberately kept out of the report | private repositories the scanning token could see |
| **Note** | The result is complete as it stands, and this explains it | "no advisory credits found, and the parser was checked" |

Only gaps are counted in the summary. `gosint scan --format csv --section warnings` writes all three with their kind, and `gosint diff` uses the kind to decide whether a difference between two scans may be claimed as a change.

## What it collects

| Collector | What it gets |
|---|---|
| `profile` | Identity, social links, SSH and GPG keys with their bound addresses, gists |
| `orgs` | Public organizations and their public repositories, plus organizations **inferred** from the commit trail |
| `repos` | Every owned public repository including forks and archived, with full metadata. Repositories the account was only added to are listed apart, as a collaborator, and are not counted as its own |
| `contribs` | Yearly commit, pull request, review and issue volume, including repositories the account does not own |
| `releases` | Tags and releases the account personally cut |
| `commits` | Commit detail across repositories, counted once per hash |
| `prs` | Pull requests authored anywhere public, with merge state and exact totals |
| `advisories` | Security advisories that credit the account, with the affected repository and the credit role |
| `emails` | Addresses read from commits, GPG keys and the profile, plus leads to possible other accounts |
| `stars` | What the account starred, each with the date it was starred |
| `activity` | Recent public events: a window of days or weeks, never a history |
| `mentions` | Public threads, opened by someone else, that **name the account**: a maintainer's thanks, a credit for a finding, a request for a review. Issues and pull requests come from GitHub's index of mentions. Discussions have no such index and are found by their text, with the passage that matched. Works with no token |
| `discussions` | Public discussions the account opened, and ones somebody else opened that it commented in. Works with no token |
| `issues` | Issues the account opened, and ones somebody else opened that it commented in. Works with no token |
| `removed` | Commits a later push took out of a branch: a force push, an amend, a reset. GitHub keeps serving them by their id. A push that replaces a branch with an unrelated history removed everything the branch held, and that is read from the old tip |
| `declared` | What the account says about itself beyond the user record: pronouns, status, programme flags, pinned items, who it sponsors, where its funding files send money, and every account its profile README links to. The sponsorships need no token |
| `elsewhere` | Accounts on other services tied to this one: Keybase proofs, crates.io, GitLab, Docker Hub, Hacker News, Gravatar by an address the account commits under. Every row says what its tie rests on, down to a shared name, which is a lead and marked as one. Works with no token |
| `packages` | What is published to npm, PyPI and crates.io from the account's repositories, and the registry account that publishes it. Works with no token |
| `web` | Archived copies of the profile page, one a year, with the display name each one showed, and stories on the open web that link to the account. Works with no token |
| `unlinked` | Commit authors in the account's own repositories whose address belongs to no GitHub account. In a person's own repository those are often the person, on another machine. Matched to the account by a name it commits under or an address already tied to it, they are leads to another of its addresses; unmatched, no address is recorded at all. Works with no token |
| `access` | Where GitHub says the account has been **let in**. Every issue, pull request and comment carries its author's standing in that repository, and a concealed organization member reads `MEMBER` to a fellow member and `COLLABORATOR` to everybody else. Recorded as an outside observer is shown it, so the report never states a membership GitHub hides. Access to an organization's repositories with no public membership is the finding |
| `footprint` | Where the account's repositories are served from, in GitHub's own records: the Pages record with its custom domain, and deployment records with the host and the app that deploys them. Deployments work with no token |
| `circle` | What the accounts around this one say about themselves, counted up: where the ones it follows say they are and who they say they work for, and the same for its followers. **No account is ever named.** A lead about the account's own place and employer, and nothing more |
| `code` | Files in other people's repositories that name the account: a `CODEOWNERS` file making it a required reviewer, one of its commit addresses in a manifest or authors file, its login in a maintainers file. Needs a token |
| `relations` | Ranked interaction strength with every other account the scan touched |

Two more sections ride along on collectors that were already running, so they cost nothing:

| Section | What it holds |
|---|---|
| Signing keys | Which keys the account's commits are signed with, read out of the signatures themselves, and whether its profile still lists each one. A key it signs with and no longer shows is the finding. GitHub signs what is committed in a browser with its own key, so the share of work done in the browser is readable too. Only a full commit walk returns signatures, so a scan with no token has none |
| Contribution calendar | Every day of every year, with what the days add up to: the longest run of consecutive days, the longest quiet spell, the busiest day, the share falling on a weekend by the UTC date GitHub stamps. The counts are GitHub's own and include private contributions where the account shows them, so a day's count is activity and not public commits |

Five of those reach outside GitHub: `elsewhere`, `packages` and `web` ask package registries, Keybase, the Wayback Machine and Hacker News. That tells each service which account is being looked up, so `--no-external` turns every such request off and the collectors record what they then left undone.

The web report also draws four charts from that data: when the account commits by weekday and hour, public and private activity by year, the languages it writes in, and stars given month by month.

### The time zone is in the commits

A commit records the UTC offset of the machine that made it, and the commit search returns that offset untouched. The ordinary commits endpoint rewrites every time to UTC, which is why this is easy to miss. So a report states which offsets the account's commits carry (for example `UTC+07:00` on 299 of 300), and the weekday and hour chart places each commit at the hour on its author's own clock. It is where the clock was set, stated by the data; what that says about where the person was is the reader's call.

## Public data only, whoever runs the scan

A report describes public exposure, so it must read the same no matter whose token ran it. That turned out to need enforcing, because several GitHub surfaces answer relative to the **caller** rather than the target. Each of these was found by measuring, with a token holding the `repo` scope:

| Surface | What the token saw | Actually public |
|---|---:|---:|
| An organization's repository list (`type=all`) | 27 repositories | 0 |
| Pull request search for one author | 608 | 99 |
| Commit search for one author | 6692 | 1515 |

Left alone, the private part lands in the report looking exactly like a public finding. So the queries ask for public data explicitly (`type=public`, `is:public`), collectors drop anything flagged private, and one gate in the engine refuses any private repository no matter which collector hands it over. When that gate drops something the report says how many, never which.

The practical advice: scan with a token that has **no scopes ticked**. It gets the full 5000 requests an hour and cannot see anything private in the first place.

## Running without a token

A token is not required. Measured against the live API:

| | With a token | No token |
|---|---:|---:|
| core REST | 5000 per hour | 60 per hour |
| search | 30 per minute | 10 per minute, in a bucket of its own |
| GraphQL | 5000 points per hour | **0, not available at all** |

The search bucket is what makes a tokenless scan worth running. Core is scarce, so everything that costs one core request per item is cut right down, and commit and pull request history move to search, which core spending does not touch. A few search pages return commits across every public repository, including ones the account does not own, with the author address on each.

Measured on one small account, no token and no cache, against a full scan with a token:

| | With a token | No token |
|---|---:|---:|
| repositories | 104 | 104 |
| commits read | 275 | 300 |
| pull requests | 77 | 77 |
| email addresses | 2 | 2, the same two |
| ranked relationships | 76 | 60 |
| yearly contribution rows | 6 | 0 |

That run cost 16 core requests and took 57 seconds. The one thing a tokenless scan cannot get is the yearly contribution totals, which exist only in GraphQL, and who starred the account's repositories, which GitHub answers with 401 for an anonymous caller. Both gaps are written into the report rather than left as empty sections.

```bash
gosint scan octocat --anonymous      # force this mode even when a token is available
```

When the allowance runs out mid scan the collectors stop asking, record what they could not read, and the scan still returns. It does not sit waiting an hour for the window to roll over.

## Relationship ranking

`relations` answers "who does this account actually work with" with numbers. Each signal keeps its raw count, so the score can be recomputed or disputed:

| Signal | Weight | Why that weight |
|---|---:|---|
| co-author on a commit | 12 | Near proof of direct collaboration |
| following each other | 10 | Both sides opted in |
| pull request into their repository | 6 | Deliberate contribution into someone's own work |
| reviewed their pull request | 6 | Read and judged their code |
| shared repository | 5 | Both committed to the same codebase |
| shared organization | 4 | Institutional link |
| one way follow | 3 | Interest, not interaction |
| commented on a thread they opened | 2 | Took part in a conversation they started |
| a star, in either direction | 1 | Cheapest possible action, only meaningful in volume |

A co-author named by a real address rather than a GitHub privacy address is resolved by asking which account GitHub attributes commits from that address to. GitHub only attributes a commit to an account that has verified the address, so that is evidence of ownership.

Strength is read straight off the score and is **absolute**: 40 or more is strong, 20 moderate, 10 weak. It is deliberately not relative to the strongest relation in the report. The first version was, and one outlier wrecked it: an account with dozens of pull requests into a single repository pushed two accounts that follow each other and share a repository down to the lowest band.

A relation built only from stars or a one way follow is marked inferred. Shared code, or following each other, is marked as stated.

## Traps this tool is built around

Each was measured against the live API, not read in documentation.

1. **Fork pollution.** `search/commits?q=author:<login>` returned **410,364** results for an account with a few thousand real commits, because every fork re-counts the same commit. Everything is counted once per commit hash.
2. **The 1000 result ceiling.** Every search query dies at page 1001 with HTTP 422. Full pull request history is recovered by cutting the date range in half until each window holds fewer. A range can be given to the second, which was not obvious and not assumed at first: a day holding 72,490 results split into 36,965 and 35,525 by putting a time of day on each end. So a single very full day is not a wall. On a real day of 8,988 pull requests all 8,988 were read. What remains out of reach is more than 1000 results inside one second, or a history so large that planning it would exceed its budget of 240 counts, and the report says which.
3. **The events window.** `users/{u}/events/public` caps at 300 records, roughly five days for an active account. It is a live feed, not an archive.
4. **Attribution by patch.** Reading a commit's `.patch` looks like a free way to get an author address. For a merge commit it returns the patch series, and the address in it belongs to whoever wrote the merged commits. Addresses here come only from commits GitHub itself attributes to the account.
5. **People are not organizations.** Not every repository owner an account commits into is an organization. An owner GitHub types as a user is a person, and is never listed as a hidden membership.
6. **Not every 403 is a rate limit.** GitHub answers 403 to say "slow down" and also to say "no": a contributor list too large to serve, an organization behind single sign on. Read as a rate limit, one such refusal closed the whole allowance and failed every later request unsent. A refusal is now just a refusal.
7. **The repository list is not a list of owned repositories.** Asked for everything, GitHub also returns repositories the account was only added to. For one well known account that was 189 of 197. They are marked as such, and lend the target neither their stars nor their language.
8. **A profile address proves nothing.** The address on a profile is whatever its owner typed. Searching profiles for one well known address returned seven different accounts publishing it. An account that publishes the same address as the target is reported as a lead, never as the same person.

See [docs/FEASIBILITY.md](docs/FEASIBILITY.md) for the measured capability matrix, including what is permanently blocked.

## The web UI

`gosint serve` runs it locally, on loopback only. The local page lists the scans kept on the machine, opens any of them, and for an account scanned before shows what changed since the previous scan, in the same words `gosint diff` prints.

Loopback only means more than the listening address. A page open in your browser is also a loopback client, so the server checks that the request names a loopback host (which stops a hostile page pointing a domain of its own at `127.0.0.1` and reading the answers) and refuses API requests a browser says came from another site.

It is also deployable to Vercel:

```bash
npx vercel deploy --prod
```

The repository ships `vercel.json` and one small Go function per route under `api/`.

**A hosted deployment is not equivalent to the CLI, by design.** A serverless function has a wall clock limit (300 seconds on Vercel's Hobby plan), a read only filesystem, no cache between invocations, and it cannot stream. So the hosted path runs a bounded scan: commit and pull request history come from the search sample rather than a full walk, and the report says so in its own warnings.

A hosted scan runs **one collector per request**. The page holds the report so far and posts it back with each step, which is what lets it show a real log line as each collector returns, and gives every collector the platform's full time limit to itself. The server keeps no state, so the report it is handed is untrusted input: before a collector can build a request from it, every repository name and login in it is checked against the shape GitHub allows and anything else is dropped.

**One repository's commit history is on the page too**, under the username field: a repository as `owner/name`, and optionally one account. It is the same read `gosint repo` does, through `/api/repo`, with the same rule about other people's addresses: named an account, the answer carries that account's own addresses and commits; named none, it counts authors by the account GitHub links their commits to and carries nobody's address. The repository must be public, which the server establishes against GitHub's own record rather than trusting what it can see with its own token.

A hosted read is capped at 2,000 commits, which is what fits in one invocation with room to spare, and a history that stops there says so in its own warnings rather than coming back silently short. The command line reads 10,000 by default and has no wall clock. Locally, `gosint serve` reads the whole history and keeps it the way `gosint repo` does, so `gosint runs` lists it afterwards.

`gosint serve --hosted` runs that same stateless interface on your own machine, for testing it without deploying.

**Sharing a deployment.** A visitor who pastes their own token spends their own GitHub allowance. A visitor who does not spends something shared: GitHub's allowance for callers with no token, 60 requests an hour for everyone leaving through the same address, or the owner's own allowance if the deployment was given a token. So those scans are limited per visitor address, to about six an hour by default. A visitor past the limit is told so and told that their own token lifts it.

| Setting | Effect |
|---|---|
| `GOSINT_VISITOR_RUNS` | Collector runs one visitor may spend an hour on the shared allowance. A scan is one run per collector, and one repository history is five, because reading two thousand commits is twenty one requests where a collector spends a handful. `0` turns the limit off |
| a key value store attached to the project (`KV_REST_API_URL` and `KV_REST_API_TOKEN`, or the `UPSTASH_REDIS_REST_*` pair) | The count is shared by every instance, and the limit is exact |

Without a store the count is kept in the running instance. That stops one visitor scanning again and again, which is the ordinary case, but it does not hold across instances or a cold start. The store path is written to the documented REST interface and tested against a stand in for it, not against a live store. For a deployment meant for one person or one team, the platform's Deployment Protection in front of it is simpler than either.

Token handling on a hosted deployment: the visitor may paste their own token, which travels with each request in `X-GitHub-Token`, is never stored on the server and never logged. In the browser it is kept for the tab's lifetime unless the visitor ticks "Keep it on this device". With no token the scan still runs, on the anonymous plan above. Set `GITHUB_TOKEN` on the deployment only if you intend everyone who can reach the URL to spend your allowance.

The page renders text that scanned accounts control, so it treats a profile as adversarial input: links are rendered only for plain `http` and `https` addresses, a content security policy stops any injected script from running, and the Markdown and CSV exports neutralise formula and markup injection.

### Keeping scans, and serving one at `/{login}`

A deployment keeps nothing by default. A hosted scan lives in the visitor's browser and is gone when the tab closes, which is the right default and also means there is nothing to serve at a stable address.

Given a Postgres database it can keep finished scans and serve one at `/{login}`, with no scan running and no GitHub quota spent. The page says the scan's own date in its header: a stored report is a photograph, and a reader who takes it for the present is being misled by it. Every warning the scan recorded is carried through, and an account nothing is stored for gets a page that says so, with the scan form offered, rather than an empty report that would read as an account with nothing to find.

**Storing is a decision about publishing.** Every fact in a report is already public on GitHub. What is new is the aggregation: one URL that a search engine will index, holding an account's addresses, the time zone its commits imply, who it works with, what it removed from its branches and the names it used in earlier years. So an account is stored only when the operator names it, and a page carries `noindex` until somebody deliberately published it.

| Variable | Effect |
|---|---|
| `GOSINT_DATABASE_URL` | The Postgres database, as `postgres://...`. Unset means storing is off, which is the default and changes nothing about how a scan behaves |
| `GOSINT_PUBLISH` | Comma separated logins that may be stored and published. Empty or unset stores **nothing at all** |
| `GOSINT_PUBLISH_ALL` | `1` stores every finished scan instead of only the named ones. Those scans are readable at their address but are not published: they carry `noindex` and are not listed |
| `GOSINT_HOSTED_WRITE` | `1` lets a scan run from the page be stored. Off unless set, because a hosted scan is handed back by the browser between steps and cannot be told apart from a report somebody wrote. Without it the only way in is `gosint publish` |
| `GOSINT_ADMIN_TOKEN` | The bearer token `DELETE /api/stored?login=<login>` asks for, which removes an account and every scan of it. With no token configured that route refuses everything |
| `GOSINT_STORE_MAX_MB` | The most megabytes of stored reports the store may hold. Unset is 384, which fits about a thousand accounts and is a safe share of the gigabyte a small managed plan gives. `0` turns the ceiling off, for a database whose size is looked after elsewhere |

The connection string is a credential and belongs only in the environment: on the deployment, and in a git ignored `.env` locally. It is never written to a file in this repository, never logged, and never put in an error a visitor can see. Anything that shows a database failure strips it first, because the transport writes the address it was asking into its own error text.

A scan that could not be stored is still a scan. It comes back to the visitor with a note saying the copy was not kept, and nothing about the report itself changes. A deployment with no database behaves exactly as one that was never given storage.

Reading what is kept: `/{login}` is the newest scan, `/{login}/{id}` a particular one, `GET /api/stored?login=<login>&scans=1` lists which scans of an account are kept, and `GET /api/stored` lists the published accounts. Several scans of an account are kept and the page links between them, so two of them side by side are how a deployment shows change over time.

`gosint publish <user>` pushes the newest scan held on your machine to that database and marks its page as published; `gosint publish --remove <user>` deletes the account and every scan of it. It reads `GOSINT_DATABASE_URL` from the environment and says so plainly when none is set. This is the only way in by default. A hosted scan runs a collector at a time and the page holds the report between steps, so a deployment cannot tell a report its collectors produced from one a visitor wrote, and `/{login}` is an address that reads as what this tool found. `GOSINT_HOSTED_WRITE=1` opens that path for a deployment whose owner accepts it.

Removal, in words, for the page itself: an account that wants its page taken down asks the operator of that deployment, who runs `gosint publish --remove <user>` or sends the `DELETE` above. Both really delete the rows rather than hiding them.

#### How much it may hold

Measured: the largest finished scan of an active account is 1.9 MB of JSON and **362 KB stored**, after gzip. A thousand accounts with their newest scan are 0.35 GB; ten scans each would be 3.5 GB. So the store knows its own ceiling rather than finding out from the database in the middle of somebody's scan.

- **Before a write it asks what it holds**, in one query that reads no report, and decides from that.
- **Over the ceiling, an account already kept is still refreshed.** Its new scan replaces its oldest, so the total barely moves.
- **A new account is refused**, with a message saying the store is full, that nothing was removed, and how to make room. Nothing is ever removed to fit a stranger's scan: an address somebody may be linking to is not something to drop as a side effect.
- **The number of scans kept per account falls as the store fills**: ten while it is under a quarter full, down a step at a time to two at the ceiling, and past the ceiling only the newest. The rule lives in one place, `keepFor` in `internal/pgstore/ceiling.go`, with the reasoning beside it. The trim runs in the same transaction as the write, because a serverless deployment has no scheduler and so tidies as it writes.
- **The store records when an account was last read**, at most once a day for each, never for a reader whose own copy was still current, and never in a way that changes what anybody else's cache holds.

`gosint publish --prune` says how full the store is and lists what would go first: an account nobody published before one somebody did, and within each the one that has gone longest without a reader. It removes nothing. `gosint publish --prune --yes` removes the fewest of those accounts that bring the store back under its ceiling, in that order, and stops the moment there is room. Nothing anywhere removes an account on its own.

#### Serving a kept scan from the edge

A read of the store spends no GitHub allowance, so it is the only part of this that scales, and it is made to. Measured on the live deployment before this: the newest-scan answer, the one every reader of `/{login}` hits, was `no-store`, so a thousand readers were a thousand database reads of a 1.8 MB row for an answer that changes a few times a day.

| Answer | `Cache-Control` | `ETag` |
|---|---|---|
| The newest scan of a **published** account | `public, max-age=60, stale-while-revalidate=600` | yes |
| One scan by its id, published | `public, max-age=600` | yes |
| The published listing, and the kept scans of a published account | `public, max-age=60, stale-while-revalidate=600` | no |
| **Anything about an account nobody published** | `no-store` | no |
| Every refusal, every 404, and the removal route | `no-store` | no |

The tag is built from the scan's id, whether the account is published, and the revision of its row, so it changes when a new scan is published, when a page is published or taken back, and when a display name changes. A reader who sends it back gets `304 Not Modified` **without the report being read from the database at all**: the question costs three small columns. An account nobody published is `no-store` on every route and gets no tag, because the difference between a public document and one that is not has to be in the headers and not only in the `noindex` meta, which every answer still carries.

Nothing here sends `Vary`. Vercel's edge already keys on `Accept` and `Accept-Encoding`, and varying on anything a visitor controls would give nearly every request its own entry and undo the whole thing.

**A removed page can still be served from a cache for up to eleven minutes.** A removal cannot reach back into caches that already hold the page, and there is no purge to call from a function, so the bound is the life above: a minute fresh plus the ten the edge may serve stale while it fetches the 404 that replaces it, and ten minutes for one scan held by its id. That is why those numbers are minutes and not hours. The rows themselves are gone the moment the removal returns.

### Working on the UI

The UI is TypeScript and Tailwind, built with Vite.

```bash
cd web/ui
npm install
npm run dev        # proxies /api to a running `gosint serve`
npm run build      # type checks, then writes web/assets
```

Commit the rebuilt `web/assets` along with the source change.

## Rate limits

Measured, not assumed:

| Bucket | Limit | Window |
|---|---:|---|
| core | 5000 | per hour |
| graphql | 5000 points | per hour |
| search | 30 | per **minute** |
| code search | 10 | per **minute** |

Responses are cached in SQLite with ETag revalidation. A 304 costs no allowance at all: running the same scan twice measured 32 core requests cold and 0 warm, with identical output.

## Scope of use

This aggregates public data into a profile of a real person, and the aggregation is what makes it sensitive, not any single field. Keep it to authorized use: reviewing your own exposure, consented assessments, or a scoped engagement.

## License

MIT. See [LICENSE](LICENSE).
