//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bid-hub/admin-backend/core/domain"
	"github.com/bid-hub/admin-backend/testutil"
	"github.com/google/uuid"
)

// Incident 2026-11-30: a cancelled auction was set back to "active" by hand in the database. Its
// close time had passed, so the every-minute draw job picked a winner from the old bids and sent
// them a winner SMS. These tests pin down that this can no longer happen.

// auctionWithBid seeds an active auction closing at closeAt with one unique bid.
func auctionWithBid(t *testing.T, s *testutil.Stack, closeAt time.Time) (*domain.Auction, string) {
	t.Helper()
	a := testutil.SeedAuction(t, s.PG, testutil.AuctionOpts{Status: domain.AuctionStatusActive, EntranceFee: m(50)})
	uid := testutil.SeedParticipant(t, s.PG, domain.Zero())
	testutil.SeedAuctionParticipation(t, s.PG, a.ID, uid)
	testutil.SeedBid(t, s.PG, a.ID, uid.String(), m(7))
	if err := s.PG.DB.Exec(`UPDATE auctions SET close_at = ? WHERE id = ?`, closeAt, a.ID).Error; err != nil {
		t.Fatal(err)
	}
	return a, uid.String()
}

func auctionStatus(t *testing.T, s *testutil.Stack, id uuid.UUID) (string, *time.Time) {
	t.Helper()
	var row struct {
		Status      string
		CancelledAt *time.Time
	}
	if err := s.PG.DB.Raw(`SELECT status, cancelled_at FROM auctions WHERE id = ?`, id).Scan(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row.Status, row.CancelledAt
}

func countAlerts(s *testutil.Stack, substr string) int {
	n := 0
	for _, msg := range s.Admin.Messages() {
		if strings.Contains(msg, substr) {
			n++
		}
	}
	return n
}

func TestCancelled_HandEditBackToActiveIsRefused(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a, _ := auctionWithBid(t, s, time.Now().UTC().Add(-48*time.Hour))
	if err := s.LUB.CancelAuction(ctx, a.ID, uuid.Nil); err != nil {
		t.Fatal(err)
	}
	if st, at := auctionStatus(t, s, a.ID); st != "cancelled" || at == nil {
		t.Fatalf("after cancel: status=%s cancelled_at=%v", st, at)
	}

	// Exactly what happened in the incident: a hand-written UPDATE.
	err := s.PG.DB.Exec(`UPDATE auctions SET status = 'active' WHERE id = ?`, a.ID).Error
	if err == nil || !strings.Contains(err.Error(), "cannot be set to active") {
		t.Fatalf("expected the database to refuse reopening, got %v", err)
	}
	// Clearing cancelled_at by hand is ignored too.
	if err := s.PG.DB.Exec(`UPDATE auctions SET cancelled_at = NULL WHERE id = ?`, a.ID).Error; err != nil {
		t.Fatal(err)
	}
	if _, at := auctionStatus(t, s, a.ID); at == nil {
		t.Fatal("cancelled_at was cleared")
	}
}

func TestCancelled_DeliberatelyReopenedAuctionIsNeverDrawn(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a, winner := auctionWithBid(t, s, time.Now().UTC().Add(-10*time.Minute))
	if err := s.LUB.CancelAuction(ctx, a.ID, uuid.Nil); err != nil {
		t.Fatal(err)
	}
	// Reopen with the escape hatch (the only way past the trigger).
	tx := s.PG.DB.Begin()
	if err := tx.Exec(`SET LOCAL carra.allow_uncancel = 'on'`).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec(`UPDATE auctions SET status = 'active' WHERE id = ?`, a.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 3; i++ { // three scheduler ticks
		if err := s.LUB.ProcessDueAuctions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if st, _ := auctionStatus(t, s, a.ID); st != "active" {
		t.Fatalf("status = %s, want it left alone", st)
	}
	if o, _ := s.WinnerOffers.GetOpen(a.ID); o != nil {
		t.Fatal("a winner offer was opened for a cancelled auction")
	}
	if n := countNotifications(t, s, winner, domain.NotificationTypeAuctionWinner); n != 0 {
		t.Fatalf("winner notifications = %d, want 0", n)
	}
	if n := countAlerts(s, "Draw NOT run automatically"); n != 1 {
		t.Fatalf("staff alerts = %d, want exactly 1: %v", n, s.Admin.Messages())
	}
	// Staff can't draw it by hand either.
	if _, err := s.LUB.ExecuteDraw(ctx, a.ID, "manual", uuid.Nil); err == nil {
		t.Fatal("manual draw on a once-cancelled auction should be refused")
	}
}

func TestCancelled_StaleCloseTimeWaitsForStaff(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a, winner := auctionWithBid(t, s, time.Now().UTC().Add(-72*time.Hour))

	if err := s.LUB.ProcessDueAuctions(ctx); err != nil {
		t.Fatal(err)
	}
	if o, _ := s.WinnerOffers.GetOpen(a.ID); o != nil {
		t.Fatal("scheduler drew an auction that closed 3 days ago")
	}
	if countAlerts(s, "passed more than 24 hours ago") != 1 {
		t.Fatalf("missing staff alert: %v", s.Admin.Messages())
	}

	// A staff member can still run it on purpose.
	if _, err := s.LUB.ExecuteDraw(ctx, a.ID, "manual", uuid.Nil); err != nil {
		t.Fatal(err)
	}
	if o := openOffer(t, s, a.ID); o.ParticipantID != winner {
		t.Fatalf("offer went to %s, want %s", o.ParticipantID, winner)
	}
}

func TestCancelled_FreshlyClosedAuctionIsStillDrawn(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a, winner := auctionWithBid(t, s, time.Now().UTC().Add(-2*time.Minute))
	if err := s.LUB.ProcessDueAuctions(ctx); err != nil {
		t.Fatal(err)
	}
	if o := openOffer(t, s, a.ID); o.ParticipantID != winner {
		t.Fatalf("offer went to %s, want %s", o.ParticipantID, winner)
	}
	if n := countNotifications(t, s, winner, domain.NotificationTypeAuctionWinner); n != 1 {
		t.Fatalf("winner notifications = %d, want 1", n)
	}
}

func TestCancelled_OpenOfferIsHeldWhenAuctionCancelledAfterDraw(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a, ids := drawnAuction(t, s, [][]float64{{3}})
	o := openOffer(t, s, a.ID)

	// Staff cancel the drawn auction by hand (the containment step for the incident).
	if err := s.PG.DB.Exec(`UPDATE auctions SET status = 'cancelled' WHERE id = ?`, a.ID).Error; err != nil {
		t.Fatal(err)
	}

	c := &clock{}
	s.LUB.SetClock(c.now)
	for _, at := range []time.Duration{-23 * time.Hour, -1 * time.Hour, time.Hour} {
		c.t = o.DueAt.Add(at)
		if err := s.LUB.ProcessWinnerPayments(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := openOffer(t, s, a.ID).RemindersSent; got != 0 {
		t.Fatalf("reminders sent = %d, want 0", got)
	}
	if n := countNotifications(t, s, ids[0], domain.NotificationTypeWinnerPaymentReminder); n != 0 {
		t.Fatalf("reminder notifications = %d, want 0", n)
	}
	if n := countAlerts(s, "Winner payment offer on hold"); n != 1 {
		t.Fatalf("on-hold alerts = %d, want 1: %v", n, s.Admin.Messages())
	}
	c.t = o.DueAt.Add(-time.Hour)
	if _, err := s.LUB.RequirePayableOffer(a.ID, ids[0]); err == nil {
		t.Fatal("payment for a held win should be refused")
	}
}
