//go:build integration

package handlers

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mohith1612/qr-dining/internal/authz"
	"github.com/Mohith1612/qr-dining/internal/config"
	"github.com/Mohith1612/qr-dining/internal/db/sqlc"
	"github.com/Mohith1612/qr-dining/internal/services"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Money handlers refuse the roles the central policy refuses, whatever
// AUTHZ_CENTRAL_POLICY_ENFORCE says. The role list is read from
// authz.NewAuthorizer().Authorize at runtime, never copied into these tests, so a
// policy edit moves the expectation and the handler together.

const accessDeniedBody = `{"code":"FORBIDDEN","message":"access denied"}`

var allStaffRoles = []sqlc.StaffRole{
	sqlc.StaffRoleOwner, sqlc.StaffRoleManager, sqlc.StaffRoleWaiter, sqlc.StaffRoleKitchen,
}

func (br recoveryBranch) staffFor(role sqlc.StaffRole) services.StaffSession {
	switch role {
	case sqlc.StaffRoleOwner:
		return br.owner
	case sqlc.StaffRoleManager:
		return br.manager
	case sqlc.StaffRoleWaiter:
		return br.waiter
	default:
		return br.kitchen
	}
}

// policyAllows asks the central policy table whether role may perform action on a
// resource in br's branch.
func policyAllows(br recoveryBranch, role sqlc.StaffRole, action authz.Action, resource authz.Resource) bool {
	actor := authz.StaffActor(br.staffFor(role).StaffID, role, br.branchID, br.orgID, "")
	return authz.NewAuthorizer().Authorize(actor, action, resource).Allowed
}

func (br recoveryBranch) resource(id string) authz.Resource {
	return authz.Resource{Type: authz.ResourceTypePayment, ID: id, Scope: authz.Scope{OrganizationID: br.orgID, BranchID: br.branchID}}
}

func settlePayment(t *testing.T, h *PaymentHandler, sess services.StaffSession, paymentID int64) *httptest.ResponseRecorder {
	t.Helper()
	return call(t, sess, http.MethodPatch,
		"/payments/"+strconv.FormatInt(paymentID, 10)+"/settle",
		idParam(paymentID), "", h.Settle)
}

func (f *recoveryFixture) promoHandler(enforce bool) *PromoHandler {
	return NewPromoHandler(services.NewPromoService(f.repos), f.repos, nil, config.FeatureFlags{}, authz.NewEnforcingAuthorizer(enforce), f.auditW)
}

func promoParams(branchID, promoID int64) gin.Params {
	return gin.Params{
		{Key: "id", Value: strconv.FormatInt(branchID, 10)},
		{Key: "promo_id", Value: strconv.FormatInt(promoID, 10)},
	}
}

func (f *recoveryFixture) seedPromo(t *testing.T, br recoveryBranch, active bool) sqlc.Promo {
	t.Helper()
	svc := services.NewPromoService(f.repos)
	promo, err := svc.CreatePromo(context.Background(), services.CreatePromoRequest{
		BranchID:     br.branchID,
		Code:         "SEED" + strings.ToUpper(uuid.NewString()[:8]),
		Type:         sqlc.PromoTypePercentage,
		Value:        10,
		UsesPerPhone: 1,
		ValidFrom:    time.Now().Add(-time.Hour),
		ValidUntil:   time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("seed promo: %v", err)
	}
	if !active {
		if err := svc.DeactivatePromo(context.Background(), promo.ID, br.branchID); err != nil {
			t.Fatalf("deactivate seed promo: %v", err)
		}
	}
	return promo
}

func (f *recoveryFixture) promoState(t *testing.T, id int64) (active bool, value string) {
	t.Helper()
	if err := f.pool.QueryRow(context.Background(),
		`SELECT is_active, value::text FROM promos WHERE id = $1`, id).Scan(&active, &value); err != nil {
		t.Fatalf("read promo %d: %v", id, err)
	}
	return active, value
}

func (f *recoveryFixture) promoCodeCount(t *testing.T, code string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM promos WHERE code = $1`, code).Scan(&n); err != nil {
		t.Fatalf("count promos: %v", err)
	}
	return n
}

func promoBody(code string, value float64) string {
	return fmt.Sprintf(`{"code":%q,"type":"percentage","value":%v,"valid_from":%q,"valid_until":%q}`,
		code, value,
		time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339))
}

func (f *recoveryFixture) branchTaxRate(t *testing.T, branchID int64) string {
	t.Helper()
	var s string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT COALESCE(r.settings_json->>'tax_rate', '') FROM restaurants r JOIN branches b ON b.restaurant_id = r.id WHERE b.id = $1`,
		branchID).Scan(&s); err != nil {
		t.Fatalf("read tax rate: %v", err)
	}
	return s
}

// assertDenied checks the flag-on denial shape: 403, the access-denied body, and
// exactly one authz.denied audit row with result "denied".
func assertDenied(t *testing.T, f *recoveryFixture, rec *httptest.ResponseRecorder, resourceID string, auditBefore int) {
	t.Helper()
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403 (body: %s)", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	if got := strings.TrimSpace(rec.Body.String()); got != accessDeniedBody {
		t.Errorf("body: got %s, want %s", got, accessDeniedBody)
	}
	entries := f.auditEntries(t, "authz.denied", resourceID)
	if resourceID != "0" {
		auditBefore = 0
	}
	if len(entries)-auditBefore != 1 {
		t.Fatalf("authz.denied rows for %s: got %d new, want 1 (%+v)", resourceID, len(entries)-auditBefore, entries)
	}
	last := entries[len(entries)-1]
	if last.Result != "denied" || last.Reason != "role is not allowed for action" {
		t.Errorf("authz.denied row: got result=%q reason=%q, want denied / role is not allowed for action", last.Result, last.Reason)
	}
}

// TestSettlePayment_RefusesForbiddenRolesRegardlessOfFlag: a role the policy
// refuses cannot settle, with the flag off or on, and the denial is identical.
func TestSettlePayment_RefusesForbiddenRolesRegardlessOfFlag(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newRecoveryFixture(t)

	forbidden := 0
	for _, role := range allStaffRoles {
		_, _, probe := f.freezeSession(t, f.a, sqlc.PaymentStatusRequiresStaffConfirmation)
		if policyAllows(f.a, role, authz.ActionPaymentSettleStaff, f.a.resource(strconv.FormatInt(probe.ID, 10))) {
			continue
		}
		forbidden++
		t.Run(string(role), func(t *testing.T) {
			bodies := map[bool]string{}
			for _, enforce := range []bool{false, true} {
				t.Run(fmt.Sprintf("enforce=%v", enforce), func(t *testing.T) {
					sess, _, payment := f.freezeSession(t, f.a, sqlc.PaymentStatusRequiresStaffConfirmation)
					id := strconv.FormatInt(payment.ID, 10)
					rec := settlePayment(t, f.paymentHandler(enforce), f.a.staffFor(role), payment.ID)
					assertDenied(t, f, rec, id, 0)
					bodies[enforce] = strings.TrimSpace(rec.Body.String())
					if got := f.paymentStatus(t, payment.ID); got != string(sqlc.PaymentStatusRequiresStaffConfirmation) {
						t.Errorf("payment status: got %s, want requires_staff_confirmation — denied request mutated state", got)
					}
					if got := f.sessionStatus(t, sess.Session.ID); got != string(sqlc.SessionStatusPaymentPending) {
						t.Errorf("session status: got %s, want payment_pending", got)
					}
					if n := len(f.auditEntries(t, "payment.settle", id)); n != 0 {
						t.Errorf("payment.settle audit rows: got %d, want 0", n)
					}
				})
			}
			if bodies[false] != bodies[true] {
				t.Errorf("flag-off body %q differs from flag-on body %q", bodies[false], bodies[true])
			}
		})
	}
	if forbidden == 0 {
		t.Fatal("policy forbids no role from settling: the test proves nothing")
	}
}

// TestSettlePayment_AllowedRolesStillSettle: roles the policy allows settle with
// the flag off exactly as before.
func TestSettlePayment_AllowedRolesStillSettle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newRecoveryFixture(t)

	for _, role := range []sqlc.StaffRole{sqlc.StaffRoleOwner, sqlc.StaffRoleManager, sqlc.StaffRoleWaiter} {
		t.Run(string(role), func(t *testing.T) {
			_, _, payment := f.freezeSession(t, f.a, sqlc.PaymentStatusRequiresStaffConfirmation)
			id := strconv.FormatInt(payment.ID, 10)
			if !policyAllows(f.a, role, authz.ActionPaymentSettleStaff, f.a.resource(id)) {
				t.Fatalf("policy no longer allows %s to settle; update this test with the policy", role)
			}
			rec := settlePayment(t, f.paymentHandler(false), f.a.staffFor(role), payment.ID)
			if rec.Code != http.StatusOK {
				t.Fatalf("got %d, want 200 (body: %s)", rec.Code, strings.TrimSpace(rec.Body.String()))
			}
			if got := f.paymentStatus(t, payment.ID); got != string(sqlc.PaymentStatusCompleted) {
				t.Errorf("payment status: got %s, want completed", got)
			}
			entries := f.auditEntries(t, "payment.settle", id)
			if len(entries) != 1 || entries[0].Result != "success" {
				t.Errorf("payment.settle audit rows: %+v, want one success", entries)
			}
			if n := len(f.auditEntries(t, "authz.denied", id)); n != 0 {
				t.Errorf("authz.denied rows: got %d, want 0", n)
			}
		})
	}
}

// TestPromoWrites_RefuseForbiddenRolesRegardlessOfFlag: the four promo writes
// (create, update, deactivate, activate) refuse every role the policy refuses.
// A waiter or kitchen login could otherwise mint a 100% promo with the flag off.
func TestPromoWrites_RefuseForbiddenRolesRegardlessOfFlag(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newRecoveryFixture(t)

	type op struct {
		name   string
		action authz.Action
		// run invokes the handler and returns the recorder, the audit resource id and
		// a func that fails the test if state changed.
		run func(t *testing.T, h *PromoHandler, sess services.StaffSession) (*httptest.ResponseRecorder, string, func())
	}
	ops := []op{
		{"create", authz.ActionPromoCreate, func(t *testing.T, h *PromoHandler, sess services.StaffSession) (*httptest.ResponseRecorder, string, func()) {
			code := "FREE" + strings.ToUpper(uuid.NewString()[:8])
			rec := call(t, sess, http.MethodPost, "/branches/x/promos", idParam(f.a.branchID), promoBody(code, 100), h.CreatePromo)
			return rec, "0", func() {
				if n := f.promoCodeCount(t, code); n != 0 {
					t.Errorf("promo %s was created by a denied request", code)
				}
			}
		}},
		{"update", authz.ActionPromoCreate, func(t *testing.T, h *PromoHandler, sess services.StaffSession) (*httptest.ResponseRecorder, string, func()) {
			p := f.seedPromo(t, f.a, true)
			rec := call(t, sess, http.MethodPatch, "/branches/x/promos/y", promoParams(f.a.branchID, p.ID), promoBody(p.Code, 100), h.UpdatePromo)
			return rec, strconv.FormatInt(p.ID, 10), func() {
				if _, v := f.promoState(t, p.ID); v != "10.00" {
					t.Errorf("promo value: got %s, want 10.00 — denied request changed it", v)
				}
			}
		}},
		{"deactivate", authz.ActionPromoDeactivate, func(t *testing.T, h *PromoHandler, sess services.StaffSession) (*httptest.ResponseRecorder, string, func()) {
			p := f.seedPromo(t, f.a, true)
			rec := call(t, sess, http.MethodDelete, "/branches/x/promos/y", promoParams(f.a.branchID, p.ID), "", h.DeactivatePromo)
			return rec, strconv.FormatInt(p.ID, 10), func() {
				if active, _ := f.promoState(t, p.ID); !active {
					t.Error("promo was deactivated by a denied request")
				}
			}
		}},
		{"activate", authz.ActionPromoDeactivate, func(t *testing.T, h *PromoHandler, sess services.StaffSession) (*httptest.ResponseRecorder, string, func()) {
			p := f.seedPromo(t, f.a, false)
			rec := call(t, sess, http.MethodPost, "/branches/x/promos/y/activate", promoParams(f.a.branchID, p.ID), "", h.ActivatePromo)
			return rec, strconv.FormatInt(p.ID, 10), func() {
				if active, _ := f.promoState(t, p.ID); active {
					t.Error("promo was activated by a denied request")
				}
			}
		}},
	}

	for _, o := range ops {
		for _, role := range allStaffRoles {
			if policyAllows(f.a, role, o.action, authz.PromoResource(0, f.a.branchID, f.a.orgID)) {
				continue
			}
			for _, enforce := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/enforce=%v", o.name, role, enforce), func(t *testing.T) {
					// Create audits against resource id "0", shared by every create call.
					before := len(f.auditEntries(t, "authz.denied", "0"))
					rec, resourceID, assertUnchanged := o.run(t, f.promoHandler(enforce), f.a.staffFor(role))
					assertDenied(t, f, rec, resourceID, before)
					assertUnchanged()
				})
			}
		}
	}
}

// TestRecoveryRoutes_DenyWithFlagOnShapeRegardlessOfFlag: cancel and force-close
// deny forbidden roles with the flag-on body and audit row even with the flag off.
func TestRecoveryRoutes_DenyWithFlagOnShapeRegardlessOfFlag(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newRecoveryFixture(t)

	for _, role := range allStaffRoles {
		_, _, probe := f.freezeSession(t, f.a, sqlc.PaymentStatusRequiresStaffConfirmation)
		if !policyAllows(f.a, role, authz.ActionPaymentCancelStaff, f.a.resource(strconv.FormatInt(probe.ID, 10))) {
			for _, enforce := range []bool{false, true} {
				t.Run(fmt.Sprintf("cancel/%s/enforce=%v", role, enforce), func(t *testing.T) {
					_, _, payment := f.freezeSession(t, f.a, sqlc.PaymentStatusRequiresStaffConfirmation)
					rec := cancelPayment(t, f.paymentHandler(enforce), f.a.staffFor(role), payment.ID, `{"reason":"nope"}`)
					assertDenied(t, f, rec, strconv.FormatInt(payment.ID, 10), 0)
					if got := f.paymentStatus(t, payment.ID); got != string(payment.Status) {
						t.Errorf("payment status: got %s, want %s", got, payment.Status)
					}
				})
			}
		}
		sessProbe, _ := f.openSession(t, f.a)
		if !policyAllows(f.a, role, authz.ActionSessionForceClose, authz.SessionResource(sessProbe.Session.ID, f.a.branchID, f.a.orgID)) {
			for _, enforce := range []bool{false, true} {
				t.Run(fmt.Sprintf("force-close/%s/enforce=%v", role, enforce), func(t *testing.T) {
					sess, _ := f.openSession(t, f.a)
					rec := forceClose(t, f.sessionHandler(enforce), f.a.staffFor(role), sess.Session.ID, `{"reason":"tidying up"}`)
					assertDenied(t, f, rec, sess.Session.ID.String(), 0)
					if got := f.sessionStatus(t, sess.Session.ID); got != string(sqlc.SessionStatusActive) {
						t.Errorf("session status: got %s, want active", got)
					}
				})
			}
		}
	}
}

// TestFlagIndependentRoleChecks_RefuseForbiddenRoles covers the money handlers whose
// role check never depended on AUTHZ_CENTRAL_POLICY_ENFORCE: they take no
// authorizer, so the flag cannot reach them. Branch settings (tax and service
// charge) checks owner/manager inline, matching ActionBranchUpdateSettings; the
// loyalty ledger has no central action and checks its own roles. They return
// their own message and write no authz.denied row; aligning them needs new
// policy actions and is out of scope here.
func TestFlagIndependentRoleChecks_RefuseForbiddenRoles(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newRecoveryFixture(t)
	branch := idParam(f.a.branchID)
	loyaltyParams := gin.Params{{Key: "id", Value: strconv.FormatInt(f.a.branchID, 10)}, {Key: "account_id", Value: "1"}}
	// NewLoyaltyHandler(nil): a denial returns before the service is used; a regression
	// that reaches it panics on the nil service, which fails the test.
	loy := NewLoyaltyHandler(nil)
	branches := NewBranchHandler(f.repos, nil, nil, f.auditW)

	before := f.branchTaxRate(t, f.a.branchID)
	for _, role := range []sqlc.StaffRole{sqlc.StaffRoleWaiter, sqlc.StaffRoleKitchen} {
		sess := f.a.staffFor(role)
		t.Run("branch-settings/"+string(role), func(t *testing.T) {
			rec := call(t, sess, http.MethodPatch, "/branches/x", branch, `{"tax_rate":0.5}`, branches.UpdateBranch)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("got %d, want 403 (body: %s)", rec.Code, strings.TrimSpace(rec.Body.String()))
			}
			if after := f.branchTaxRate(t, f.a.branchID); after != before {
				t.Errorf("tax_rate changed from %q to %q", before, after)
			}
		})
		t.Run("loyalty-program/"+string(role), func(t *testing.T) {
			rec := call(t, sess, http.MethodPut, "/branches/x/loyalty/program", branch, `{}`, loy.PutProgram)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("got %d, want 403", rec.Code)
			}
		})
		t.Run("loyalty-adjust/"+string(role), func(t *testing.T) {
			rec := call(t, sess, http.MethodPost, "/branches/x/loyalty/accounts/1/adjust", loyaltyParams, `{}`, loy.Adjust)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("got %d, want 403", rec.Code)
			}
		})
	}
	t.Run("loyalty-redeem/kitchen", func(t *testing.T) {
		rec := call(t, f.a.kitchen, http.MethodPost, "/branches/x/loyalty/accounts/1/redeem", loyaltyParams, `{}`, loy.Redeem)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("got %d, want 403", rec.Code)
		}
	})
}

// TestMoneyHandlers_RoleMatrixMatchesPolicy runs every money handler as every role
// with the flag off and compares allow/deny to authz's policy table, read at
// runtime. A policy edit that a handler does not follow fails here. Handlers on
// the central path follow automatically; a handler with its own role list (branch
// settings) fails the moment the two diverge.
func TestMoneyHandlers_RoleMatrixMatchesPolicy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newRecoveryFixture(t)
	branches := NewBranchHandler(f.repos, nil, nil, f.auditW)

	type row struct {
		name string
		// handler is the Receiver.Method this row exercises; every call site that
		// passes a role-enforced action to requireAuthorized must have a row.
		handler string
		action  authz.Action
		// invoke runs the handler as sess and returns the recorder plus the audit
		// resource id of the denial row.
		invoke func(t *testing.T, sess services.StaffSession) (*httptest.ResponseRecorder, string)
		// resource is what the policy is asked about.
		resource func(t *testing.T) authz.Resource
		// centralDenial: the denial goes through requireAuthorized, so the body and
		// audit row are checked too.
		centralDenial bool
	}
	promoRes := func(*testing.T) authz.Resource { return authz.PromoResource(0, f.a.branchID, f.a.orgID) }
	rows := []row{
		{"settle", "PaymentHandler.Settle", authz.ActionPaymentSettleStaff,
			func(t *testing.T, sess services.StaffSession) (*httptest.ResponseRecorder, string) {
				_, _, p := f.freezeSession(t, f.a, sqlc.PaymentStatusRequiresStaffConfirmation)
				return settlePayment(t, f.paymentHandler(false), sess, p.ID), strconv.FormatInt(p.ID, 10)
			},
			func(*testing.T) authz.Resource { return f.a.resource("1") }, true},
		{"cancel", "PaymentHandler.Cancel", authz.ActionPaymentCancelStaff,
			func(t *testing.T, sess services.StaffSession) (*httptest.ResponseRecorder, string) {
				_, _, p := f.freezeSession(t, f.a, sqlc.PaymentStatusRequiresStaffConfirmation)
				return cancelPayment(t, f.paymentHandler(false), sess, p.ID, `{"reason":"matrix"}`), strconv.FormatInt(p.ID, 10)
			},
			func(*testing.T) authz.Resource { return f.a.resource("1") }, true},
		{"force-close", "SessionHandler.ForceClose", authz.ActionSessionForceClose,
			func(t *testing.T, sess services.StaffSession) (*httptest.ResponseRecorder, string) {
				s, _ := f.openSession(t, f.a)
				return forceClose(t, f.sessionHandler(false), sess, s.Session.ID, `{"reason":"matrix"}`), s.Session.ID.String()
			},
			func(*testing.T) authz.Resource {
				return authz.Resource{Type: authz.ResourceTypeSession, ID: "x", Scope: authz.Scope{OrganizationID: f.a.orgID, BranchID: f.a.branchID}}
			}, true},
		{"promo-create", "PromoHandler.CreatePromo", authz.ActionPromoCreate,
			func(t *testing.T, sess services.StaffSession) (*httptest.ResponseRecorder, string) {
				code := "MTX" + strings.ToUpper(uuid.NewString()[:8])
				return call(t, sess, http.MethodPost, "/branches/x/promos", idParam(f.a.branchID), promoBody(code, 5), f.promoHandler(false).CreatePromo), "0"
			}, promoRes, true},
		{"promo-update", "PromoHandler.UpdatePromo", authz.ActionPromoCreate,
			func(t *testing.T, sess services.StaffSession) (*httptest.ResponseRecorder, string) {
				p := f.seedPromo(t, f.a, true)
				return call(t, sess, http.MethodPatch, "/branches/x/promos/y", promoParams(f.a.branchID, p.ID), promoBody(p.Code, 5), f.promoHandler(false).UpdatePromo), strconv.FormatInt(p.ID, 10)
			}, promoRes, true},
		{"promo-deactivate", "PromoHandler.DeactivatePromo", authz.ActionPromoDeactivate,
			func(t *testing.T, sess services.StaffSession) (*httptest.ResponseRecorder, string) {
				p := f.seedPromo(t, f.a, true)
				return call(t, sess, http.MethodDelete, "/branches/x/promos/y", promoParams(f.a.branchID, p.ID), "", f.promoHandler(false).DeactivatePromo), strconv.FormatInt(p.ID, 10)
			}, promoRes, true},
		{"promo-activate", "PromoHandler.ActivatePromo", authz.ActionPromoDeactivate,
			func(t *testing.T, sess services.StaffSession) (*httptest.ResponseRecorder, string) {
				p := f.seedPromo(t, f.a, false)
				return call(t, sess, http.MethodPost, "/branches/x/promos/y/activate", promoParams(f.a.branchID, p.ID), "", f.promoHandler(false).ActivatePromo), strconv.FormatInt(p.ID, 10)
			}, promoRes, true},
		{"branch-settings", "BranchHandler.UpdateBranch", authz.ActionBranchUpdateSettings,
			func(t *testing.T, sess services.StaffSession) (*httptest.ResponseRecorder, string) {
				return call(t, sess, http.MethodPatch, "/branches/x", idParam(f.a.branchID), `{"tax_rate":0.05}`, branches.UpdateBranch), ""
			},
			func(*testing.T) authz.Resource {
				return authz.Resource{Type: authz.ResourceTypeBranch, ID: strconv.FormatInt(f.a.branchID, 10), Scope: authz.Scope{OrganizationID: f.a.orgID, BranchID: f.a.branchID}}
			}, false},
	}

	covered := map[authz.Action]bool{}
	coveredHandlers := map[string]bool{}
	for _, r := range rows {
		covered[r.action] = true
		coveredHandlers[r.handler] = true
		for _, role := range allStaffRoles {
			t.Run(r.name+"/"+string(role), func(t *testing.T) {
				want := policyAllows(f.a, role, r.action, r.resource(t))
				before := len(f.auditEntries(t, "authz.denied", "0"))
				rec, resourceID := r.invoke(t, f.a.staffFor(role))
				if want {
					if rec.Code == http.StatusForbidden {
						t.Fatalf("policy allows %s to %s but the handler answered 403 (body: %s)", role, r.name, strings.TrimSpace(rec.Body.String()))
					}
					return
				}
				if rec.Code != http.StatusForbidden {
					t.Fatalf("policy denies %s %s but the handler answered %d (body: %s)", role, r.name, rec.Code, strings.TrimSpace(rec.Body.String()))
				}
				if r.centralDenial {
					assertDenied(t, f, rec, resourceID, before)
				}
			})
		}
	}
	for _, action := range authz.RoleEnforcedActions() {
		if !covered[action] {
			t.Errorf("action %s is role-enforced regardless of the flag but no handler row exercises it", action)
		}
	}
	for _, site := range roleEnforcedCallSites(t) {
		if !coveredHandlers[site] {
			t.Errorf("%s calls requireAuthorized with a role-enforced action but the matrix has no row for it; add one", site)
		}
	}
}

// roleEnforcedCallSites parses the non-test sources of this package and returns the
// Receiver.Method of every function that passes a role-enforced authz action
// (authz.RoleEnforcedActions) to requireAuthorized. Action identifiers are resolved
// to their string values from the authz package's own constants.
func roleEnforcedCallSites(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	authzFiles := parseNonTestFiles(t, fset, "../authz")
	values := map[string]string{}
	for _, file := range authzFiles {
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, id := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if v, err := strconv.Unquote(lit.Value); err == nil {
							values[id.Name] = v
						}
					}
				}
			}
		}
	}
	enforced := map[string]bool{}
	for _, a := range authz.RoleEnforcedActions() {
		enforced[string(a)] = true
	}
	handlerFiles := parseNonTestFiles(t, fset, ".")
	seen := map[string]bool{}
	var sites []string
	for _, file := range handlerFiles {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				recv := fn.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "requireAuthorized" {
					return true
				}
				for _, arg := range call.Args {
					sel, ok := arg.(*ast.SelectorExpr)
					if !ok {
						continue
					}
					if pkgID, ok := sel.X.(*ast.Ident); ok && pkgID.Name == "authz" && enforced[values[sel.Sel.Name]] && !seen[name] {
						seen[name] = true
						sites = append(sites, name)
					}
				}
				return true
			})
		}
	}
	if len(sites) == 0 {
		t.Fatal("found no requireAuthorized call sites with a role-enforced action; the scanner is broken")
	}
	return sites
}

// parseNonTestFiles parses every non-test .go file in dir.
func parseNonTestFiles(t *testing.T, fset *token.FileSet, dir string) []*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var files []*ast.File
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		files = append(files, f)
	}
	return files
}
