//go:build integration

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Mohith1612/qr-dining/internal/auth"
	"github.com/Mohith1612/qr-dining/internal/config"
	"github.com/Mohith1612/qr-dining/internal/observability"
	"github.com/Mohith1612/qr-dining/internal/services"
	"github.com/gin-gonic/gin"
)

func TestGuestInputLimits(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newRecoveryFixture(t)
	session, _ := f.openSession(t, f.a)
	tokens := auth.NewGuestTokenService("test-secret", time.Hour)
	token, err := tokens.Issue(auth.GuestClaims{SessionID: session.Session.ID, ParticipantID: session.Participant.ID, CredentialVersion: session.Participant.CredentialVersion})
	if err != nil {
		t.Fatal(err)
	}
	flags := config.FeatureFlags{AuthGuestCredentialsRequired: true}
	sh := NewSessionHandler(f.sessionSvc, f.repos, nil, tokens, nil, flags, nil, f.auditW)
	ch := NewCartHandler(f.cartSvc, f.repos, nil, tokens, flags)
	os := services.NewOrderService(f.repos, f.publisher, observability.NewMetrics(), services.NewPromoService(f.repos))
	os.SetHostAuthority(f.sessionSvc)
	oh := NewOrderHandler(os, f.repos, nil, tokens, flags, nil, f.auditW)
	router := gin.New()
	router.POST("/sessions", sh.Create)
	router.POST("/sessions/:id/join", sh.Join)
	router.POST("/sessions/:id/cart/items", ch.AddItem)
	router.POST("/sessions/:id/orders", oh.PlaceOrder)
	endpoint := fmt.Sprintf("/sessions/%s", session.Session.ID)
	call := func(path string, body any, want int) {
		t.Helper()
		data, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: got %d want %d: %s", path, rec.Code, want, rec.Body.String())
		}
		if want == 400 {
			var e APIError
			if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Code != "VALIDATION_ERROR" {
				t.Fatalf("bad error: %s", rec.Body.String())
			}
		}
	}
	count := func(table string) int {
		t.Helper()
		var n int
		if err := f.pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	t.Run("create NUL", func(t *testing.T) {
		table := f.newTable(t, f.a)
		n := count("sessions")
		call("/sessions", gin.H{"table_id": table, "display_name": "a\x00b"}, 400)
		if count("sessions") != n {
			t.Fatal("session written")
		}
	})
	t.Run("join NUL", func(t *testing.T) {
		n := count("session_participants")
		call(endpoint+"/join", gin.H{"display_name": "a\x00b"}, 400)
		if count("session_participants") != n {
			t.Fatal("participant written")
		}
	})
	t.Run("cart note", func(t *testing.T) {
		n := count("cart_items")
		for _, note := range []string{"a\x00b", strings.Repeat("a", 281)} {
			call(endpoint+"/cart/items", gin.H{"menu_item_id": f.a.itemID, "quantity": 1, "note": note}, 400)
		}
		if count("cart_items") != n {
			t.Fatal("cart item written")
		}
		call(endpoint+"/cart/items", gin.H{"menu_item_id": f.a.itemID, "quantity": 1, "note": strings.Repeat("a", 280)}, 201)
	})
	item := gin.H{"menu_item_id": f.a.itemID, "quantity": 1}
	t.Run("order key", func(t *testing.T) {
		n := count("orders")
		for _, key := range []string{"a\x00b", strings.Repeat("a", 129)} {
			call(endpoint+"/orders", gin.H{"idempotency_key": key, "items": []any{item}}, 400)
		}
		if count("orders") != n {
			t.Fatal("order written")
		}
		call(endpoint+"/orders", gin.H{"idempotency_key": strings.Repeat("a", 128), "items": []any{item}}, 201)
	})
	t.Run("order items", func(t *testing.T) {
		items := make([]any, 51)
		for i := range items {
			items[i] = item
		}
		n := count("orders")
		call(endpoint+"/orders", gin.H{"idempotency_key": "over", "items": items}, 400)
		if count("orders") != n {
			t.Fatal("order written")
		}
		call(endpoint+"/orders", gin.H{"idempotency_key": "at", "items": items[:50]}, 201)
	})
	t.Run("modifiers", func(t *testing.T) {
		mods := make([]int, 21)
		for i := range mods {
			mods[i] = i + 1
		}
		call(endpoint+"/cart/items", gin.H{"menu_item_id": f.a.itemID, "quantity": 1, "modifier_ids": mods}, 400)
		call(endpoint+"/orders", gin.H{"idempotency_key": "mods", "items": []any{gin.H{"menu_item_id": f.a.itemID, "quantity": 1, "modifier_ids": mods}}}, 400)
	})
}
