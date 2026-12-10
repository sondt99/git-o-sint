# git-o-sint

GitHub reconnaissance from a single username. Input a login, and deterministic collectors fan out across the GitHub REST, GraphQL and HTML surfaces to return a structured profile.

**No AI anywhere.** Every record comes from a measured probe against a real endpoint, and every record carries provenance saying whether it was `verified` or `inferred`.

Three faces, one engine: a CLI, a TUI and a Web UI all consume the same typed records.

## Install

```bash
go install github.com/sondt99/git-o-sint/cmd/gosint@latest
```

Or build from source:

```bash
git clone https://github.com/sondt99/git-o-sint && cd git-o-sint
go build -o gosint ./cmd/gosint
```

`gosint` reads `GITHUB_TOKEN`, `GH_TOKEN` or `GITOSINT_TOKEN`, and falls back to `gh auth token`.

**It also runs with no token at all**, on a much smaller budget. See below.

## Use

```bash
gosint scan torvalds                      # markdown report to stdout
gosint scan torvalds --format json        # full JSON
gosint scan torvalds --format csv --section relations
gosint tui torvalds                       # interactive terminal UI
gosint serve torvalds                     # local web UI on 127.0.0.1:7788
gosint runs                               # previous runs held in the cache
gosint show 3 --format md                 # re-render a stored run
```

## Running without a token

A token is not required, but it changes the scan enormously. Measured against the live API on 2026-12-11:

| | With a token | Anonymous |
|---|---:|---:|
| core REST | 5000 per hour | **60 per hour** |
| search | 30 per minute | 10 per minute |
| GraphQL | 5000 points per hour | **0, completely unavailable** |

The GraphQL figure is the one that matters. It is not a smaller budget, it is no access:

```console
$ curl -s https://api.github.com/rate_limit | jq .resources.graphql.limit
0
```

The contributions calendar is GraphQL only, and it is the backbone for "which repositories did this person commit to, including ones they do not own". Without a token that question cannot be answered at all, so `contribs` skips itself and says so in the report warnings rather than returning an empty section that looks like an empty truth.

### What still works with zero credentials

These cost no API quota whatsoever, because they are plain `github.com` pages rather than API calls:

| Source | Gives |
|---|---|
| `github.com/{user}.keys` | Public SSH keys. Used automatically in anonymous mode instead of the API endpoint |
| `github.com/{user}.gpg` | Public GPG key block |
| `github.com/{user}.atom` | The account's recent public activity feed, 30 entries |
| `github.com/advisories?query=credit:{user}` | Advisory credits. Verified working with no token |
| `github.com/{o}/{r}/commit/{sha}.patch` | Commit author email |

Plus the public REST endpoints, which do spend the 60 per hour budget: profile, repositories, organizations, gists, followers and following.

```bash
gosint scan octocat --anonymous      # force anonymous even if a token is available
```

A real anonymous run of `octocat` returned the profile, 197 repositories and 8 gists, and warned clearly about everything it could not reach.

## What it collects

| Collector | What it gets |
|---|---|
| `profile` | Identity, social links, SSH and GPG keys with their bound emails, gists |
| `orgs` | Public organizations, their repositories, and organizations **inferred** from the commit trail |
| `repos` | Every owned repository including forks and archived, with full metadata |
| `contribs` | Per year commit, PR, review and issue volume, including repositories the target does not own |
| `releases` | Tags and releases the target personally cut |
| `commits` | Per repository commit detail, deduplicated by SHA |
| `prs` | Pull requests authored anywhere, with merge state |
| `advisories` | Security advisories where the target is credited, with the affected repository and the credit role |
| `emails` | Addresses harvested from commits, GPG keys and the profile, plus identity pivots to alternate accounts |
| `relations` | Ranked interaction strength with every other account the scan touched |

## Relationship ranking

`relations` answers "who does this person actually work with", with numbers rather than vibes. Eight signals, each keeping its raw count so the score can be recomputed or disputed:

| Signal | Weight | Why that weight |
|---|---:|---|
| co-author on a commit | 12 | Near proof of direct collaboration |
| mutual follow | 10 | Both sides opted in |
| PR into their repository | 6 | Deliberate contribution into someone's own work |
| shared repository | 5 | Both committed to the same codebase |
| shared organization | 4 | Institutional link |
| one way follow | 3 | Interest, not interaction |
| starred their repository | 1 | Cheapest possible action, only meaningful in volume |

A score is an opinion, so the weights ship inside every record and the raw counts are never collapsed away. A relation built only from stars or a one way follow is labelled `inferred`; shared code or a mutual follow is labelled `verified`.

## Three traps this tool is built around

Each was measured against the live API, not read in documentation.

1. **Fork pollution.** `search/commits?q=author:example-user` returns **410,364** results for an account with a few thousand real commits, because every fork re-counts the same commit. Everything routes through a SHA level deduplicator, and `unique authored commits` is reported separately from `fork reach`.
2. **The 1000 result ceiling.** Every Search API query dies at page 1001 with HTTP 422. Pull request history is recovered by recursive date window bisection.
3. **The events window.** `users/{u}/events/public` caps at 300 records, roughly five days for an active account. It is a live feed, not an archive, so the backbone for history is the GraphQL contributions calendar instead.

See [docs/FEASIBILITY.md](docs/FEASIBILITY.md) for the full measured capability matrix, including what is permanently blocked.

## Rate limits

Measured, not assumed:

| Bucket | Limit | Window |
|---|---:|---|
| core | 5000 | per hour |
| graphql | 5000 points | per hour |
| search | 30 | per **minute** |
| code search | 10 | per **minute** |

Search is the bottleneck, so the design pushes work onto GraphQL and core. A complete scan of a heavy account fits inside one hourly quota. Responses are cached in SQLite with ETag revalidation, and a 304 costs no quota at all.

## Deploy the web UI on Vercel

```bash
npx vercel deploy --prod
```

The repository ships `vercel.json` and two Go functions under `api/`. The static front end is the same `web/assets/index.html` the local server uses, copied into `public/` at build time.

**A hosted deployment is not equivalent to the CLI, by design.** A serverless function has a hard wall clock limit (300 seconds on Vercel's Hobby plan), a read only filesystem and no cache between invocations. So the hosted path runs a bounded scan: per repository commit walks and pull request history are disabled, and the report says so in its own warnings rather than letting a partial result read as a complete one. A bounded scan of a 110 repository account measured 67 seconds.

Token handling: by default the viewer pastes their own personal access token, which is sent per request in `X-GitHub-Token`, never stored on the server and never logged. Set `GITHUB_TOKEN` on the deployment only if you intend everyone who can reach the URL to spend your quota.

## Scope of use

This aggregates public data into a profile of a real person, and the aggregation is what makes it sensitive, not any single field. Keep it to authorized use: reviewing your own exposure, consented assessments, or a scoped engagement.

## License

MIT
