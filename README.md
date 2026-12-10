# git-o-sint

OSINT tooling for Git and GitHub reconnaissance. Input is a single GitHub username; deterministic collectors (no AI) fan out across the GitHub REST, GraphQL and HTML surfaces and return a structured profile.

Two faces, one engine: a TUI and a Web UI consume the same typed records.

## Planned coverage

- Profile, keys, GPG bound emails, social accounts
- Every owned repository including forks and archived
- Public organizations and every repo inside them
- Cross repo commit and pull request contributions, including repos the user does not own
- Security advisories where the user is credited, with the affected repo and the credit role
- Releases and tags cut by the user
- Email harvesting and identity pivot to alternate accounts

## Feasibility

See [docs/FEASIBILITY.md](docs/FEASIBILITY.md) for the measured capability matrix, the three traps that break naive implementations (fork pollution, the 1000 result search ceiling, the 300 event window), the rate limit budget, and the proposed architecture. Every claim in it was verified against the live API, not recalled.

## Status

Analysis complete. Implementation not started.

## Scope of use

This aggregates public data into a profile of a real person. Keep it to authorized use: reviewing your own exposure, consented assessments, or a scoped engagement.

## License

MIT
