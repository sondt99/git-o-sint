# Changes for octocat: run 4 (2026-11-01 09:30 UTC) to run 9 (2026-12-01 14:05 UTC)

## Read this first

- The two scans did not report the same gaps. Collectors that warned in one scan and not in the other: repos. A record can appear or vanish only because one scan read less than the other, so weigh the changes below against the warnings quoted here.
  - older scan only, repos: owned repository list truncated to 100 by MaxRepos: the inventory is incomplete
  - newer scan only, repos: language breakdown missing for 2 repository\(ies\)

Each scan lists its own warnings in full: `gosint show 4` and `gosint show 9`.

## Repositories

**Newly visible: 1.** A repository comes into view when it is created, made public, renamed or transferred in. Its creation date tells a new one from an old one that surfaced.

- octocat/new-tool (owned, created 2026-11-20)

**No longer visible: 1.** That can mean deleted, renamed, transferred or made private. The scans cannot tell which, so none of them is claimed.

- octocat/my\_repo (owned, created 2024-02-02)

## Relationships

| Account | Score | Change | Strength |
|---|---|---:|---|
| a-friend | 12 to 18 | +6 | weak to moderate |
| octocat-alt | 30 to 22 | -8 | moderate |

---

Compared by gosint. Public data only.
