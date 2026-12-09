# Coordinator counter-reads

**Last verified:** 2026-12-09. Campaign #1159.

Two claims were overturned after they were filed, each by a counter-read that
took one command. Both are recorded in full, because the reason each looked
convincing is the reason the next leg will make the same mistake: one read *a*
producer path rather than *the* producer path, the other compared two numbers
without applying the filter that produced one of them.

| Refuted | Supersedes | The one-line refutation |
|---|---|---|
| `V21-LEG7-S19-03` | `V21-LEG3-S19-03` | the averaged `restart_count` is written to a report that has no such column |
| `V21-LEG7-S30-02` | `V21-LEG2-S32-02` | the generated ADR count is correct; the 353rd entry is `README.md`, which the generator excludes |

## 1. `V21-LEG3-S19-03` — restart_count drops the VM row (REFUTED)

A boundary finding is only as good as its reading of the producer. This one
reads the producer's *averaging* helper and applies it to the wrong CSV, so the
claim is refuted — but the counter-read is recorded in full, because the
reasons it looked convincing are instructive.

### The claim

> When a VM's `restart_count` differs between the samples the operator averages
> into one hourly row (2 then 3 restarts gives `2.500000`), `parseOptionalInt32`
> rejects the value as non-integral, `parseVMRecord` returns an error, and the
> whole row is skipped, so that VM loses its CPU, memory and disk usage for the
> interval and its restart evidence never reaches the crash-loop check.

`librobne/csv/parse_vm.go:583` (`parseOptionalInt32`), filed P2, `asserted`.

### What is true about our side

Every step from the parser inward holds:

- `parseOptionalInt32` (`parse_vm.go:587-599`) tries `strconv.ParseInt`, falls
  back to `ParseFloat`, and returns `not an integer: %q` when `f != math.Trunc(f)`.
- `parseVMRecord` propagates it (`parse_vm.go:457-459`), so the caller sees an
  error for the row and the row contributes nothing.

If the value were fractional, the consequence the finding describes would
follow exactly.

### What is false about the producer side

The operator writes **two** VM reports, and the averaging helper feeds the one
ROS does not parse.

1. `averageVMSamples` (`koku-metrics-operator/internal/collector/vm_collector.go:199-231`)
   does average `restart_count` — it is in `numericKeys` (`:210`) — into
   `floatToString(sum/count)`, and `floatToString` is
   `strconv.FormatFloat(f, 'f', 6, 64)` (`collector.go:58-61`), so `2.500000`
   would indeed be emitted **if this value were written**.
2. It is not. `buildHourlyVMRow` (`vm_collector.go:157-205`) reads `avgSample`
   for CPU, memory and disk only; it never assigns `row.RestartCount`.
3. `vmRow` (`types.go:286-317`) has no `restart_count` field at all, and its
   `csvHeader()`/`csvRow()` do not emit the column. So the averaged
   `restart_count` is computed and discarded — dead work inside the producer.
4. The CSV our parser reads is the **ROS usage** report: `parse_vm.go`'s header
   (`interval_start, interval_end, vm_name, namespace, node_name, guest_os, …,
   restart_count, gpu_count, …`) matches `rosVMRow.csvHeader()`
   (`types.go:905-946`) column for column, and does not match `vmRow`'s.
5. `rosVMRow` rows are built in `collectVMQuarterHour` (`vm_collector.go:77-85`)
   by `getStruct(val, &usage, …)` — a `mapstructure.Decode`
   (`collector.go:115-121`) straight from `vmResults`, which is the raw result
   of `getQueryResults(c.TimeSeries.End, rosVMQueries, …)`
   (`vm_collector.go:55-59`). No averaging step touches it.
6. The raw value is integer-valued by construction: `ros:vm_restart_count`
   (`queries.go:61`) is
   `sum by (…) (clamp_min(changes(kubevirt_vmi_phase_transition_time_seconds{phase='Running', …}[15m]) - 1, 0)) * on (…) group_left() max by (…) (kubevirt_vmi_info{phase='running'})`
   — `changes()` is a count, `clamp_min(… - 1, 0)` and `sum` keep it integral,
   and `max(kubevirt_vmi_info{phase='running'})` is 0 or 1.

So the fractional value never reaches the column the parser reads. `restart_count`
arrives integral (or empty, which `parseOptionalInt32` returns as `(nil, nil)` —
no error, no dropped row).

### Verdict

**REFUTED.** The mechanism inside our parser is real and correctly described;
the input that would trigger it is not produced. Recorded as
`V21-LEG7-S19-03` with `verification: "refuted"` and `supersedes:
V21-LEG3-S19-03`.

### What survives, and what to do about it

- The operator computes an average for a field it never writes
  (`averageVMSamples`'s `restart_count` entry → `vmRow` has no such column).
  That is a producer-side oddity worth one line in the report as an
  observation, not a finding against us, and not a reason to relax the parser.
- The all-or-nothing row rejection remains a legitimate design question —
  one malformed field discards twenty good measurements — but it is P3
  robustness, not a live data-loss path, and it should be argued on its own
  merits rather than on this premise.
- The boundary lens did its job: it read *a* producer path rather than *the*
  producer path. The counter-check that caught it was naming which CSV the
  parser's header actually matches, which took one comparison and would have
  saved a fix cycle if applied by the filing leg.

## 2. `V21-LEG2-S32-02` — the generated ADR page is stale and `docs-check-generated` fails (REFUTED; a narrower P3 survives)

### The claim

> Adding ADR-0361 and its index row without regenerating
> `docs-site/architecture/adrs.md` leaves the docsgen `adr-count` block at 352
> while `docs/adr` contains 353 numbered `.md` files at `4b9ef1f2`, so
> `make docs-check-generated` (the gate the Documentation workflow runs) fails
> and the published ADR index has no 0361 entry.

Filed P2 against `docs/adr/README.md:368`, `asserted`.

### What is false

`RenderADRCount` (`internal/docsgen/render.go:431-446`) counts a directory
entry only when its first four characters are digits **and** its fifth is a
hyphen:

```go
if e.Name()[0] >= '0' && e.Name()[0] <= '9' && e.Name()[4] == '-' { count++ }
```

`docs/adr/README.md` fails that test at the fifth character. So the three
numbers the claim compares are not comparable:

| Number | What it is |
|---|---|
| **352** | numbered ADR files at the pin, by the generator's own filter |
| **353** | entries in `git ls-tree 4b9ef1f2 docs/adr/` — 352 ADRs + `README.md` |
| **352** | the value the committed marker block renders |

352 = 352. `make docs-check-generated` exits 0 on HEAD, and HEAD is identical
to the pin for both files (`git diff 4b9ef1f2..HEAD -- docs/adr docs-site/architecture/adrs.md`
is empty). No gate is red, and the published page is not stale.

The filing leg ran the tree listing and the rendered count and compared them
without applying the filter that produced the rendered count.

### What survives

The **hand-maintained** table below the marker is a different surface, and it
is genuinely behind: 64 rows, last row ADR-0359, while `0360` and `0361` exist
on disk. So the published index does omit the two newest ADRs — as a hand-kept
table that no generator checks, not as a failing gate.

That is a P3 coherence item, and the correct statement of it is "the table
stops at 0359", not "the build is red".

### Verdict

**REFUTED** as filed, recorded as `V21-LEG7-S30-02` with `verification:
"refuted"` and `supersedes: V21-LEG2-S32-02`. The id is S30 because the refuted
file is the generated page, which the slice map assigns to S30; the superseded
finding was filed against `docs/adr/README.md` (S32).

### What this changes

- Issue #1165 was filed from the report's summary and carried the gate claim in
  its title. It was corrected on creation-plus-minutes: title and body edited to
  drop the false half, with the correction recorded in a comment rather than
  silently.
- The report's totals move by one record (186, `refuted` 3) and its Appendix A
  gains a P3 under S30. Its prose never asserted the gate failure, so only the
  counts change.
- The counter-read is cheap and mechanical: run the gate. A finding that says a
  gate is red should be filed with the gate's output attached, the same way a
  `reproduced` finding attaches its probe.
