package notifications

import (
	"context"
	"fmt"

	"github.com/bid-hub/admin-backend/core/domain"
	"github.com/google/uuid"
)

// Refund-due reasons for NotifyRefundDue.
const (
	RefundDueTicketNotAdded  = "ticket_not_added"   // ticket paid after the auction stopped selling
	RefundDueWinNoLongerOpen = "win_no_longer_open" // winner payment arrived late or twice
)

// NotifyRefundDue tells a customer that money was taken but nothing was given for it, and that it
// will be refunded (in-app, SMS, Telegram DM). It replaces the misleading "payment failed" message.
func (s *Service) NotifyRefundDue(ctx context.Context, participantID string, auctionID uuid.UUID, title string, amount domain.Money, txRef string, reason string) error {
	uid, err := uuid.Parse(participantID)
	if err != nil {
		return nil
	}
	name := displayName(title)
	what := fmt.Sprintf("We could not add your ticket for '%s' because ticket sales had closed.", name)
	if reason == RefundDueWinNoLongerOpen {
		what = fmt.Sprintf("Your payment for '%s' arrived after this win was closed or was already paid.", name)
	}
	msg := fmt.Sprintf("%s Your payment of %s ETB will be refunded. Ref: %s", what, amount.String(), txRef)
	aid := auctionID
	n := &domain.Notification{
		ID:        uuid.New(),
		UserID:    uid,
		UserType:  domain.UserTypeParticipant,
		Type:      domain.NotificationTypePaymentRefundDue,
		Title:     "Your payment will be refunded",
		Message:   msg,
		ActionURL: auctionActionURL(auctionID),
		AuctionID: &aid,
		Priority:  domain.NotificationPriorityHigh,
	}
	if err := s.createAndInvalidate(ctx, n); err != nil {
		return err
	}
	sms := "CarraMarket: " + msg
	if len(sms) > 300 {
		sms = sms[:297] + "..."
	}
	s.sendParticipantSMS(participantID, sms)
	s.sendParticipantTelegram(ctx, participantID, msg, "Open CarraMarket")
	return nil
}
