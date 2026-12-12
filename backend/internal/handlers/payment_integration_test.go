//go:build integration

package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Mohith1612/qr-dining/internal/observability"
	"github.com/Mohith1612/qr-dining/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestInitiatePayment_IdempotencyKeyValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, key string
		status    int
		code      string
		payments  int
	}{
		{"too long", strings.Repeat("a", 129), http.StatusBadRequest, CodeValidationError, 0},
		{"control character", "key\x00value", http.StatusBadRequest, CodeValidationError, 0},
		{"maximum length", strings.Repeat("a", 128), http.StatusCreated, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			ctx := context.Background()
			if _, err := f.pool.Exec(ctx, `UPDATE menu_items SET price = 300.00 WHERE id = $1`, f.a.itemID); err != nil {
				t.Fatal(err)
			}
			sess, _ := f.openSession(t, f.a)
			orderSvc := services.NewOrderService(f.repos, f.publisher, observability.NewMetrics(), services.NewPromoService(f.repos))
			orderSvc.SetHostAuthority(f.sessionSvc)
			if _, err := orderSvc.PlaceOrder(ctx, services.PlaceOrderRequest{SessionID: sess.Session.ID, BranchID: f.a.branchID, PlacedByParticipantID: sess.Participant.ID, IdempotencyKey: uuid.NewString(), Items: []services.OrderItem{{MenuItemID: f.a.itemID, Quantity: 1}}}); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			body, err := json.Marshal(map[string]any{"amount": 300, "method": "cash", "idempotency_key": tc.key})
			if err != nil {
				t.Fatal(err)
			}
			c.Request = httptest.NewRequest(http.MethodPost, "/sessions/"+sess.Session.ID.String()+"/payments", strings.NewReader(string(body)))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("X-Participant-ID", strconv.FormatInt(sess.Participant.ID, 10))
			c.Params = gin.Params{{Key: "id", Value: sess.Session.ID.String()}}
			f.paymentHandler(false).InitiatePayment(c)
			c.Writer.WriteHeaderNow()
			if rec.Code != tc.status {
				t.Fatalf("status: got %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
			if tc.code != "" {
				var apiErr APIError
				if err := json.Unmarshal(rec.Body.Bytes(), &apiErr); err != nil {
					t.Fatal(err)
				}
				if apiErr.Code != tc.code {
					t.Fatalf("error code: got %q, want %q", apiErr.Code, tc.code)
				}
			}
			var count int
			if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM payments WHERE session_id = $1`, sess.Session.ID).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != tc.payments {
				t.Fatalf("payment count: got %d, want %d", count, tc.payments)
			}
		})
	}
}
