package csv

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// LoadResult is ROS container, namespace, storage, VM, cluster-quota, snapshot, and SLO rows collected from a file, directory, or tarball.
type LoadResult struct {
	Rows             []Row
	NamespaceRows    []NamespaceRow
	PVCRows          []PVCRow
	VMRows           []VMRow
	VMPVCRows        []VMPVCRow
	VMGPURows        []VMGPURow
	ClusterQuotaRows []ClusterQuotaRow
	SnapshotRows     []SnapshotRow
	SLORows          []SLORow
	APITaxRows       []APITaxRow
	NodepoolRows     []NodepoolRow
	HCPCapacityRows  []HCPCapacityRow
	Files            []string
	CostOnlySkipped  []string
	RowsSkipped      int // unparseable data rows (bad numbers/timestamps); not cost-only files
	// Warnings carry file-level poison (capacity today): the file was
	// recognized but could not be parsed. The W4 dispatch contract makes
	// a poisoned capacity file non-fatal — it must never gate other
	// entities — so poison lands here instead of an error (#700).
	Warnings []LoadWarning
	// HCPCapacitySkips carries the per-row skip reasons from capacity
	// parsing (validate surfaces them; RowsSkipped keeps the count).
	HCPCapacitySkips []RowSkip
	// Manifest holds the tarball/dir manifest.json when present (nil for
	// single-CSV inputs, absent or corrupt manifests).
	Manifest *Manifest
}

// LoadWarning is one file-level poison notice: a recognized file whose
// parse failed. Kind is the producing family ("hcp_capacity" today).
type LoadWarning struct {
	File   string
	Kind   string
	Reason string
}

// ErrNoROSFiles means the input had no ROS container, namespace, storage, VM, cluster-quota, snapshot, or SLO CSV the parser could use.
var ErrNoROSFiles = errors.New("no ROS container, namespace, storage, VM, cluster-quota, snapshot, or SLO CSV found")

// ErrCostOnlyInput means every candidate file was a cost-management CSV, not ROS.
type ErrCostOnlyInput struct {
	Files []string
}

func (e *ErrCostOnlyInput) Error() string {
	return fmt.Sprintf("cost-only CSV is not ROS container input (missing ROS columns): %s", strings.Join(e.Files, ", "))
}

// ErrAmbiguousInput means one directory holds payloads (.tar.gz/.tgz) *and*
// their extracted CSVs. Loading both would count the same rows twice, and
// the CLI has no basis to prefer one form, so the operator must choose
// (#974).
type ErrAmbiguousInput struct {
	Dir      string
	Payloads []string
	CSVs     []string
}

func (e *ErrAmbiguousInput) Error() string {
	return fmt.Sprintf(
		"ambiguous input directory %s: holds payloads (%s) and extracted CSVs (%s); "+
			"loading both would count the same rows twice — keep one form, or pass a single .tar.gz",
		e.Dir, strings.Join(e.Payloads, ", "), strings.Join(e.CSVs, ", "),
	)
}

func (r LoadResult) hasROS() bool {
	if len(r.Rows) > 0 || len(r.NamespaceRows) > 0 || len(r.PVCRows) > 0 ||
		len(r.VMRows) > 0 || len(r.VMPVCRows) > 0 || len(r.VMGPURows) > 0 ||
		len(r.ClusterQuotaRows) > 0 || len(r.SnapshotRows) > 0 || len(r.SLORows) > 0 || len(r.APITaxRows) > 0 || len(r.NodepoolRows) > 0 ||
		len(r.HCPCapacityRows) > 0 {
		return true
	}
	// Header-only snapshot inventory still counts so --plugins snapshot can
	// emit an empty sibling instead of ErrNoROSFiles.
	for _, name := range r.Files {
		if ClassifyFilename(name) == KindSnapshot {
			return true
		}
	}
	return false
}

func mergePart(out *LoadResult, part LoadResult) {
	out.Rows = append(out.Rows, part.Rows...)
	out.NamespaceRows = append(out.NamespaceRows, part.NamespaceRows...)
	out.PVCRows = append(out.PVCRows, part.PVCRows...)
	out.VMRows = append(out.VMRows, part.VMRows...)
	out.VMPVCRows = append(out.VMPVCRows, part.VMPVCRows...)
	out.VMGPURows = append(out.VMGPURows, part.VMGPURows...)
	out.ClusterQuotaRows = append(out.ClusterQuotaRows, part.ClusterQuotaRows...)
	out.SnapshotRows = append(out.SnapshotRows, part.SnapshotRows...)
	out.SLORows = append(out.SLORows, part.SLORows...)
	out.APITaxRows = append(out.APITaxRows, part.APITaxRows...)
	out.NodepoolRows = append(out.NodepoolRows, part.NodepoolRows...)
	out.HCPCapacityRows = append(out.HCPCapacityRows, part.HCPCapacityRows...)
	out.Files = append(out.Files, part.Files...)
	out.CostOnlySkipped = append(out.CostOnlySkipped, part.CostOnlySkipped...)
	out.Warnings = append(out.Warnings, part.Warnings...)
	out.HCPCapacitySkips = append(out.HCPCapacitySkips, part.HCPCapacitySkips...)
	out.RowsSkipped += part.RowsSkipped
}

func finishLoad(out LoadResult) (LoadResult, error) {
	if out.hasROS() || hasCapacityAttempt(out) {
		return out, nil
	}
	if len(out.CostOnlySkipped) > 0 {
		return LoadResult{}, &ErrCostOnlyInput{Files: out.CostOnlySkipped}
	}
	return LoadResult{}, ErrNoROSFiles
}

// hasCapacityAttempt reports whether a capacity file was recognized at
// all — parsed rows, a poison warning, or a header-only file (the snapshot
// precedent). Gated to capacity: no behavior change for other kinds.
func hasCapacityAttempt(r LoadResult) bool {
	for _, w := range r.Warnings {
		if w.Kind == "hcp_capacity" {
			return true
		}
	}
	for _, name := range r.Files {
		if ClassifyFilename(name) == KindHCPCapacity {
			return true
		}
	}
	return false
}

func isMissingRequiredColumns(err error) bool {
	var (
		ros  *MissingROSColumnsError
		ns   *MissingNamespaceColumnsError
		st   *MissingStorageColumnsError
		vm   *MissingVMColumnsError
		pvc  *MissingVMPVCColumnsError
		gpu  *MissingVMGPUColumnsError
		crq  *MissingClusterQuotaColumnsError
		snap *MissingSnapshotColumnsError
		slo  *MissingSLOColumnsError
		tax  *MissingAPITaxColumnsError
		np   *MissingNodepoolColumnsError
	)
	return errors.As(err, &ros) ||
		errors.As(err, &ns) ||
		errors.As(err, &st) ||
		errors.As(err, &vm) ||
		errors.As(err, &pvc) ||
		errors.As(err, &gpu) ||
		errors.As(err, &crq) ||
		errors.As(err, &snap) ||
		errors.As(err, &slo) ||
		errors.As(err, &tax) ||
		errors.As(err, &np)
}

// failLoadOnMissingColumns is true for classified primary ROS files.
// VM-PVC / VM-GPU companions, KindUnknown, and cost-only stay skippable.
func failLoadOnMissingColumns(kind Kind) bool {
	switch kind {
	case KindContainerROS, KindNamespace, KindStorage, KindVM, KindClusterQuota, KindSnapshot, KindSLO, KindAPITax, KindNodepool:
		return true
	default:
		return false
	}
}

func skipOrFailMissingColumns(kind Kind, err error) (skip bool, fail error) {
	if !isMissingRequiredColumns(err) {
		return false, err
	}
	if failLoadOnMissingColumns(kind) {
		return false, err
	}
	return true, nil
}

// Load reads ROS container, namespace, storage, VM, cluster-quota, snapshot-inventory, and SLO CSVs from a directory, a .csv file, or a .tar.gz.
// Tar member names have a leading "./" stripped before filename matching (spec §8).
func Load(path string) (LoadResult, error) {
	st, err := os.Stat(path)
	if err != nil {
		return LoadResult{}, err
	}
	if st.IsDir() {
		return loadDir(path)
	}
	if isTarGzName(path) {
		return loadTarGz(path)
	}
	return loadFile(path)
}

func loadDir(dir string) (LoadResult, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return LoadResult{}, err
	}
	// #974: a directory of payloads is a legitimate workflow (one .tar.gz per
	// month or per cluster, merged like tar members), but a directory holding
	// a payload *and* its extracted CSVs cannot be loaded without counting the
	// same rows twice — fail rather than pick one silently. Cost-only CSVs are
	// excluded from the ambiguity check because they never load ROS rows.
	var payloads, rosCSVs, costOnly, subdirs []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			// Not read (one level only); named in the "no ROS" error so an
			// extracted/ subdirectory is never mistaken for an empty input.
			subdirs = append(subdirs, name)
			continue
		}
		switch {
		case isTarGzName(name):
			payloads = append(payloads, name)
		case strings.EqualFold(filepath.Ext(name), ".csv"):
			switch ClassifyFilename(name) {
			case KindCostOnly:
				costOnly = append(costOnly, name)
			case KindOther:
			default:
				rosCSVs = append(rosCSVs, name)
			}
		}
	}
	if len(payloads) > 0 && len(rosCSVs) > 0 {
		slices.Sort(payloads)
		slices.Sort(rosCSVs)
		return LoadResult{}, &ErrAmbiguousInput{Dir: dir, Payloads: payloads, CSVs: rosCSVs}
	}
	if len(payloads) > 0 {
		return loadDirPayloads(dir, payloads, costOnly, subdirs)
	}

	var out LoadResult
	skipped := skippedSubdirs(subdirs)
	out.CostOnlySkipped = append(out.CostOnlySkipped, costOnly...)
	for _, name := range rosCSVs {
		kind := ClassifyFilename(name)
		part, err := loadFile(filepath.Join(dir, name))
		if err != nil {
			skip, fail := skipOrFailMissingColumns(kind, err)
			if skip {
				skipped = append(skipped, err.Error())
				continue
			}
			return LoadResult{}, fail
		}
		mergePart(&out, part)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "manifest.json")); err == nil { //nolint:gosec // G304: CLI --input path, manifest sits beside the input CSVs
		out.Manifest = parseManifest(data)
	}
	got, err := finishLoad(out)
	if err != nil {
		return LoadResult{}, nameSkipped(err, skipped)
	}
	return got, nil
}

// loadDirPayloads merges every payload in dir. Members of separate payloads
// merge exactly like members of one payload, so per-month tarballs of the
// same cluster load as one input; distinct clusters still trip the
// single-cluster guard downstream (#974).
func loadDirPayloads(dir string, payloads, costOnly, subdirs []string) (LoadResult, error) {
	var out LoadResult
	skipped := skippedSubdirs(subdirs)
	for _, name := range payloads {
		part, err := loadTarGz(filepath.Join(dir, name))
		if err != nil {
			return LoadResult{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(part.Files) == 0 {
			skipped = append(skipped, name+" (no ROS CSV inside)")
		}
		if out.Manifest == nil {
			out.Manifest = part.Manifest
		}
		mergePart(&out, part)
	}
	out.CostOnlySkipped = append(out.CostOnlySkipped, costOnly...)
	got, err := finishLoad(out)
	if err != nil {
		return LoadResult{}, nameSkipped(err, skipped)
	}
	return got, nil
}

// skippedSubdirs names the subdirectories the one-level loader left alone.
func skippedSubdirs(subdirs []string) []string {
	out := make([]string, 0, len(subdirs))
	for _, name := range subdirs {
		out = append(out, name+" (subdirectory; pass it directly)")
	}
	return out
}

// nameSkipped names the entries a directory considered but did not use, so
// "no ROS ... CSV found" never hides a tarball or a skipped companion that
// was right there (#974).
func nameSkipped(err error, skipped []string) error {
	if len(skipped) == 0 || !errors.Is(err, ErrNoROSFiles) {
		return err
	}
	return fmt.Errorf("%w (skipped: %s)", err, strings.Join(skipped, "; "))
}

func isTarGzName(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz")
}

func loadFile(path string) (LoadResult, error) {
	kind := ClassifyFilename(path)
	switch kind {
	case KindCostOnly:
		return LoadResult{}, &ErrCostOnlyInput{Files: []string{filepath.Base(path)}}
	case KindOther:
		return LoadResult{}, fmt.Errorf("%w: %s", ErrNoROSFiles, filepath.Base(path))
	}
	f, err := os.Open(filepath.Clean(path)) //nolint:gosec // G304: CLI --input path
	if err != nil {
		return LoadResult{}, err
	}
	defer func() { _ = f.Close() }()
	return parseCSVReader(f, filepath.Base(path), kind)
}

func parseCSVReader(r io.Reader, name string, kind Kind) (LoadResult, error) {
	switch kind {
	case KindNamespace:
		rows, skipped, err := ParseNamespaceRows(r)
		if err != nil {
			return LoadResult{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(rows) == 0 && skipped > 0 {
			return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, skipped)
		}
		return LoadResult{NamespaceRows: rows, Files: []string{name}, RowsSkipped: skipped}, nil
	case KindStorage:
		rows, skipped, err := ParsePVCRows(r)
		if err != nil {
			return LoadResult{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(rows) == 0 && skipped > 0 {
			return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, skipped)
		}
		return LoadResult{PVCRows: rows, Files: []string{name}, RowsSkipped: skipped}, nil
	case KindVM:
		rows, skipped, err := ParseVMRows(r)
		if err != nil {
			return LoadResult{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(rows) == 0 && skipped > 0 {
			return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, skipped)
		}
		return LoadResult{VMRows: rows, Files: []string{name}, RowsSkipped: skipped}, nil
	case KindVMPVC:
		rows, skipped, err := ParseVMPVCRows(r)
		if err != nil {
			return LoadResult{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(rows) == 0 && skipped > 0 {
			return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, skipped)
		}
		return LoadResult{VMPVCRows: rows, Files: []string{name}, RowsSkipped: skipped}, nil
	case KindVMGPU:
		rows, skipped, err := ParseVMGPURows(r)
		if err != nil {
			return LoadResult{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(rows) == 0 && skipped > 0 {
			return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, skipped)
		}
		return LoadResult{VMGPURows: rows, Files: []string{name}, RowsSkipped: skipped}, nil
	case KindClusterQuota:
		rows, skipped, err := ParseClusterQuotaRows(r)
		if err != nil {
			return LoadResult{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(rows) == 0 && skipped > 0 {
			return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, skipped)
		}
		return LoadResult{ClusterQuotaRows: rows, Files: []string{name}, RowsSkipped: skipped}, nil
	case KindSnapshot:
		rows, skipped, err := ParseSnapshotRows(r)
		if err != nil {
			return LoadResult{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(rows) == 0 && skipped > 0 {
			return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, skipped)
		}
		return LoadResult{SnapshotRows: rows, Files: []string{name}, RowsSkipped: skipped}, nil
	case KindSLO:
		rows, skipped, err := ParseSLORows(r)
		if err != nil {
			return LoadResult{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(rows) == 0 && skipped > 0 {
			return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, skipped)
		}
		return LoadResult{SLORows: rows, Files: []string{name}, RowsSkipped: skipped}, nil
	case KindAPITax:
		rows, skipped, err := ParseAPITaxRows(r)
		if err != nil {
			return LoadResult{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(rows) == 0 && skipped > 0 {
			return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, skipped)
		}
		return LoadResult{APITaxRows: rows, Files: []string{name}, RowsSkipped: skipped}, nil
	case KindNodepool:
		rows, skipped, err := ParseNodepoolRows(r)
		if err != nil {
			return LoadResult{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(rows) == 0 && skipped > 0 {
			return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, skipped)
		}
		return LoadResult{NodepoolRows: rows, Files: []string{name}, RowsSkipped: skipped}, nil
	case KindHCPCapacity:
		// W4 poison contract (#700): a capacity file must never gate
		// other entities. File-level poison (header mismatch, read
		// error, all-rows-unparseable) becomes a LoadWarning, not an
		// error — this deliberately diverges from the
		// fail-on-all-unparseable precedent of other kinds. Row-level
		// skips stay in RowsSkipped; the future-skew check is NOT
		// applied here (Load has no clock — consumers apply
		// HCPCapacitySkewCheck).
		rows, skips, extras, err := ParseHCPCapacityRows(r)
		if len(extras) > 0 {
			fmt.Fprintf(os.Stderr, "warning: %s: unrecognized extra column(s) tolerated: %s\n", name, strings.Join(extras, ", "))
		}
		if err != nil {
			return LoadResult{
				Files:    []string{name},
				Warnings: []LoadWarning{{File: name, Kind: "hcp_capacity", Reason: err.Error()}},
			}, nil
		}
		if len(rows) == 0 && len(skips) > 0 {
			return LoadResult{
				Files:            []string{name},
				Warnings:         []LoadWarning{{File: name, Kind: "hcp_capacity", Reason: fmt.Sprintf("all %d data rows were unparseable", len(skips))}},
				HCPCapacitySkips: skips,
			}, nil
		}
		return LoadResult{HCPCapacityRows: rows, Files: []string{name}, RowsSkipped: len(skips), HCPCapacitySkips: skips}, nil
	}
	rows, skipped, err := ParseRows(r)
	if err != nil {
		return LoadResult{}, fmt.Errorf("%s: %w", name, err)
	}
	if len(rows) == 0 && skipped > 0 {
		return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, skipped)
	}
	if kind == KindUnknown && len(rows) == 0 {
		return LoadResult{}, fmt.Errorf("%w: %s", ErrNoROSFiles, name)
	}
	return LoadResult{Rows: rows, Files: []string{name}, RowsSkipped: skipped}, nil
}

func loadTarGz(path string) (LoadResult, error) {
	f, err := os.Open(filepath.Clean(path)) //nolint:gosec // G304: CLI --input path
	if err != nil {
		return LoadResult{}, err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return LoadResult{}, fmt.Errorf("gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	var out LoadResult
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return LoadResult{}, fmt.Errorf("tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := stripDotSlash(hdr.Name)
		if strings.EqualFold(filepath.Base(name), "manifest.json") {
			data, err := io.ReadAll(tr)
			if err != nil {
				return LoadResult{}, fmt.Errorf("manifest: %w", err)
			}
			if out.Manifest == nil {
				out.Manifest = parseManifest(data)
			}
			continue
		}
		if !strings.EqualFold(filepath.Ext(name), ".csv") {
			continue
		}
		kind := ClassifyFilename(name)
		switch kind {
		case KindCostOnly:
			out.CostOnlySkipped = append(out.CostOnlySkipped, filepath.Base(name))
			continue
		case KindOther:
			continue
		}
		part, err := parseCSVReader(tr, filepath.Base(name), kind)
		if err != nil {
			skip, fail := skipOrFailMissingColumns(kind, err)
			if skip {
				continue
			}
			return LoadResult{}, fail
		}
		if !part.hasROS() && part.RowsSkipped > 0 && (kind == KindContainerROS || kind == KindNamespace || kind == KindStorage || kind == KindVM || kind == KindClusterQuota || kind == KindSnapshot || kind == KindSLO) {
			return LoadResult{}, fmt.Errorf("%s: all %d data rows were unparseable", name, part.RowsSkipped)
		}
		mergePart(&out, part)
	}
	return finishLoad(out)
}
