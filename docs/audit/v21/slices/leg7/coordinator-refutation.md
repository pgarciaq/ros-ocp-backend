# Coordinator counter-read — `V21-LEG3-S19-03` (restart_count drops the VM row)

**Last verified:** 2026-12-09. Campaign #1159.

A boundary finding is only as good as its reading of the producer. This one
reads the producer's *averaging* helper and applies it to the wrong CSV, so the
claim is refuted — but the counter-read is recorded in full, because the
reasons it looked convincing are instructive.

## The claim

> When a VM's `restart_count` differs between the samples the operator averages
> into one hourly row (2 then 3 restarts gives `2.500000`), `parseOptionalInt32`
> rejects the value as non-integral, `parseVMRecord` returns an error, and the
> whole row is skipped, so that VM loses its CPU, memory and disk usage for the
> interval and its restart evidence never reaches the crash-loop check.

`librobne/csv/parse_vm.go:583` (`parseOptionalInt32`), filed P2, `asserted`.

## What is true about our side

Every step from the parser inward holds:

- `parseOptionalInt32` (`parse_vm.go:587-599`) tries `strconv.ParseInt`, falls
  back to `ParseFloat`, and returns `not an integer: %q` when `f != math.Trunc(f)`.
- `parseVMRecord` propagates it (`parse_vm.go:457-459`), so the caller sees an
  error for the row and the row contributes nothing.

If the value were fractional, the consequence the finding describes would
follow exactly.

## What is false about the producer side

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

## Verdict

**REFUTED.** The mechanism inside our parser is real and correctly described;
the input that would trigger it is not produced. Recorded as
`V21-LEG7-S19-03` with `verification: "refuted"` and `supersedes:
V21-LEG3-S19-03`.

## What survives, and what to do about it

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
