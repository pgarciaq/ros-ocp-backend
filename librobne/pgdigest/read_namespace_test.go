package pgdigest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/redhatinsights/ros-ocp-backend/librobne/namespace"
)

// fakeNamespaceOOMQuerier records the SQL/args and returns canned rows.
type fakeNamespaceOOMQuerier struct {
	sql  string
	args []any
	rows pgx.Rows
	err  error
}

func (f *fakeNamespaceOOMQuerier) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	f.sql = sql
	f.args = args
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

// fakeNamespaceOOMRows is a minimal pgx.Rows for the namespace OOM reader.
type fakeNamespaceOOMRows struct {
	data    [][]any
	pos     int
	scanErr error
	err     error
	closed  bool
}

func newFakeNamespaceOOMRows(data [][]any) *fakeNamespaceOOMRows {
	return &fakeNamespaceOOMRows{data: data, pos: -1}
}

func (r *fakeNamespaceOOMRows) Close() { r.closed = true }
func (r *fakeNamespaceOOMRows) Err() error {
	return r.err
}
func (r *fakeNamespaceOOMRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }
func (r *fakeNamespaceOOMRows) FieldDescriptions() []pgconn.FieldDescription {
	return nil
}
func (r *fakeNamespaceOOMRows) Next() bool {
	if r.pos >= len(r.data)-1 {
		r.closed = true
		return false
	}
	r.pos++
	return true
}
func (r *fakeNamespaceOOMRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if r.pos < 0 || r.pos >= len(r.data) {
		return errors.New("scan called without a current row")
	}
	row := r.data[r.pos]
	if len(dest) != len(row) {
		return fmt.Errorf("scan dest count %d does not match row width %d", len(dest), len(row))
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			v, ok := row[i].(string)
			if !ok {
				return fmt.Errorf("column %d: want string, got %T", i, row[i])
			}
			*d = v
		case *time.Time:
			v, ok := row[i].(time.Time)
			if !ok {
				return fmt.Errorf("column %d: want time.Time, got %T", i, row[i])
			}
			*d = v
		case *int64:
			v, ok := row[i].(int64)
			if !ok {
				return fmt.Errorf("column %d: want int64, got %T", i, row[i])
			}
			*d = v
		default:
			return fmt.Errorf("unsupported scan destination %T", dest[i])
		}
	}
	return nil
}
func (r *fakeNamespaceOOMRows) Values() ([]any, error) {
	if r.pos < 0 || r.pos >= len(r.data) {
		return nil, errors.New("Values called without a current row")
	}
	return r.data[r.pos], nil
}
func (r *fakeNamespaceOOMRows) RawValues() [][]byte { return nil }
func (r *fakeNamespaceOOMRows) Conn() *pgx.Conn     { return nil }

func TestReadNamespaceOOMCountsBySchedule_Validation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cluster := "02059694-68ab-4d58-8809-de1e91f1d0e5"

	cases := []struct {
		name        string
		orgID       string
		clusterUUID string
		schedule    string
		q           Querier
		want        string
	}{
		{name: "org", orgID: "", clusterUUID: cluster, schedule: ScheduleAllHours, q: &fakeNamespaceOOMQuerier{}, want: "org_id"},
		{name: "cluster", orgID: "1234567", clusterUUID: "", schedule: ScheduleAllHours, q: &fakeNamespaceOOMQuerier{}, want: "cluster"},
		{name: "schedule", orgID: "1234567", clusterUUID: cluster, schedule: "", q: &fakeNamespaceOOMQuerier{}, want: "schedule_type"},
		{name: "querier", orgID: "1234567", clusterUUID: cluster, schedule: ScheduleAllHours, q: nil, want: "querier"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ReadNamespaceOOMCountsBySchedule(ctx, tc.q, tc.orgID, tc.clusterUUID, start, end, tc.schedule)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %s error", err, tc.want)
			}
		})
	}
}

func TestReadNamespaceOOMCountsBySchedule_ScheduleFilterAndRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	day := start.AddDate(0, 0, 3)
	q := &fakeNamespaceOOMQuerier{rows: newFakeNamespaceOOMRows([][]any{
		{"ns-b", day, int64(2)},
		{"ns-a", day, int64(1)},
		{"ns-a", day.AddDate(0, 0, 1), int64(4)},
	})}

	got, err := ReadNamespaceOOMCountsBySchedule(ctx, q, "1234567", "02059694-68ab-4d58-8809-de1e91f1d0e5", start, end, ScheduleBusinessHours)
	if err != nil {
		t.Fatalf("ReadNamespaceOOMCountsBySchedule: %v", err)
	}

	if !strings.Contains(q.sql, "daily_container_digests") ||
		!strings.Contains(q.sql, "schedule_type = $5") ||
		!strings.Contains(q.sql, "GROUP BY namespace, bucket_date") ||
		!strings.Contains(q.sql, "COALESCE(SUM(oom_count_sum), 0)::bigint") {
		t.Fatalf("unexpected aggregate SQL:\n%s", q.sql)
	}
	wantArgs := []any{"1234567", "02059694-68ab-4d58-8809-de1e91f1d0e5", "2026-08-01", "2026-08-07", ScheduleBusinessHours}
	if len(q.args) != len(wantArgs) {
		t.Fatalf("args = %#v, want %#v", q.args, wantArgs)
	}
	for i := range wantArgs {
		if q.args[i] != wantArgs[i] {
			t.Fatalf("args[%d] = %#v, want %#v", i, q.args[i], wantArgs[i])
		}
	}

	if got[namespace.NamespaceKey{Namespace: "ns-a"}][day] != 1 ||
		got[namespace.NamespaceKey{Namespace: "ns-a"}][day.AddDate(0, 0, 1)] != 4 ||
		got[namespace.NamespaceKey{Namespace: "ns-b"}][day] != 2 {
		t.Fatalf("unexpected counts: %#v", got)
	}
}

func TestReadNamespaceOOMCountsBySchedule_EmptyIsSuccess(t *testing.T) {
	t.Parallel()
	q := &fakeNamespaceOOMQuerier{rows: newFakeNamespaceOOMRows(nil)}
	got, err := ReadNamespaceOOMCountsBySchedule(context.Background(), q, "1234567",
		"02059694-68ab-4d58-8809-de1e91f1d0e5",
		time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 8, 7, 0, 0, 0, 0, time.UTC),
		ScheduleAllHours)
	if err != nil {
		t.Fatalf("empty result must not be an error: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("got %#v, want non-nil empty map", got)
	}
}

func TestReadNamespaceOOMCountsBySchedule_ErrorsPropagate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cluster := "02059694-68ab-4d58-8809-de1e91f1d0e5"

	t.Run("query", func(t *testing.T) {
		t.Parallel()
		q := &fakeNamespaceOOMQuerier{err: errors.New("db down")}
		_, err := ReadNamespaceOOMCountsBySchedule(ctx, q, "1234567", cluster, start, end, ScheduleAllHours)
		if err == nil || !strings.Contains(err.Error(), "query namespace oom counts") || !strings.Contains(err.Error(), "db down") {
			t.Fatalf("got %v, want wrapped query error", err)
		}
	})
	t.Run("scan", func(t *testing.T) {
		t.Parallel()
		q := &fakeNamespaceOOMQuerier{rows: &fakeNamespaceOOMRows{
			data:    [][]any{{"ns-a", start, int64(1)}},
			pos:     -1,
			scanErr: errors.New("bad scan"),
		}}
		_, err := ReadNamespaceOOMCountsBySchedule(ctx, q, "1234567", cluster, start, end, ScheduleAllHours)
		if err == nil || !strings.Contains(err.Error(), "scan namespace oom") || !strings.Contains(err.Error(), "bad scan") {
			t.Fatalf("got %v, want wrapped scan error", err)
		}
	})
	t.Run("iterate", func(t *testing.T) {
		t.Parallel()
		q := &fakeNamespaceOOMQuerier{rows: &fakeNamespaceOOMRows{
			data: [][]any{{"ns-a", start, int64(1)}},
			pos:  -1,
			err:  errors.New("stream broke"),
		}}
		_, err := ReadNamespaceOOMCountsBySchedule(ctx, q, "1234567", cluster, start, end, ScheduleAllHours)
		if err == nil || !strings.Contains(err.Error(), "iterate namespace oom") || !strings.Contains(err.Error(), "stream broke") {
			t.Fatalf("got %v, want wrapped iteration error", err)
		}
	})
}

func TestReadNamespaceOOMCountsByScheduleForNamespaces_KeyingAndSchedule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	clusterA := "11111111-1111-1111-1111-111111111111"
	clusterB := "22222222-2222-2222-2222-222222222222"
	day := start.AddDate(0, 0, 2)
	q := &fakeNamespaceOOMQuerier{rows: newFakeNamespaceOOMRows([][]any{
		{clusterA, "shared-ns", day, int64(3)},
		{clusterB, "shared-ns", day, int64(7)},
	})}

	got, err := ReadNamespaceOOMCountsByScheduleForNamespaces(ctx, q, "1234567", []NamespacePageKey{
		{ClusterUUID: clusterA, Namespace: "shared-ns"},
		{ClusterUUID: clusterB, Namespace: "shared-ns"},
	}, start, end, ScheduleBusinessHours)
	if err != nil {
		t.Fatalf("ReadNamespaceOOMCountsByScheduleForNamespaces: %v", err)
	}
	if !strings.Contains(q.sql, "schedule_type = $5") ||
		!strings.Contains(q.sql, "GROUP BY cluster_uuid, namespace, bucket_date") ||
		!strings.Contains(q.sql, "unnest($6::uuid[], $7::text[])") {
		t.Fatalf("unexpected page aggregate SQL:\n%s", q.sql)
	}
	if len(q.args) != 7 {
		t.Fatalf("args = %#v, want 7 args", q.args)
	}
	if q.args[4] != ScheduleBusinessHours {
		t.Fatalf("schedule arg = %#v", q.args[4])
	}
	if got[clusterA][namespace.NamespaceKey{Namespace: "shared-ns"}][day] != 3 {
		t.Fatalf("cluster A counts: %#v", got[clusterA])
	}
	if got[clusterB][namespace.NamespaceKey{Namespace: "shared-ns"}][day] != 7 {
		t.Fatalf("cluster B counts: %#v", got[clusterB])
	}
}

func TestReadNamespaceOOMCountsByScheduleForNamespaces_ScanAndIterationErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cluster := "11111111-1111-1111-1111-111111111111"
	keys := []NamespacePageKey{{ClusterUUID: cluster, Namespace: "ns-a"}}

	t.Run("scan", func(t *testing.T) {
		t.Parallel()
		q := &fakeNamespaceOOMQuerier{rows: &fakeNamespaceOOMRows{
			data:    [][]any{{cluster, "ns-a", start, int64(1)}},
			pos:     -1,
			scanErr: errors.New("bad page scan"),
		}}
		_, err := ReadNamespaceOOMCountsByScheduleForNamespaces(ctx, q, "1234567", keys, start, end, ScheduleBusinessHours)
		if err == nil ||
			!strings.Contains(err.Error(), "scan namespace oom count") ||
			!strings.Contains(err.Error(), "bad page scan") {
			t.Fatalf("got %v, want wrapped page scan error", err)
		}
	})

	t.Run("iterate", func(t *testing.T) {
		t.Parallel()
		q := &fakeNamespaceOOMQuerier{rows: &fakeNamespaceOOMRows{
			data: [][]any{{cluster, "ns-a", start, int64(1)}},
			pos:  -1,
			err:  errors.New("page stream broke"),
		}}
		_, err := ReadNamespaceOOMCountsByScheduleForNamespaces(ctx, q, "1234567", keys, start, end, ScheduleBusinessHours)
		if err == nil ||
			!strings.Contains(err.Error(), "iterate namespace oom counts") ||
			!strings.Contains(err.Error(), "page stream broke") {
			t.Fatalf("got %v, want wrapped page iteration error", err)
		}
	})
}

func TestReadNamespaceOOMCountsByScheduleForNamespaces_EmptyKeysAndError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)

	got, err := ReadNamespaceOOMCountsByScheduleForNamespaces(ctx, nil, "1234567", nil, start, end, ScheduleAllHours)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty keys: got %#v, err %v", got, err)
	}

	q := &fakeNamespaceOOMQuerier{err: errors.New("db down")}
	_, err = ReadNamespaceOOMCountsByScheduleForNamespaces(ctx, q, "1234567", []NamespacePageKey{{
		ClusterUUID: "11111111-1111-1111-1111-111111111111", Namespace: "ns",
	}}, start, end, ScheduleAllHours)
	if err == nil || !strings.Contains(err.Error(), "query namespace oom counts") || !strings.Contains(err.Error(), "db down") {
		t.Fatalf("got %v, want wrapped page query error", err)
	}
}
