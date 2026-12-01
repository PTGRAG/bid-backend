//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/bid-hub/admin-backend/core/domain"
	"github.com/bid-hub/admin-backend/testutil"
	"github.com/google/uuid"
)

// A participant whose ticket was refunded is out of the auction: their bids can't win, don't make
// other bids non-unique, aren't in the published results and earn no near-miss free bids.

func TestRefundedParticipant_BidsDoNotCount(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a := testutil.SeedAuction(t, s.PG, testutil.AuctionOpts{Status: domain.AuctionStatusActive, EntranceFee: m(50)})
	seed := func(vals ...float64) (string, *domain.AuctionParticipation) {
		uid := testutil.SeedParticipant(t, s.PG, domain.Zero())
		p := testutil.SeedAuctionParticipation(t, s.PG, a.ID, uid)
		for _, v := range vals {
			testutil.SeedBid(t, s.PG, a.ID, uid.String(), m(v))
		}
		return uid.String(), p
	}
	refunded, rp := seed(2, 3) // lowest unique 2, and also on 3
	honest, _ := seed(3)       // unique 3 once the refunded bids are void
	runnerUp, _ := seed(5)
	if err := s.LUB.RefundParticipation(ctx, rp.ID); err != nil {
		t.Fatal(err)
	}

	if err := s.PG.DB.Exec(`UPDATE auctions SET close_at = NOW() - interval '1 minute' WHERE id = ?`, a.ID).Error; err != nil {
		t.Fatal(err)
	}
	res, err := s.LUB.ExecuteDraw(ctx, a.ID, "test", uuid.Nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasWinner || res.WinnerParticipant != honest {
		t.Fatalf("winner = %s (bid %v), want the honest bidder on 3", res.WinnerParticipant, res.WinnerBidValue)
	}

	audit, err := s.LUB.GetAuctionAudit(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range audit.Entries {
		if e.BidValue.Equal(m(2)) {
			t.Fatal("refunded bid 2 is in the published results")
		}
		if e.BidValue.Equal(m(3)) && (e.Count != 1 || !e.IsUnique || !e.IsWinner) {
			t.Fatalf("bid 3 entry = %+v, want one unique winning bid", e)
		}
	}

	// Winner pays: the runner-up gets a near-miss free bid, the refunded participant does not.
	o := openOffer(t, s, a.ID)
	if err := s.Chapa.ProcessVerified(ctx, chapaSuccess(winnerCheckout(t, s, o), o.BidValue.String())); err != nil {
		t.Fatalf("winner payment: %v", err)
	}
	if got := balance(t, s, runnerUp); got != 1 {
		t.Fatalf("runner-up balance = %d, want 1", got)
	}
	if got := balance(t, s, refunded); got != 0 {
		t.Fatalf("refunded participant balance = %d, want 0", got)
	}
}
