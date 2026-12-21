# Docs Page Budget and Inline-HTML Scanner Design (#1237)

**Status:** Implemented; verification evidence recorded in the execution ledger
**Date:** 2026-12-21
**Issue:** https://github.com/pgarciaq/ros-ocp-backend/issues/1237
**Predecessor:** #1236, commit `44fffbf97e8d04390556e0a2b5746c8239969133`

## Problem

`#1236` made Markdown reads bounded and no-follow, but its accepted 2 MiB
ceiling still leaves two residual CI-availability paths:

1. `INLINE_HTML_RE = re.compile(r"</?[^>]+>")` rescans suffixes. A heading of
   160,012 bytes containing unmatched `<` took 7.91 seconds in the recorded
   probe; the work grows approximately quadratically.
2. A regular 2 MiB file can expand into enough derived lines, heading IDs, or
   link work to exceed the scanner's practical memory/CPU envelope. The four
   measured cases are in the issue.

The impact is CI availability only. The demonstrated paths do not execute
code, expose secrets, or write outside the workspace.

## Owner decisions

These decisions were made before planning and are the contract for the
implementation:

| Decision | Approved value |
|---|---|
| Maximum Markdown page size | **1 MiB = 1,048,576 bytes**, inclusive |
| Address-space budget for resource fixtures | **100 MiB** |
| CPU budget for a valid accepted page | **10 seconds** |
| Exactly 1,048,576 bytes | Accepted |
| 1,048,577 bytes or more | Rejected before content parsing |
| Oversize finding | Names the path, actual byte count, limit, and says **“split this page into smaller pages”** |
| Inline-HTML remediation | Replace the regex with a linear scanner; size limiting alone is not sufficient |
| Build behavior | Oversized pages must stop HTML and PDF generation, not merely make `make docs-lint` red |
| Dependencies/permissions | No new runtime dependency, workflow permission change, or production runtime path |

The current largest published page, `docs-site/changelog.md`, is 495,210 bytes.
The ceiling therefore leaves approximately 2.1x headroom while bounding the
accepted-input work demonstrated in #1237.

## Scope

### In scope

- Lower the single scanner byte ceiling from 2 MiB to 1 MiB without weakening
  the existing no-follow, descriptor-checking, bounded-read behavior.
- Preserve exact current `INLINE_HTML_RE.sub("", text)` matching semantics with
  a linear-time scanner.
- Add a cheap page-budget-only mode to the existing scanner so build entry
  points reuse the same bounded reader rather than a second path-based size
  check.
- Run that mode before MkDocs HTML and PDF builds, including direct local
  `docs-pdf.sh`/`make` paths and `SKIP_GENERATE=1`.
- Add deterministic regression fixtures for the issue's four cases, the exact
  byte boundary, semantic equivalence, and build wiring.
- Remove the dense-link path's repeated lexical/path work without changing
  link validity, per-occurrence resolution, or anchor race checks.
- Record `/usr/bin/time -v` user CPU and peak RSS before/after on the live
  corpus and each fixture.
- Update the contributor contract and changelog.

### Non-goals

- Reopening the four defects fixed by #1236.
- Reopening #1232's table grammar.
- Replacing the Markdown parser.
- Rewriting derived line/heading storage. At the approved 1 MiB ceiling the
  measured line/heading cases fit within 100 MiB, so those are resource
  controls, not defect fixes.
- Changing which dense links are valid or skipping per-occurrence resolution
  and race checks. The accepted optimization caches only semantics-preserving
  lexical/path work; the measured old scanner times out on the valid dense-link
  fixture while the new one completes.
- IQE, SNO, browser, deployment, or release work.

## Design

### One budget, enforced by the existing reader

`scripts/check-docs-lint.sh` keeps one `MAX_MARKDOWN_BYTES` constant, now
`1024 * 1024`. The existing stat checks reject larger files before opening or
reading their content, the bounded read catches a lying/racing `st_size`, and
exactly-limit input stays accepted.

The normal oversize diagnostic becomes actionable, for example:

```text
docs-site/example.md: too large (1,048,577 bytes; limit 1,048,576 bytes); split this page into smaller pages
```

A file whose metadata understates its size retains the existing “read bound”
signature and reports that the actual size is greater than the limit; the
reader still stops at `limit + 1` bytes.

`read_markdown_snapshot()` gains a `decode_contents: bool = True` parameter.
The budget-only build gate passes `False`, so it validates and drains the
bounded snapshot without decoding/universal-newline allocation. Full lint keeps
the current decoding behavior.

### Page-budget-only mode

The existing script gains:

```text
./scripts/check-docs-lint.sh --page-budget-only
```

This mode uses the same no-follow discovery and snapshot reader over
`docs-site/`, reports the same unsafe/oversize diagnostics, and exits hard even
if `DOCS_LINT_SOFT=1` is present. It performs no link, anchor, table, ADR, or
Class A parsing. The mode exists to prevent an oversized page reaching a
renderer; it is not a second implementation of the size rule.

### Linear inline-HTML stripping

For this specific regular expression, the optional slash does not change match
existence: any character other than `>` can satisfy `[^>]+`, including `/`.
The scanner therefore finds each `<`; when the next character is not `>` and a
later `>` exists, it removes that whole span. A `<` followed immediately by
`>` is copied literally, and scanning resumes at the next character. No suffix
is searched twice.

The implementation must be differentially checked against Python's
`re.compile(r"</?[^>]+>").sub("", text)` on targeted valid corpus cases and
on the live documentation corpus. The important edge cases include `<>`,
`</>`, `<<>>`, `<<>`, `<>>`, unmatched `<`, `>` inside quoted attributes, and
newlines inside a tag-like span.

### Dense-link path work

The valid dense-fragment-link control exposed a second pre-fix timeout: repeatedly
resolving the same lexical path and URL components grew with the number of links
on the page. The implementation caches only semantics-preserving lexical work:
repo-relative path splitting, docs-site lexical confinement, URL path/fragment
parsing for bounded-length URLs, and per-page source-directory setup. Actual
link resolution still occurs per occurrence, and the no-follow stat/race checks
remain in force. Long URLs bypass the bounded caches rather than becoming
retained per-page state. The valid dense-link fixture must pass on the new
scanner; the measured pre-fix timeout is evidence for this optimization, not a
control that both scanners pass.

### Build gates

The budget-only mode is wired at every renderer entry point:

- `docs-lint` already enforces the budget in its full pass.
- `Makefile` gets a `docs-page-budget` target and makes `docs-build` and
  `docs-serve` depend on it.
- `.github/workflows/docs.yml` runs the budget check after generated docs are
  refreshed and before `mkdocs build`.
- `.github/workflows/docs-pdf.yml` runs the budget check after generated docs
  are refreshed and before the book build.
- `scripts/docs-pdf.sh` checks after `maybe_generate_docs`, including when
  `SKIP_GENERATE=1`. A local single-section call checks once; `all` checks once,
  not once per book. A PDF matrix section intentionally checks twice: the
  explicit workflow gate plus the script's mandatory direct-entry guard.
- Both renderer workflows include `scripts/check-docs-lint.sh` in their path
  filters so a budget-gate change cannot skip the workflows it protects.

No renderer is invoked when the check fails.

## Verification contract

### Fixtures

Every availability case runs in its own process group with a timeout and an
explicit 100 MiB address-space limit. Valid page cases use a 10-second wall
budget and a 10-second user+system CPU assertion. The fixtures are:

| Fixture | Exact construction | Expected classification |
|---|---|---|
| Exact boundary | 1,048,576 bytes, valid plain text | Accepted |
| One byte over | 1,048,577 bytes, valid plain text | Rejected with actual size, limit, split guidance |
| Inline HTML | Exactly 1 MiB heading containing unmatched `<`, plus `[x](#x)` to force heading-ID evaluation | New scanner completes; pre-fix scanner times out |
| Decoded lines | `b"a\n" * (1 MiB / 2)` | Valid resource control; completes within 100 MiB / 10 s |
| Heading IDs | Exactly 1 MiB of repeated `# a\n`, then a valid same-page `#a` link and padding | Valid resource control; completes within budget |
| Dense fragment links | Exactly 1 MiB heading line of repeated `[a](target.md#x)`, `target.md` containing `# x`, and padding | New scanner completes; pre-fix scanner times out |
| Semantic corpus | Targeted tag-like strings from the design above | New scanner produces the reference heading IDs |

The existing max-size table/code-span/corpus controls move to the 1 MiB
constant. They remain resource controls; they are not claimed as pre-fix
failures.

### Mutation controls

The pre-fix scanner is pinned before implementation at
`/tmp/opencode/1237-prefix-check-docs-lint.sh` (SHA-256
`016a361c0ac49a4b79da6daa05601a44d0d46aea8d6c39ecb82a61d496f55cb8`).
Targeted tests run through `DOCS_LINT_TEST_SCRIPT`:

- The unmatched-`<` regression must fail on the pre-fix scanner by
  process-group timeout, for the CPU mechanism.
- The 1 MiB + 1 byte boundary must fail on the pre-fix scanner because the old
  scanner accepts it.
- Valid resource controls must pass on both scanners except the measured
  dense-link regression: the pre-fix scanner times out and the new scanner
  completes. Any other result is investigated rather than presented as a
  regression.

### Differential and resource evidence

- Compare old/new full-lint output on the live corpus and a synthetic valid
  inline-HTML corpus. Output must be identical after normalizing only the
  scanner path/temporary root.
- Use `/usr/bin/time -v` for each fixture and for the live full lint, old and
  new. Record user CPU, system CPU, wall time, and maximum RSS. Do not claim a
  speedup or memory improvement that the log does not show.
- Run the targeted Go tests, `make test-short`, `make lint`, `make docs-lint`,
  `make docs-drift`, `make docs-sync-check`, `make docs-check-generated`,
  `make docs-pdf-nav-check`, `git diff --check`, and the existing HTML/PDF
  build paths available in the environment.
- CI, IQE, SNO, browser, deployment, and release outcomes are reported only
  after they actually run.

## Cost

Developer/CI tooling only. The scanner change reduces the maximum accepted
input from 2 MiB to 1 MiB. The build gate adds one bounded metadata/read pass
over `docs-site/` per HTML build and per local PDF script invocation (the `all`
PDF path checks once). The PDF workflow matrix deliberately makes two passes
per section: the visible workflow gate and the script's direct-entry guard.
The per-check and after-only build-gate costs must be measured before
completion. There is no production runtime cost.
