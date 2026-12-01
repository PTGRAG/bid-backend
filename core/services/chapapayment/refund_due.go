package chapapayment

import (
	"context"
	"fmt"

	"github.com/bid-hub/admin-backend/core/domain"
	"github.com/google/uuid"
)

// Why a captured payment is owed back (the notifications service words the message from these).
const (
	RefundDueTicketNotAdded  = "ticket_not_added"
	RefundDueWinNoLongerOpen = "win_no_longer_open"
)

// RefundDueNotifier tells a customer their payment will be refunded. The notifications service
// implements it.
type RefundDueNotifier interface {
	NotifyRefundDue(ctx context.Context, participantID string, auctionID uuid.UUID, title string, amount domain.Money, txRef string, reason string) error
}

// refundDue handles a captured payment that gave the customer nothing. The payment is flagged for a
// staff refund and never retried, the customer is told the money will come back, and (alert=true)
// staff are told where to refund it. A free checkout (nothing charged) instead gives its free
// entrance and free bids back.
func (s *Service) refundDue(ctx context.Context, txRef string, userID, auctionID uuid.UUID, amount domain.Money, reason, detail string, alert bool) {
	if amount.IsZero() {
		if err := s.repo.MarkRefunded(ctx, txRef); err != nil {
			s.log.Error("chapa_free_checkout_release_failed", "tx_ref", txRef, "error", err)
		}
		return
	}
	if err := s.repo.FlagForRefund(ctx, txRef, "refund needed: "+detail); err != nil {
		s.log.Error("chapa_flag_for_refund_failed", "tx_ref", txRef, "error", err)
	}
	s.capturePaymentIssue(txRef, "refund_due", nil)
	title := s.auctionTitle(auctionID)
	if n, ok := s.notificationSvc.(RefundDueNotifier); ok && n != nil {
		if err := n.NotifyRefundDue(ctx, userID.String(), auctionID, title, amount, txRef, reason); err != nil {
			s.log.Error("refund_due_notification_failed", "tx_ref", txRef, "error", err)
		}
	}
	if alert {
		s.alertAdmin(ctx, fmt.Sprintf(
			"Refund needed: customer paid but got nothing\ntx_ref: %s\nauction: %s (%s)\nuser: %s\namount: %s ETB\nwhy: %s\nRefund it in Staff > Payments (Needs refund).",
			txRef, title, auctionID.String(), userID.String(), amount.String(), detail))
	}
}
