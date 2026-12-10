## What this changes

<!-- One paragraph. What behaviour is different after this merges. -->

## Why

<!-- The problem, not the patch. Link the issue if there is one. -->

Closes #

## Evidence

<!--
REQUIRED for anything touching a collector.

This project does not accept claims about GitHub behaviour without a call and its output.
Show the before and after against a real public account.
-->

```console
$ 
```

## Checklist

- [ ] `go build ./...` passes
- [ ] `go vet ./...` is clean
- [ ] `gofmt -l .` prints nothing
- [ ] `go test ./...` passes
- [ ] No em-dash and no en-dash anywhere in the diff: `grep -rnP '[\x{2013}\x{2014}]' --exclude-dir=.git --exclude-dir=node_modules .`
- [ ] No new third party dependency, or the dependency is justified in the description
- [ ] Every new record carries provenance, with `verified` or `inferred` set honestly
- [ ] Degraded paths call `t.Warn(...)`, so an empty section is never mistaken for an empty truth
- [ ] No token, and no third party personal data, committed or pasted in this PR

## Quota impact

<!-- Calls added per scan, and which bucket. Write "none" if this does not touch collection.
     Remember: search is 30 per MINUTE and is the bottleneck. -->
