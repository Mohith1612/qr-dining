//go:build integration

package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Mohith1612/qr-dining/internal/auth"
	"github.com/Mohith1612/qr-dining/internal/config"
	"github.com/Mohith1612/qr-dining/internal/db/sqlc"
	"github.com/Mohith1612/qr-dining/internal/observability"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// POST /sessions/:id/cart/items takes a menu item id from the guest. The cart
// service loaded that item by id alone, so a guest of one restaurant could add
// another restaurant's item and read its name, price and image back through the
// cart. These drive the real route, with signed guest credentials required.

const (
	foreignItemName  = "Foreign Tenant Secret Dish"
	foreignImageURL  = "https://cdn.example.test/foreign-tenant-secret.jpg"
	cartTestTokenKey = "cart-tenant-isolation-secret-key-32-bytes!!"
)

type cartTenantFixture struct {
	*recoveryFixture
	router    *gin.Engine
	tokens    *auth.GuestTokenService
	sessionID uuid.UUID
	token     string
}

func newCartTenantFixture(t *testing.T) *cartTenantFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rf := newRecoveryFixture(t)

	// Give tenant B's item data a guest of tenant A must never be able to read.
	if _, err := rf.pool.Exec(context.Background(),
		`UPDATE menu_items SET name = $2, image_url = $3, price = 777.77 WHERE id = $1`,
		rf.b.itemID, foreignItemName, foreignImageURL); err != nil {
		t.Fatalf("mark foreign item: %v", err)
	}

	tokens := auth.NewGuestTokenService(cartTestTokenKey, time.Hour)
	h := NewCartHandler(rf.cartSvc, rf.repos, observability.NewMetrics(), tokens,
		config.FeatureFlags{AuthGuestCredentialsRequired: true})
	r := gin.New()
	r.GET("/sessions/:id/cart", h.GetCart)
	r.POST("/sessions/:id/cart/items", h.AddItem)

	sess, _ := rf.openSession(t, rf.a)
	token, err := tokens.Issue(auth.GuestClaims{
		SessionID:         sess.Session.ID,
		BranchID:          rf.a.branchID,
		TableID:           sess.Session.TableID,
		OrganizationID:    rf.a.orgID,
		Role:              "guest",
		ParticipantID:     sess.Participant.ID,
		CredentialVersion: sess.Participant.CredentialVersion,
	})
	if err != nil {
		t.Fatalf("issue guest token: %v", err)
	}
	return &cartTenantFixture{recoveryFixture: rf, router: r, tokens: tokens, sessionID: sess.Session.ID, token: token}
}

func (f *cartTenantFixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.token)
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func (f *cartTenantFixture) addItem(t *testing.T, itemID int64, modifierIDs []int64, qty int, note string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"menu_item_id": itemID, "quantity": qty, "modifier_ids": modifierIDs, "note": note,
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return f.do(t, http.MethodPost, "/sessions/"+f.sessionID.String()+"/cart/items", string(body))
}

func (f *cartTenantFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (f *cartTenantFixture) cartEventCount(t *testing.T) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM session_events WHERE session_id = $1 AND event = 'CART_UPDATED'`, f.sessionID)
}

func (f *cartTenantFixture) cartLogCount(t *testing.T) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM event_log WHERE session_id = $1 AND event_type = 'CART_UPDATED'`, f.sessionID)
}

func (f *cartTenantFixture) cartLineCount(t *testing.T) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM cart_items`)
}

func decodeAPIError(t *testing.T, rec *httptest.ResponseRecorder) APIError {
	t.Helper()
	var e APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return e
}

func TestCartHandler_RejectsCrossTenantItem(t *testing.T) {
	f := newCartTenantFixture(t)

	var unavailableForeign int64
	if err := f.pool.QueryRow(context.Background(),
		`INSERT INTO menu_items (category_id, branch_id, name, price, is_available)
		 SELECT category_id, branch_id, $2, 9.00, false FROM menu_items WHERE id = $1 RETURNING id`,
		f.b.itemID, foreignItemName+" (unavailable)").Scan(&unavailableForeign); err != nil {
		t.Fatalf("seed unavailable foreign item: %v", err)
	}

	// What the order path says for an item that does not exist is the contract
	// a foreign item must be indistinguishable from.
	missing := f.addItem(t, 987654321, nil, 1, "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("nonexistent item: got %d, want 404 (%s)", missing.Code, missing.Body.String())
	}

	for name, itemID := range map[string]int64{
		"available foreign item":   f.b.itemID,
		"unavailable foreign item": unavailableForeign,
	} {
		t.Run(name, func(t *testing.T) {
			rec := f.addItem(t, itemID, nil, 1, "")
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status: got %d, want 404 (body %s)", rec.Code, rec.Body.String())
			}
			got := decodeAPIError(t, rec)
			if got.Code != "MENU_ITEM_NOT_FOUND" || got.Message != "menu item not found" {
				t.Errorf("body: got {%q, %q}, want {MENU_ITEM_NOT_FOUND, menu item not found}", got.Code, got.Message)
			}
			if rec.Body.String() != missing.Body.String() {
				t.Errorf("body differs from a nonexistent item's: %q vs %q", rec.Body.String(), missing.Body.String())
			}
		})
	}

	// The foreign modifier of a foreign item is no way in either.
	var foreignModifier int64
	if err := f.pool.QueryRow(context.Background(),
		`SELECT id FROM item_modifiers WHERE item_id = $1`, f.b.itemID).Scan(&foreignModifier); err != nil {
		t.Fatalf("look up foreign modifier: %v", err)
	}
	if rec := f.addItem(t, f.b.itemID, []int64{foreignModifier}, 1, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("foreign item with its modifier: got %d, want 404 (%s)", rec.Code, rec.Body.String())
	}

	if n := f.cartLineCount(t); n != 0 {
		t.Errorf("cart_items rows after rejected adds: %d, want 0", n)
	}
	cart := f.do(t, http.MethodGet, "/sessions/"+f.sessionID.String()+"/cart", "")
	if cart.Code != http.StatusOK {
		t.Fatalf("GET cart: got %d (%s)", cart.Code, cart.Body.String())
	}
	for _, leaked := range []string{foreignItemName, foreignImageURL, "777.77"} {
		if strings.Contains(cart.Body.String(), leaked) {
			t.Errorf("cart body leaks the other tenant's item data %q: %s", leaked, cart.Body.String())
		}
	}
}

func TestCartHandler_OwnBranchItemCreated(t *testing.T) {
	f := newCartTenantFixture(t)

	var modifierID int64
	if err := f.pool.QueryRow(context.Background(),
		`SELECT id FROM item_modifiers WHERE item_id = $1`, f.a.itemID).Scan(&modifierID); err != nil {
		t.Fatalf("look up own modifier: %v", err)
	}

	rec := f.addItem(t, f.a.itemID, []int64{modifierID}, 2, "no onions")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status: got %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	var got sqlc.CartItem
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if got.ID == 0 || got.CartID == 0 || got.MenuItemID != f.a.itemID || got.Quantity != 2 || got.Note != "no onions" {
		t.Errorf("created item: %+v", got)
	}
	var mods []struct {
		ID         int64   `json:"id"`
		Name       string  `json:"name"`
		PriceDelta float64 `json:"price_delta"`
	}
	if err := json.Unmarshal(got.SelectedModifiersJson, &mods); err != nil || len(mods) != 1 ||
		mods[0].ID != modifierID || mods[0].Name != "Extra" || mods[0].PriceDelta != 1.5 {
		t.Errorf("modifier snapshot: %s (err %v)", got.SelectedModifiersJson, err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode keys: %v", err)
	}
	for _, k := range []string{"id", "cart_id", "menu_item_id", "quantity", "selected_modifiers_json", "note"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("response is missing key %q: %s", k, rec.Body.String())
		}
	}
	if len(raw) != 6 {
		t.Errorf("response has %d keys, want the 6 of the existing contract: %s", len(raw), rec.Body.String())
	}
	if n := f.cartLineCount(t); n != 1 {
		t.Errorf("cart_items rows: %d, want 1", n)
	}
}

// A rejected add must not tell the table anything. This watches the live
// Redis channel, not a no-op publisher, and proves the watcher works by
// requiring the own-item add that follows to arrive on the same subscription.
func TestCartHandler_RejectedAddDoesNotBroadcast(t *testing.T) {
	f := newCartTenantFixture(t)
	rc := openHandlerTestRedis(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := rc.PSubscribe(ctx, "org:*:events")
	defer sub.Close()
	// Receive blocks for the subscribe acknowledgement: from here on the
	// subscription is live and cannot miss a publish.
	if _, err := sub.Receive(ctx); err != nil {
		t.Fatalf("subscribe acknowledgement: %v", err)
	}
	msgs := sub.Channel()

	wantCartEvent := func(wait time.Duration) bool {
		t.Helper()
		timer := time.NewTimer(wait)
		defer timer.Stop()
		for {
			select {
			case m := <-msgs:
				if m == nil {
					return false
				}
				if strings.Contains(m.Channel, f.sessionID.String()) && strings.Contains(m.Payload, `"CART_UPDATED"`) {
					return true
				}
			case <-timer.C:
				return false
			}
		}
	}

	events0, logs0 := f.cartEventCount(t), f.cartLogCount(t)

	rec := f.addItem(t, f.b.itemID, nil, 1, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("foreign add: got %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
	if wantCartEvent(750 * time.Millisecond) {
		t.Error("CART_UPDATED was published for a rejected add")
	}
	if n := f.cartEventCount(t); n != events0 {
		t.Errorf("session_events CART_UPDATED rows: %d, want %d", n, events0)
	}
	if n := f.cartLogCount(t); n != logs0 {
		t.Errorf("event_log CART_UPDATED rows: %d, want %d", n, logs0)
	}
	if n := f.cartLineCount(t); n != 0 {
		t.Errorf("cart_items rows: %d, want 0", n)
	}

	// Positive control: an own-branch add on the same subscription is seen.
	rec = f.addItem(t, f.a.itemID, nil, 1, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("own add: got %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	if !wantCartEvent(3 * time.Second) {
		t.Fatal("own-branch add did not deliver CART_UPDATED: the observer is not live, so the silence above proves nothing")
	}
	if n := f.cartEventCount(t); n != events0+1 {
		t.Errorf("session_events CART_UPDATED rows: %d, want %d", n, events0+1)
	}
	if n := f.cartLogCount(t); n != logs0+1 {
		t.Errorf("event_log CART_UPDATED rows: %d, want %d", n, logs0+1)
	}
}
