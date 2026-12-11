//go:build integration

package worker_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Mohith1612/qr-dining/internal/events"
	"github.com/Mohith1612/qr-dining/internal/observability"
	"github.com/Mohith1612/qr-dining/internal/worker"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

type escalationLogQuerier struct {
	worker.Querier
	payload map[string]any
}

func (q *escalationLogQuerier) ListPaymentPendingStalled(context.Context, time.Time) ([]worker.StalledPaymentPending, error) {
	return []worker.StalledPaymentPending{{SessionID: uuid.New(), BranchID: 1, PaymentID: 7, InitiatedAt: time.Now().Add(-2 * time.Hour)}}, nil
}
func (q *escalationLogQuerier) LogEvent(_ context.Context, _ uuid.UUID, _ int64, _, _ string, _ int64, payload any) {
	q.payload = payload.(map[string]any)
}

func strictLogObject(line []byte) (map[string]any, error) {
	d := json.NewDecoder(bytes.NewReader(line))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("invalid object: %v", err)
	}
	result := map[string]any{}
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, fmt.Errorf("invalid key")
		}
		if _, exists := result[key]; exists {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		var value any
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		result[key] = value
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	return result, nil
}

func TestPaymentPendingEscalationLogLineHasOneLevelKey(t *testing.T) {
	redis := openWorkerTestRedis(t)
	var buf bytes.Buffer
	q := &escalationLogQuerier{}
	w := worker.New(nil, q, redis, events.NewNoopPublisher(), nil, observability.NewMetrics(), nil, "log-test", zerolog.New(&buf))
	w.EscalatePaymentPending(context.Background(), 30*time.Minute, time.Hour)
	found := false
	for _, line := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
		if !bytes.Contains(line, []byte("payment_pending settlement stalled")) {
			continue
		}
		found = true
		record, err := strictLogObject(line)
		if err != nil {
			t.Fatal(err)
		}
		if record["level"] != "warn" || record["escalation_level"] != "critical" || record["payment_id"] != float64(7) {
			t.Fatalf("unexpected log: %v", record)
		}
	}
	if !found {
		t.Fatal("stalled-payment log missing")
	}
	if q.payload["level"] != "critical" {
		t.Fatalf("payload level: %v", q.payload)
	}
	if _, ok := q.payload["escalation_level"]; ok {
		t.Fatalf("unexpected payload field: %v", q.payload)
	}
}
