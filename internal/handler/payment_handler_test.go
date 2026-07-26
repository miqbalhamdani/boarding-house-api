package handler

import (
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/iqbal-hamdani/go-backend/pkg/auth"
)

// TestPaymentRoutes_Register pins the route surface of the merged payment module.
//
// It exists mainly as a wiring guard: gin panics at registration time when a
// static segment collides with a wildcard sibling, and `POST /owner/bills/
// :bill_id/payments` sits next to bill_handler's static
// `POST /owner/bills/generate-monthly`. Registering both handlers together is the
// only way that clash surfaces before startup.
func TestPaymentRoutes_Register(t *testing.T) {
	gin.SetMode(gin.TestMode)

	mgr := auth.NewManager("test-secret", 60, 720)
	r := gin.New()
	v1 := r.Group("/api/v1")

	// Registered together on purpose — see the doc comment.
	NewBillHandler(nil, mgr).Register(v1)
	NewPaymentHandler(nil, mgr).Register(v1)

	registered := map[string]bool{}
	for _, ri := range r.Routes() {
		registered[ri.Method+" "+ri.Path] = true
	}

	want := []string{
		"POST /api/v1/owner/bills/:bill_id/payments",
		"GET /api/v1/owner/payments",
		"GET /api/v1/owner/payments/:payment_id",
		"POST /api/v1/owner/payments/:payment_id/verify",
		"POST /api/v1/owner/payments/:payment_id/reject",
		"POST /api/v1/tenant/bills/:bill_id/payment-proofs",
		"GET /api/v1/tenant/bills/:bill_id/payment",
	}
	for _, route := range want {
		if !registered[route] {
			t.Errorf("route not registered: %s", route)
		}
	}

	// The pre-merge surface is gone, not aliased: two write paths for one concept
	// is exactly what this change removed, so a reappearing legacy route should
	// fail the build rather than quietly work.
	gone := []string{
		"POST /api/v1/owner/payments/manual",
		"POST /api/v1/owner/bills/:bill_id/manual-payment-submissions",
		"POST /api/v1/tenant/bills/:bill_id/manual-payment-submissions",
		"GET /api/v1/tenant/bills/:bill_id/manual-payment-submission",
		"POST /api/v1/tenant/manual-payment-submissions/:submission_id/cancel",
		"GET /api/v1/owner/manual-payment-submissions",
		"GET /api/v1/owner/manual-payment-submissions/:submission_id",
		"POST /api/v1/owner/manual-payment-submissions/:submission_id/approve",
		"POST /api/v1/owner/manual-payment-submissions/:submission_id/reject",
	}
	for _, route := range gone {
		if registered[route] {
			t.Errorf("removed route is still registered: %s", route)
		}
	}
}
