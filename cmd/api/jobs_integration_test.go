//go:build integration

package main

import (
	"context"
	"testing"

	"github.com/bid-hub/admin-backend/core/domain"
	"github.com/bid-hub/admin-backend/platform/env"
	"github.com/bid-hub/admin-backend/testutil"
	"github.com/google/uuid"
)

// The background jobs record most winner payments (webhook retries, reconciliation), so they need
// the same free-bid store as the API or the near-miss credit is silently skipped.
func TestJobServices_HaveFreeBids(t *testing.T) {
	pg := testutil.MustStartPostgres(t)
	pg.Reset(t)
	jobs, err := buildJobServices(pg.DB, &env.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.lub.UpdateNearMissSettings(context.Background(), domain.DefaultNearMissSettings(), uuid.Nil); err != nil {
		t.Fatalf("background jobs have no free-bid store: %v", err)
	}
}
