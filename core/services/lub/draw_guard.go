package lub

import (
	"context"
	"fmt"
	"time"

	"github.com/bid-hub/admin-backend/core/domain"
	"github.com/google/uuid"
)

// AutoDrawMaxLateness is how late the scheduler may still run a draw by itself. An auction whose
// close time passed longer ago than this was not "just closed": it was revived or edited by hand,
// or the server was down. Staff are alerted and must run the draw themselves (or set a new close
// time), so a mistaken edit never texts a customer that they won.
const AutoDrawMaxLateness = 24 * time.Hour

// alertAdminOnce sends a staff alert and writes an audit entry the first time key is seen by this
// process. The scheduler runs every minute, so without this a skipped auction would alert forever.
func (s *Service) alertAdminOnce(ctx context.Context, key, action, entityID, details, text string) {
	if _, seen := s.alerted.LoadOrStore(key, struct{}{}); seen {
		return
	}
	s.logAudit(uuid.Nil, action, "auction", entityID, details)
	s.alertAdmin(ctx, text)
}

// autoDrawBlocked says why the scheduler must not draw a, or "" when it may.
func (s *Service) autoDrawBlocked(a *domain.Auction) string {
	if a.CancelledAt != nil {
		return fmt.Sprintf("it was cancelled on %s", formatDue(*a.CancelledAt))
	}
	if a.CloseAt != nil && s.clock().Sub(*a.CloseAt) > AutoDrawMaxLateness {
		return fmt.Sprintf("its close time (%s) passed more than %d hours ago", formatDue(*a.CloseAt), int(AutoDrawMaxLateness.Hours()))
	}
	return ""
}
