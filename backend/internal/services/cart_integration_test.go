//go:build integration

package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Mohith1612/qr-dining/internal/domain"
	"github.com/Mohith1612/qr-dining/internal/events"
	"github.com/Mohith1612/qr-dining/internal/services"
	"github.com/Mohith1612/qr-dining/internal/testutil"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCart_AddAndRemoveItem(t *testing.T) {
	pool := testutil.OpenTestDB(t)
	f := testutil.SeedFixtures(t, pool)
	repos := testutil.NewTestRepos(pool)
	pub := events.NewNoopPublisher()
	sessionSvc := newTestSessionService(repos, pub)
	cartSvc := services.NewCartService(repos, pub)
	t.Cleanup(func() {
		testutil.TruncateTables(t, pool, "sessions", "session_participants", "carts", "cart_items")
	})

	ctx := context.Background()
	sess, err := sessionSvc.CreateSession(ctx, f.TableID, "Alice", "fp-alice", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	item, err := cartSvc.AddItem(ctx, services.AddItemRequest{
		SessionID:     sess.Session.ID,
		ParticipantID: sess.Participant.ID,
		MenuItemID:    f.MenuItemID,
		Quantity:      2,
		ModifierIDs:   nil,
		Note:          "no onions",
	})
	if err != nil {
		t.Fatalf("AddItem: %v", err)
	}
	if item.ID == 0 {
		t.Fatal("expected non-zero cart item ID")
	}

	cart, err := cartSvc.GetCart(ctx, sess.Session.ID, sess.Participant.ID)
	if err != nil {
		t.Fatalf("GetCart: %v", err)
	}
	if len(cart.Items) != 1 {
		t.Fatalf("cart items after add: got %d, want 1", len(cart.Items))
	}

	if err := cartSvc.RemoveItem(ctx, sess.Session.ID, sess.Participant.ID, item.ID); err != nil {
		t.Fatalf("RemoveItem: %v", err)
	}

	cart, err = cartSvc.GetCart(ctx, sess.Session.ID, sess.Participant.ID)
	if err != nil {
		t.Fatalf("GetCart after remove: %v", err)
	}
	if len(cart.Items) != 0 {
		t.Errorf("cart items after remove: got %d, want 0", len(cart.Items))
	}
}

func TestCart_ModifierSnapshot(t *testing.T) {
	pool := testutil.OpenTestDB(t)
	f := testutil.SeedFixtures(t, pool)
	repos := testutil.NewTestRepos(pool)
	pub := events.NewNoopPublisher()
	sessionSvc := newTestSessionService(repos, pub)
	cartSvc := services.NewCartService(repos, pub)
	t.Cleanup(func() {
		testutil.TruncateTables(t, pool, "sessions", "session_participants", "carts", "cart_items")
	})

	ctx := context.Background()
	sess, err := sessionSvc.CreateSession(ctx, f.TableID, "Alice", "fp-alice", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	item, err := cartSvc.AddItem(ctx, services.AddItemRequest{
		SessionID:     sess.Session.ID,
		ParticipantID: sess.Participant.ID,
		MenuItemID:    f.MenuItemID,
		Quantity:      1,
		ModifierIDs:   []int64{f.ModifierID},
	})
	if err != nil {
		t.Fatalf("AddItem: %v", err)
	}

	// Modifier snapshot must be non-empty JSON array.
	if len(item.SelectedModifiersJson) == 0 {
		t.Fatal("expected non-empty modifier snapshot")
	}
	var mods []map[string]any
	if err := json.Unmarshal(item.SelectedModifiersJson, &mods); err != nil {
		t.Fatalf("unmarshal modifiers: %v", err)
	}
	if len(mods) != 1 {
		t.Errorf("modifier count: got %d, want 1", len(mods))
	}
	if _, ok := mods[0]["price_delta"]; !ok {
		t.Error("modifier snapshot missing price_delta field")
	}
}

// A single-select modifier group accepts at most one option per group.
func TestCart_SingleSelectModifierConflict(t *testing.T) {
	pool := testutil.OpenTestDB(t)
	f := testutil.SeedFixtures(t, pool)
	repos := testutil.NewTestRepos(pool)
	pub := events.NewNoopPublisher()
	sessionSvc := newTestSessionService(repos, pub)
	cartSvc := services.NewCartService(repos, pub)
	t.Cleanup(func() {
		testutil.TruncateTables(t, pool, "sessions", "session_participants", "carts", "cart_items", "item_modifiers")
	})
	ctx := context.Background()

	// Two options in one single-select group "flavour".
	var sweetID, saltyID int64
	if err := pool.QueryRow(ctx, `INSERT INTO item_modifiers (item_id, name, price_delta, is_required, modifier_group, single_select)
		VALUES ($1, 'Sweet', 0, false, 'flavour', true) RETURNING id`, f.MenuItemID).Scan(&sweetID); err != nil {
		t.Fatalf("seed sweet: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO item_modifiers (item_id, name, price_delta, is_required, modifier_group, single_select)
		VALUES ($1, 'Salty', 0, false, 'flavour', true) RETURNING id`, f.MenuItemID).Scan(&saltyID); err != nil {
		t.Fatalf("seed salty: %v", err)
	}

	sess, err := sessionSvc.CreateSession(ctx, f.TableID, "Alice", "fp-alice", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Picking both sweet AND salty from the single-select group is rejected.
	if _, err := cartSvc.AddItem(ctx, services.AddItemRequest{
		SessionID:     sess.Session.ID,
		ParticipantID: sess.Participant.ID,
		MenuItemID:    f.MenuItemID,
		Quantity:      1,
		ModifierIDs:   []int64{sweetID, saltyID},
	}); !errors.Is(err, domain.ErrModifierConflict) {
		t.Fatalf("two single-select options: err = %v, want ErrModifierConflict", err)
	}

	// Exactly one is fine.
	if _, err := cartSvc.AddItem(ctx, services.AddItemRequest{
		SessionID:     sess.Session.ID,
		ParticipantID: sess.Participant.ID,
		MenuItemID:    f.MenuItemID,
		Quantity:      1,
		ModifierIDs:   []int64{sweetID},
	}); err != nil {
		t.Fatalf("single option should succeed: %v", err)
	}
}

// seedSiblingBranchItem adds a second branch to the fixture's organization with
// one available menu item and one modifier on it, so a "same tenant, other
// branch" foreign item can be tested alongside the cross-organization case.
func seedSiblingBranchItem(t *testing.T, pool *pgxpool.Pool, f testutil.TestFixtures) (itemID, modifierID int64) {
	t.Helper()
	ctx := context.Background()
	var branchID, categoryID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO branches (restaurant_id, organization_id, name, address, timezone, branch_code)
		 VALUES ($1, $2, 'Sibling Branch', '2 Test St', 'UTC', $3) RETURNING id`,
		f.RestaurantID, f.OrganizationID, "SIB-"+t.Name()).Scan(&branchID); err != nil {
		t.Fatalf("seed sibling branch: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO menu_categories (branch_id, name, position) VALUES ($1, 'Sibling Mains', 1) RETURNING id`,
		branchID).Scan(&categoryID); err != nil {
		t.Fatalf("seed sibling category: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO menu_items (category_id, branch_id, name, price, is_available)
		 VALUES ($1, $2, 'Sibling Item', 12.00, true) RETURNING id`,
		categoryID, branchID).Scan(&itemID); err != nil {
		t.Fatalf("seed sibling item: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO item_modifiers (item_id, name, price_delta) VALUES ($1, 'Sibling Extra', 2.00) RETURNING id`,
		itemID).Scan(&modifierID); err != nil {
		t.Fatalf("seed sibling modifier: %v", err)
	}
	return itemID, modifierID
}

func cartLineCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM cart_items`).Scan(&n); err != nil {
		t.Fatalf("count cart_items: %v", err)
	}
	return n
}

// A guest's cart may only hold items of the session's own branch. A menu item
// of another organization, or of a sibling branch in the same organization, is
// reported exactly like a missing one, before availability or modifiers are
// looked at, and nothing is stored.
func TestCart_RejectsCrossBranchMenuItem(t *testing.T) {
	pool := testutil.OpenTestDB(t)
	a := testutil.SeedFixtures(t, pool)
	b := testutil.SeedFixtures(t, pool)
	siblingItem, siblingModifier := seedSiblingBranchItem(t, pool, a)
	repos := testutil.NewTestRepos(pool)
	pub := events.NewNoopPublisher()
	sessionSvc := newTestSessionService(repos, pub)
	cartSvc := services.NewCartService(repos, pub)
	t.Cleanup(func() {
		testutil.TruncateTables(t, pool, "organizations", "sessions", "session_participants", "carts", "cart_items")
	})
	ctx := context.Background()

	// An unavailable foreign item: the branch check must come first.
	var unavailableForeign int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO menu_items (category_id, branch_id, name, price, is_available)
		 SELECT category_id, branch_id, 'Hidden Foreign', 9.00, false FROM menu_items WHERE id = $1 RETURNING id`,
		b.MenuItemID).Scan(&unavailableForeign); err != nil {
		t.Fatalf("seed unavailable foreign item: %v", err)
	}

	sess, err := sessionSvc.CreateSession(ctx, a.TableID, "Alice", "fp-alice", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	cases := []struct {
		name      string
		itemID    int64
		modifiers []int64
	}{
		{"other organization", b.MenuItemID, nil},
		{"other organization with its own modifier", b.MenuItemID, []int64{b.ModifierID}},
		{"other organization unavailable item", unavailableForeign, nil},
		{"sibling branch of the same organization", siblingItem, nil},
		{"sibling branch with its own modifier", siblingItem, []int64{siblingModifier}},
		{"nonexistent item", 987654321, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item, err := cartSvc.AddItem(ctx, services.AddItemRequest{
				SessionID:     sess.Session.ID,
				ParticipantID: sess.Participant.ID,
				MenuItemID:    tc.itemID,
				Quantity:      1,
				ModifierIDs:   tc.modifiers,
			})
			if !errors.Is(err, domain.ErrMenuItemNotFound) {
				t.Fatalf("err = %v, want domain.ErrMenuItemNotFound", err)
			}
			if err != domain.ErrMenuItemNotFound {
				t.Errorf("err = %q, want the bare sentinel so the message cannot differ from a missing item", err)
			}
			if item.ID != 0 {
				t.Errorf("returned cart item %d for a rejected add", item.ID)
			}
			if n := cartLineCount(t, pool); n != 0 {
				t.Errorf("cart_items rows after rejected add: %d, want 0", n)
			}
		})
	}

	cart, err := cartSvc.GetCart(ctx, sess.Session.ID, sess.Participant.ID)
	if err != nil {
		t.Fatalf("GetCart: %v", err)
	}
	if len(cart.Items) != 0 {
		t.Fatalf("cart holds %d lines after rejected adds, want 0", len(cart.Items))
	}
}

// The branch check must not change what a guest can do with their own menu.
func TestCart_OwnBranchBehavior(t *testing.T) {
	pool := testutil.OpenTestDB(t)
	f := testutil.SeedFixtures(t, pool)
	repos := testutil.NewTestRepos(pool)
	pub := events.NewNoopPublisher()
	sessionSvc := newTestSessionService(repos, pub)
	cartSvc := services.NewCartService(repos, pub)
	t.Cleanup(func() {
		testutil.TruncateTables(t, pool, "organizations", "sessions", "session_participants", "carts", "cart_items")
	})
	ctx := context.Background()

	var unavailableOwn int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO menu_items (category_id, branch_id, name, price, is_available)
		 SELECT category_id, branch_id, 'Sold Out', 9.00, false FROM menu_items WHERE id = $1 RETURNING id`,
		f.MenuItemID).Scan(&unavailableOwn); err != nil {
		t.Fatalf("seed unavailable own item: %v", err)
	}
	sess, err := sessionSvc.CreateSession(ctx, f.TableID, "Alice", "fp-alice", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	item, err := cartSvc.AddItem(ctx, services.AddItemRequest{
		SessionID:     sess.Session.ID,
		ParticipantID: sess.Participant.ID,
		MenuItemID:    f.MenuItemID,
		Quantity:      3,
		ModifierIDs:   []int64{f.ModifierID},
		Note:          "extra hot",
	})
	if err != nil {
		t.Fatalf("own item add: %v", err)
	}
	if item.ID == 0 || item.MenuItemID != f.MenuItemID || item.Quantity != 3 || item.Note != "extra hot" {
		t.Errorf("own item add returned %+v", item)
	}
	var mods []map[string]any
	if err := json.Unmarshal(item.SelectedModifiersJson, &mods); err != nil || len(mods) != 1 {
		t.Errorf("modifier snapshot = %s (err %v), want one modifier", item.SelectedModifiersJson, err)
	}

	if _, err := cartSvc.AddItem(ctx, services.AddItemRequest{
		SessionID:     sess.Session.ID,
		ParticipantID: sess.Participant.ID,
		MenuItemID:    unavailableOwn,
		Quantity:      1,
	}); !errors.Is(err, domain.ErrMenuItemUnavailable) {
		t.Fatalf("own unavailable item: err = %v, want ErrMenuItemUnavailable", err)
	}
	if n := cartLineCount(t, pool); n != 1 {
		t.Errorf("cart_items rows: %d, want 1", n)
	}
}

// A modifier of another item (here: another tenant's) cannot ride along on an
// own-branch item. The membership check in snapshotModifiers already refuses
// it; this pins that so a future change to the parent-item check cannot open it.
func TestCart_RejectsForeignModifier(t *testing.T) {
	pool := testutil.OpenTestDB(t)
	a := testutil.SeedFixtures(t, pool)
	b := testutil.SeedFixtures(t, pool)
	repos := testutil.NewTestRepos(pool)
	pub := events.NewNoopPublisher()
	sessionSvc := newTestSessionService(repos, pub)
	cartSvc := services.NewCartService(repos, pub)
	t.Cleanup(func() {
		testutil.TruncateTables(t, pool, "organizations", "sessions", "session_participants", "carts", "cart_items")
	})
	ctx := context.Background()

	var otherOwnItem, otherOwnModifier int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO menu_items (category_id, branch_id, name, price, is_available)
		 SELECT category_id, branch_id, 'Other Own', 5.00, true FROM menu_items WHERE id = $1 RETURNING id`,
		a.MenuItemID).Scan(&otherOwnItem); err != nil {
		t.Fatalf("seed second own item: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO item_modifiers (item_id, name, price_delta) VALUES ($1, 'Other Extra', 1.00) RETURNING id`,
		otherOwnItem).Scan(&otherOwnModifier); err != nil {
		t.Fatalf("seed second own modifier: %v", err)
	}

	sess, err := sessionSvc.CreateSession(ctx, a.TableID, "Alice", "fp-alice", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	for name, modifier := range map[string]int64{
		"modifier of another tenant's item":      b.ModifierID,
		"modifier of another item of the branch": otherOwnModifier,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := cartSvc.AddItem(ctx, services.AddItemRequest{
				SessionID:     sess.Session.ID,
				ParticipantID: sess.Participant.ID,
				MenuItemID:    a.MenuItemID,
				Quantity:      1,
				ModifierIDs:   []int64{modifier},
			})
			if !errors.Is(err, domain.ErrModifierNotFound) {
				t.Fatalf("err = %v, want ErrModifierNotFound", err)
			}
			if n := cartLineCount(t, pool); n != 0 {
				t.Errorf("cart_items rows: %d, want 0", n)
			}
		})
	}

	if _, err := cartSvc.AddItem(ctx, services.AddItemRequest{
		SessionID:     sess.Session.ID,
		ParticipantID: sess.Participant.ID,
		MenuItemID:    a.MenuItemID,
		Quantity:      1,
		ModifierIDs:   []int64{a.ModifierID},
	}); err != nil {
		t.Fatalf("own modifier on own item: %v", err)
	}
}
