//go:build integration

package integration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bid-hub/admin-backend/core/domain"
	"github.com/bid-hub/admin-backend/testutil"
	"github.com/google/uuid"
)

// Staff can no longer draw an auction while bidding is open, or give it a close time in the past
// (which made the every-minute job draw it straight away).

// endBidding moves the close time just into the past, as if bidding had ended normally.
func endBidding(t *testing.T, s *testutil.Stack, id uuid.UUID) {
	t.Helper()
	if err := s.PG.DB.Exec(`UPDATE auctions SET close_at = ? WHERE id = ?`,
		time.Now().UTC().Add(-time.Minute), id).Error; err != nil {
		t.Fatal(err)
	}
}

func appErrStatus(t *testing.T, err error, want int, msg string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected a %d error containing %q, got nil", want, msg)
	}
	var ae *domain.AppError
	if !errors.As(err, &ae) || ae.Code != want || !strings.Contains(ae.Message, msg) {
		t.Fatalf("got %v, want %d %q", err, want, msg)
	}
}

func TestDraw_RefusedWhileBiddingIsOpen(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a := testutil.SeedAuction(t, s.PG, testutil.AuctionOpts{Status: domain.AuctionStatusActive, EntranceFee: m(50)})
	uid := testutil.SeedParticipant(t, s.PG, domain.Zero())
	testutil.SeedAuctionParticipation(t, s.PG, a.ID, uid)
	testutil.SeedBid(t, s.PG, a.ID, uid.String(), m(7))

	_, err := s.LUB.ExecuteDraw(ctx, a.ID, "manual", uuid.New())
	appErrStatus(t, err, 422, "Bidding is still open")
	if o, _ := s.WinnerOffers.GetOpen(a.ID); o != nil {
		t.Fatal("a winner offer was opened while bidding was open")
	}
	if n := countNotifications(t, s, uid.String(), domain.NotificationTypeAuctionWinner); n != 0 {
		t.Fatalf("winner notifications = %d, want 0", n)
	}

	// Closing first is the deliberate way to end early.
	if err := s.LUB.CloseAuction(ctx, a.ID, uuid.New()); err != nil {
		t.Fatal(err)
	}
	res, err := s.LUB.ExecuteDraw(ctx, a.ID, "manual", uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasWinner || res.WinnerParticipant != uid.String() {
		t.Fatalf("draw after close: %+v", res)
	}
}

func TestDraw_PostponedAuctionStillOpenIsRefused(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a := testutil.SeedAuction(t, s.PG, testutil.AuctionOpts{Status: domain.AuctionStatusActive, EntranceFee: m(50)})
	if err := s.LUB.PostponeAuction(ctx, a.ID, time.Now().UTC().Add(48*time.Hour), uuid.New()); err != nil {
		t.Fatal(err)
	}
	_, err := s.LUB.ExecuteDraw(ctx, a.ID, "manual", uuid.New())
	appErrStatus(t, err, 422, "Bidding is still open")
}

func TestEdit_CloseTimeInThePastIsRefused(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a := testutil.SeedAuction(t, s.PG, testutil.AuctionOpts{Status: domain.AuctionStatusActive, EntranceFee: m(50)})
	past := time.Now().UTC().Add(-10 * time.Minute)

	err := s.LUB.UpdateAuctionWithFreeEntrance(ctx, a.ID, &domain.Auction{CloseAt: &past}, nil, uuid.New())
	appErrStatus(t, err, 422, "Close time must be in the future")
	got, _ := s.LUB.GetAuctionByID(a.ID)
	if !got.CloseAt.After(time.Now()) {
		t.Fatalf("close time changed to %v", got.CloseAt)
	}

	// Nothing is drawn by the job.
	if err := s.LUB.ProcessDueAuctions(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.LUB.GetAuctionByID(a.ID); got.Status != domain.AuctionStatusActive {
		t.Fatalf("status = %s, want active", got.Status)
	}
}

func TestEdit_UnchangedCloseTimeIsAccepted(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a := testutil.SeedAuction(t, s.PG, testutil.AuctionOpts{Status: domain.AuctionStatusActive, EntranceFee: m(50)})
	endBidding(t, s, a.ID)
	cur, _ := s.LUB.GetAuctionByID(a.ID)

	// The staff form sends the close time back rounded to the minute along with a title change.
	same := cur.CloseAt.Truncate(time.Minute)
	if err := s.LUB.UpdateAuctionWithFreeEntrance(ctx, a.ID,
		&domain.Auction{Title: "Renamed", CloseAt: &same}, nil, uuid.New()); err != nil {
		t.Fatalf("editing only the title should work: %v", err)
	}
	if got, _ := s.LUB.GetAuctionByID(a.ID); got.Title != "Renamed" {
		t.Fatalf("title = %q", got.Title)
	}

	// Moving the close time to the future is fine.
	future := time.Now().UTC().Add(2 * time.Hour)
	if err := s.LUB.UpdateAuctionWithFreeEntrance(ctx, a.ID,
		&domain.Auction{CloseAt: &future}, nil, uuid.New()); err != nil {
		t.Fatal(err)
	}
}

func TestActivate_CloseTimeInThePastIsRefused(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a := testutil.SeedAuction(t, s.PG, testutil.AuctionOpts{Status: domain.AuctionStatusDraft, EntranceFee: m(50)})
	endBidding(t, s, a.ID)

	err := s.LUB.ActivateAuction(ctx, a.ID, uuid.New())
	appErrStatus(t, err, 422, "Close time is in the past")
	if got, _ := s.LUB.GetAuctionByID(a.ID); got.Status != domain.AuctionStatusDraft {
		t.Fatalf("status = %s, want draft", got.Status)
	}

	future := time.Now().UTC().Add(2 * time.Hour)
	if err := s.LUB.UpdateAuctionWithFreeEntrance(ctx, a.ID, &domain.Auction{CloseAt: &future}, nil, uuid.New()); err != nil {
		t.Fatal(err)
	}
	if err := s.LUB.ActivateAuction(ctx, a.ID, uuid.New()); err != nil {
		t.Fatal(err)
	}
}
