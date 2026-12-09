# V21 review brief — the contract every leg reads

Campaign: #1159. Plan: `docs/plans/v21-phase17-polish-review.md`.
Pins: ros-ocp-backend `1a5a9e4e..4b9ef1f2`; koku-ui `a909df3f..f1efa6d0`.
Nothing outside these targets is in scope, and a branch name is never acceptable
in a finding — cite the sha range or the file and line.

You are one leg of a multi-model adversarial review of the phase17 branch. The
purpose is to find **bugs, incoherencies, inconsistencies and gaps** in our own
code before it is replayed onto upstream by #944. Findings are filed, not fixed.

---

## 1. Get your material

Never describe a slice from memory or from a summary. Emit it:

```bash
cd /home/pgarciaq/dev/koku/ros-ocp-backend
python3 scripts/review/slices.py files <SLICE> --campaign v21   # the paths
scripts/review/slice-diff.sh <SLICE> v21                        # the pinned diff
```

The diff is the *changed* lines. Reviewing a change means reading **the whole
function it lands in**, plus its callers (`grep -rn "<symbol>" --include=*.go`),
not only the `+` lines: a change is wrong in the context it lands in.

A slice is small enough to read completely. If it is not, say so and report
partial coverage rather than skimming.

## 2. Rules that are binding

- **Read-only.** No edits to tracked files, no `git add`/`commit`/`stash`, no
  branch changes. Your only writes are your two output files (§5).
- **No `go test`, no containers, no `make test`, no mutation runs.** The
  mutation procedure edits the same files other legs are reading, and the
  testcontainer keyring budget is shared (#902). Cite an existing mutation table
  instead. A read-only probe is allowed: a standalone script under
  `/tmp/opencode/`, `go vet`, `go build` of an isolated file, `python3 -c`.
- **No cluster access**: no `oc`, no sshuttle, no live services.
- **Do not open `docs/audit/`.** Prior reports anchor a reviewer into an earlier
  model's mental set, which is what this campaign exists to escape. `docs/audit/`
  is input to the fix leg only, and that leg is told so explicitly. The two
  exceptions are this brief and your own output files — never another leg's read
  log or findings, and never V20's `merge.md`/report.
- **Never weaken a claim to make it fit.** A finding you cannot substantiate is
  written as `asserted` with the check that would settle it named — that is a
  legitimate result. A finding invented to fill a slice is not.

## 3. The four dimensions worth reading for

1. **Correctness under real input** — empty, one row, many rows, a missing
   column, a duplicated key, a null where a value is expected, a value outside
   the assumed range, a time zone at a month boundary, unicode in a name.
2. **Coherence across surfaces** — the handler, the `openapi.json` entry, the
   query parameter, the documented contract (`docs-site/`), the ADR, the robne
   CLI parity, the UI consumer. The same fact stated two ways is a finding.
3. **Invariants that must hold** — tenant/org scoping on every read, money and
   rate units, rounding and truncation that must not compound, ordering that
   pagination depends on, idempotency of an upsert, a metric that must equal the
   sum of its parts.
4. **Failure paths** — a swallowed error, a partial result reported as complete,
   a default that hides a missing value, a retry that repeats a side effect, a
   resource that leaks on the error branch.

## 4. Severity — the bar is impact, not proximity

| Severity | Means |
|---|---|
| **P1** | wrong recommendation or wrong cost served to a user; data loss or corruption; a tenant seeing another tenant's data; a crash on a normal input |
| **P2** | a demonstrated wrong outcome on a plausible input, or a contract that misleads a consumer into a wrong result. **P2 needs demonstrated user impact** — name who gets the wrong answer and when |
| **P3** | latent, theoretical, cosmetic, or a test that cannot fail. Batched by mechanism, not filed individually |

`security` needs confidentiality or integrity impact, not auth-path proximity.
"Could be a problem if…" is P3 unless you can name the input that triggers it.

## 5. Output — two files, no prose essays

```
docs/audit/v21/slices/<leg>/<SLICE>.md      # read log
docs/audit/v21/findings/<leg>/<SLICE>.jsonl # one JSON object per line
```

**The read log is mandatory even with zero findings.** It records what you
opened, what you checked and found fine, and what you could not check. A slice
with no read log is a slice nobody can trust. Keep it short: files opened,
claims tested, verdicts.

**Findings record** — the schema is enforced by the validator:

```json
{"id":"V21-LEG1-S09-01","slice":"S09","leg":"leg1","model":"glm-5-3",
 "lens":"saboteur","severity":"P2","title":"one line",
 "file":"internal/engine/correlate/sleep.go","line_start":214,"line_end":243,
 "claim":"When <condition>, <observable wrong outcome>",
 "mechanism":"why the code produces it, line by line",
 "evidence_kind":"code-path","reproduction":"","verification":"asserted",
 "supersedes":null}
```

- `claim` must name a **condition** and an **observable wrong outcome** (≥ 40
  chars). "looks suspicious", "could be improved", "no test for this" fail.
- `mechanism` must say why the code produces the claim (≥ 20 chars).
- `evidence_kind` ∈ `code-path | executed | doc-only`.
- `verification` ∈ `asserted | reproduced | refuted`. `reproduced` requires a
  runnable `reproduction` — no `n/a`, no "by inspection".
- One claim per record. Two wrong outcomes are two records.

Validate before you finish:

```bash
python3 scripts/review/validate-findings.py --campaign v21
```

## 6. Lenses — which question you are answering

| Lens | The question | Never does |
|---|---|---|
| **saboteur** | how does production break this? adversarial input, failure path, concurrency, boundary | propose refactors |
| **contract** | does every artifact still describe the code — `openapi.json` ↔ handler ↔ `docs-site/` ↔ ADR ↔ robne CLI | judge style |
| **boundary** | does the other side send what we parse — koku producer fields, operator query set, CSV columns | audit the other repo |
| **coverage** | every changed path mapped to exactly one slice, nothing unmapped, nothing double-claimed | judge a finding |
| **breadth** | mechanical classes over every changed file: swallowed errors, unbounded growth, missing pagination, dead code, panic paths | adjudicate |
| **fix** | for a V20 finding: is the named mechanism closed, partially closed, bypassed, or reverted | re-file the original finding |
| **tie-break** | given a claim, a file and a line, is it true | see any leg's reasoning |

## 7. Budgets

- **25 turns per slice.** Hitting it means you report partial coverage — the
  read log says what you did not reach. Do not loop.
- One slice per session unless the coordinator says otherwise.
- If your slice turns up a P1 outside it, record it and say so; do not wander.
