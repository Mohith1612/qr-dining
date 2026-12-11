//go:build integration

package worker_test

import (
	"context"
	"testing"

	"github.com/Mohith1612/qr-dining/internal/observability"
	"github.com/Mohith1612/qr-dining/internal/testutil"
	"github.com/Mohith1612/qr-dining/internal/worker"
	"github.com/google/uuid"
	dto "github.com/prometheus/client_model/go"
	"github.com/rs/zerolog"
)

func TestRefreshActiveSessionsGaugeCountsNonTerminalSessions(t *testing.T) {
	pool := testutil.OpenTestDB(t)
	testutil.TruncateTables(t, pool, "sessions")
	f := testutil.SeedFixtures(t, pool)
	ctx := context.Background()
	tables := []int64{f.TableID}
	for i := 0; i < 2; i++ {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO tables (branch_id, identifier, capacity, qr_code_token, status) VALUES ($1, $2, 4, $3, 'available') RETURNING id`, f.BranchID, uuid.NewString(), uuid.NewString()).Scan(&id); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, id)
	}
	t.Cleanup(func() {
		testutil.TruncateTables(t, pool, "sessions")
		if _, err := pool.Exec(ctx, `DELETE FROM tables WHERE id = ANY($1)`, tables[1:]); err != nil {
			t.Error(err)
		}
	})
	var active uuid.UUID
	for i, status := range []string{"active", "payment_pending", "awaiting_reactivation", "closed", "abandoned", "expired"} {
		var id uuid.UUID
		err := pool.QueryRow(ctx, `INSERT INTO sessions (branch_id, table_id, session_token, status, session_business_date, visit_number, session_number) VALUES ($1, $2, $3, $4, CURRENT_DATE, 1, $5) RETURNING id`, f.BranchID, tables[i%3], uuid.NewString(), status, uuid.NewString()).Scan(&id)
		if err != nil {
			t.Fatalf("insert %s: %v", status, err)
		}
		if i == 0 {
			active = id
		}
	}
	metrics := observability.NewMetrics()
	w := worker.New(pool, nil, nil, nil, nil, metrics, nil, "gauge-test", zerolog.Nop())
	check := func(want float64) {
		t.Helper()
		var metric dto.Metric
		if err := metrics.ActiveSessionsTotal.Write(&metric); err != nil {
			t.Fatal(err)
		}
		if got := metric.GetGauge().GetValue(); got != want {
			t.Fatalf("active sessions: got %v, want %v", got, want)
		}
	}
	check(0)
	if err := w.RefreshActiveSessionsGauge(ctx); err != nil {
		t.Fatal(err)
	}
	check(3)
	if _, err := pool.Exec(ctx, `UPDATE sessions SET status='closed', closed_at=NOW() WHERE id=$1`, active); err != nil {
		t.Fatal(err)
	}
	if err := w.RefreshActiveSessionsGauge(ctx); err != nil {
		t.Fatal(err)
	}
	check(2)
}
