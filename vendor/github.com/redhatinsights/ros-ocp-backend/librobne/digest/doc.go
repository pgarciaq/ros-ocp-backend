// Package digest computes exact in-memory percentiles (sort + nearest-lower-rank).
// ComputeDigest and ComputeWeightedDigest operate on sample slices, not SQL
// daily rows. Not t-digest. The weighted path takes parallel weights and
// applies the same inclusive index convention; uniform weights of any scale
// reproduce ComputeDigest exactly (#1017). CSV ingest must pass a callback
// rather than import bhschedule.
package digest
