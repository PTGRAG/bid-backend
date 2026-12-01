//go:build integration

package integration

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/bid-hub/admin-backend/adapters/repository/postgres"
	"github.com/bid-hub/admin-backend/core/domain"
	"github.com/bid-hub/admin-backend/core/ports"
	"github.com/bid-hub/admin-backend/core/services/chapapayment"
	"github.com/bid-hub/admin-backend/core/services/paymentledger"
	"github.com/bid-hub/admin-backend/testutil"
	"github.com/google/uuid"
)

// Payments that take money but give nothing are flagged "needs refund" and can be refunded from
// the staff payments list; the customer is told the money comes back, never "payment failed".

// refundChapa says every payment succeeded and accepts refunds, counting them.
type refundChapa struct {
	mu      sync.Mutex
	refunds int
	delay   time.Duration
}

func (f *refundChapa) InitializeTransaction(ports.ChapaInitializeRequest) (*ports.ChapaInitializeResponse, error) {
	return nil, errors.New("not used")
}
func (f *refundChapa) VerifyTransaction(tx string) (*ports.ChapaTransactionSnapshot, error) {
	time.Sleep(f.delay)
	return &ports.ChapaTransactionSnapshot{TxRef: tx, Status: "success", Reference: "CH-" + tx}, nil
}
func (f *refundChapa) InitiateRefund(string, float64, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refunds++
	return "RF-1", nil
}
func (f *refundChapa) VerifyRefund(string) (string, error) { return "refunded", nil }

func refunder(s *testutil.Stack, c *refundChapa) *paymentledger.Service {
	return paymentledger.NewService(s.Ledger, postgres.NewRefundRecordRepository(s.PG.DB), c, s.LUB, s.Audit)
}

func ticketCheckout(t *testing.T, s *testutil.Stack, auctionID, userID uuid.UUID, bids ...float64) string {
	t.Helper()
	vals := make([]domain.Money, 0, len(bids))
	for _, b := range bids {
		vals = append(vals, m(b))
	}
	tx := "R-" + uuid.NewString()[:12]
	if err := s.Chapa.CreateCheckoutPayment(context.Background(), chapapayment.CheckoutRequest{
		TxRef: tx, UserID: userID, AuctionID: auctionID, Amount: m(50), BidValues: vals,
	}); err != nil {
		t.Fatal(err)
	}
	return tx
}

func paidSnap(tx string, auctionID, userID uuid.UUID, amount string) *chapapayment.VerifiedSnapshot {
	return &chapapayment.VerifiedSnapshot{
		TxRef: tx, APIStatus: "success", DataStatus: "success", Amount: amount,
		Meta: map[string]interface{}{"auction_id": auctionID.String(), "user_id": userID.String()},
	}
}

func closeNow(t *testing.T, s *testutil.Stack, auctionID uuid.UUID) {
	t.Helper()
	if err := s.PG.DB.Exec("UPDATE auctions SET close_at = NOW() - interval '1 minute' WHERE id = ?", auctionID).Error; err != nil {
		t.Fatal(err)
	}
}

func TestRefund_TicketPaidAfterCloseIsFlaggedAndRefundable(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a := testutil.SeedAuction(t, s.PG, testutil.AuctionOpts{Status: domain.AuctionStatusActive, EntranceFee: m(50)})
	u := testutil.SeedParticipant(t, s.PG, domain.Zero())
	tx := ticketCheckout(t, s, a.ID, u, 5)
	closeNow(t, s, a.ID)

	if err := s.Chapa.ProcessVerified(ctx, paidSnap(tx, a.ID, u, "50")); err != nil {
		t.Fatalf("ProcessVerified: %v", err)
	}
	p, _ := s.Ledger.GetByTxRef(ctx, tx)
	if p.Status != domain.PaymentStatusSuccess || !p.Processed || !p.NeedsRefund {
		t.Fatalf("payment = %s processed=%v needsRefund=%v, want success/processed/needs refund", p.Status, p.Processed, p.NeedsRefund)
	}
	if part, _ := s.LUB.GetParticipation(a.ID, u.String()); part != nil {
		t.Fatal("no ticket may be issued after close")
	}
	if n := countNotifications(t, s, u.String(), domain.NotificationTypePaymentFailed); n != 0 {
		t.Fatalf("customer was told the payment failed (%d) although it was taken", n)
	}
	if n := countNotifications(t, s, u.String(), domain.NotificationTypePaymentRefundDue); n != 1 {
		t.Fatalf("refund-due messages = %d, want 1", n)
	}
	if !hasAlert(s, "Refund needed") {
		t.Fatal("staff were not alerted")
	}
	// Retries leave it alone.
	if n, _ := s.Chapa.RetryUnprocessedPayments(ctx, 50); n != 0 {
		t.Fatalf("retry picked up a flagged payment (%d)", n)
	}

	view := &domain.PaymentStaffView{Payment: *p}
	if !paymentledger.RefundEligible(view) {
		t.Fatal("staff list must offer Refund on a flagged payment")
	}
	c := &refundChapa{}
	if err := refunder(s, c).Refund(ctx, tx, uuid.New(), "auction closed"); err != nil {
		t.Fatalf("Refund: %v", err)
	}
	p, _ = s.Ledger.GetByTxRef(ctx, tx)
	if p.Status != domain.PaymentStatusRefunded || p.NeedsRefund || c.refunds != 1 {
		t.Fatalf("after refund: status=%s needsRefund=%v chapa refunds=%d", p.Status, p.NeedsRefund, c.refunds)
	}
}

func TestRefund_ExtraTicketAfterCloseIsFlaggedNotSilent(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a := testutil.SeedAuction(t, s.PG, testutil.AuctionOpts{Status: domain.AuctionStatusActive, EntranceFee: m(50)})
	u := testutil.SeedParticipant(t, s.PG, domain.Zero())
	part := testutil.SeedAuctionParticipation(t, s.PG, a.ID, u)
	tx := ticketCheckout(t, s, a.ID, u, 7, 8)
	closeNow(t, s, a.ID)

	if err := s.Chapa.ProcessVerified(ctx, paidSnap(tx, a.ID, u, "100")); err != nil {
		t.Fatalf("ProcessVerified: %v", err)
	}
	p, _ := s.Ledger.GetByTxRef(ctx, tx)
	if !p.NeedsRefund || !hasAlert(s, "Refund needed") {
		t.Fatalf("needsRefund=%v alerted=%v, want both", p.NeedsRefund, hasAlert(s, "Refund needed"))
	}

	// Refunding it must not cancel the ticket the customer paid for earlier.
	if err := refunder(s, &refundChapa{}).Refund(ctx, tx, uuid.New(), ""); err != nil {
		t.Fatalf("Refund: %v", err)
	}
	got, _ := s.LUB.GetParticipation(a.ID, u.String())
	if got == nil || got.ID != part.ID || got.Status != domain.ParticipationStatusActive {
		t.Fatalf("earlier ticket changed by the refund: %+v", got)
	}
}

func TestRefund_DoubleClickStartsOneRefund(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a := testutil.SeedAuction(t, s.PG, testutil.AuctionOpts{Status: domain.AuctionStatusActive, EntranceFee: m(50)})
	u := testutil.SeedParticipant(t, s.PG, domain.Zero())
	tx := ticketCheckout(t, s, a.ID, u, 5)
	closeNow(t, s, a.ID)
	_ = s.Chapa.ProcessVerified(ctx, paidSnap(tx, a.ID, u, "50"))

	c := &refundChapa{delay: 50 * time.Millisecond}
	svc := refunder(s, c)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = svc.Refund(ctx, tx, uuid.New(), "")
		}(i)
	}
	wg.Wait()
	if c.refunds != 1 {
		t.Fatalf("Chapa refunds = %d, want 1 (errors: %v)", c.refunds, errs)
	}
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("want exactly one refund to go through, got %v", errs)
	}
}

func TestCheckout_RefusedInTheLastMinutes(t *testing.T) {
	s := stack(t)
	a := testutil.SeedAuction(t, s.PG, testutil.AuctionOpts{Status: domain.AuctionStatusActive, EntranceFee: m(50)})
	u := testutil.SeedParticipant(t, s.PG, domain.Zero())
	if _, err := s.LUB.ValidateAuctionAndBid(a.ID, u.String(), m(5)); err != nil {
		t.Fatalf("a day before close: %v", err)
	}
	s.PG.DB.Exec("UPDATE auctions SET close_at = NOW() + interval '2 minutes' WHERE id = ?", a.ID)
	var appErr *domain.AppError
	if _, err := s.LUB.ValidateAuctionAndBid(a.ID, u.String(), m(5)); !errors.As(err, &appErr) || appErr.Code != 422 {
		t.Fatalf("2 minutes before close: %v, want 422", err)
	}
}

func winnerPay(s *testutil.Stack, tx string, o *domain.WinnerOffer) error {
	return s.Chapa.ProcessVerified(context.Background(), &chapapayment.VerifiedSnapshot{
		TxRef: tx, APIStatus: "success", DataStatus: "success", Amount: o.BidValue.String(),
	})
}

func TestWinnerPayment_SimultaneousConfirmationsAreNotARefund(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		before := len(s.Admin.Messages())
		a, ids := drawnAuction(t, s, [][]float64{{4}, {9}})
		o := openOffer(t, s, a.ID)
		tx := "W-" + uuid.NewString()[:12]
		if err := s.Chapa.CreateWinnerPendingPayment(ctx, tx, o); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for k := 0; k < 2; k++ { // webhook and return page at the same moment
			wg.Add(1)
			go func() { defer wg.Done(); _ = winnerPay(s, tx, o) }()
		}
		wg.Wait()
		for _, msg := range s.Admin.Messages()[before:] {
			if contains(msg, "Refund needed") {
				t.Fatalf("run %d: false refund alert for a winner who paid once:\n%s", i, msg)
			}
		}
		p, _ := s.Ledger.GetByTxRef(ctx, tx)
		if p.NeedsRefund || !p.Processed {
			t.Fatalf("run %d: payment needsRefund=%v processed=%v", i, p.NeedsRefund, p.Processed)
		}
		if n := countNotifications(t, s, ids[0], domain.NotificationTypeWinnerPaid); n != 1 {
			t.Fatalf("run %d: winner-paid messages = %d, want 1", i, n)
		}
	}
}

func TestWinnerPayment_SecondPaymentIsFlaggedAndRefundable(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a, ids := drawnAuction(t, s, [][]float64{{4}, {9}})
	o := openOffer(t, s, a.ID)
	tx1, tx2 := "W-1"+uuid.NewString()[:10], "W-2"+uuid.NewString()[:10]
	_ = s.Chapa.CreateWinnerPendingPayment(ctx, tx1, o)
	_ = s.Chapa.CreateWinnerPendingPayment(ctx, tx2, o)
	if err := winnerPay(s, tx1, o); err != nil {
		t.Fatal(err)
	}
	if err := winnerPay(s, tx2, o); err != nil {
		t.Fatal(err)
	}
	p2, _ := s.Ledger.GetByTxRef(ctx, tx2)
	if !p2.NeedsRefund {
		t.Fatal("the second winner payment must be flagged for refund")
	}
	if n := countNotifications(t, s, ids[0], domain.NotificationTypePaymentRefundDue); n != 1 {
		t.Fatalf("refund-due messages = %d, want 1", n)
	}
	if err := refunder(s, &refundChapa{}).Refund(ctx, tx2, uuid.New(), ""); err != nil {
		t.Fatalf("Refund: %v", err)
	}
	part, _ := s.LUB.GetParticipation(a.ID, ids[0])
	if part == nil || part.Status != domain.ParticipationStatusActive {
		t.Fatal("refunding the extra winner payment must not touch the winner's ticket")
	}
	if paid, _ := s.WinnerOffers.GetByID(o.ID); paid.Status != domain.WinnerOfferPaid || paid.PaymentTxRef != tx1 {
		t.Fatalf("offer = %s via %s, want paid via the first payment", paid.Status, paid.PaymentTxRef)
	}
}

func TestWinnerPayment_OpenCheckoutIsReused(t *testing.T) {
	s := stack(t)
	ctx := context.Background()
	a, _ := drawnAuction(t, s, [][]float64{{4}})
	o := openOffer(t, s, a.ID)
	if _, _, ok := s.Chapa.OpenWinnerCheckout(ctx, o.ID); ok {
		t.Fatal("no checkout yet")
	}
	tx := "W-" + uuid.NewString()[:12]
	_ = s.Chapa.CreateWinnerPendingPayment(ctx, tx, o)
	s.Chapa.RememberCheckoutURL(ctx, tx, "https://checkout.example/abc")
	url, ref, ok := s.Chapa.OpenWinnerCheckout(ctx, o.ID)
	if !ok || ref != tx || url != "https://checkout.example/abc" {
		t.Fatalf("reuse = %v %q %q", ok, ref, url)
	}
	_ = winnerPay(s, tx, o)
	if _, _, ok := s.Chapa.OpenWinnerCheckout(ctx, o.ID); ok {
		t.Fatal("a paid checkout must not be handed out again")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
