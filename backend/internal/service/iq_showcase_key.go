package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// iqShowcaseKeyName is the key the monitor creates for itself. It is a normal
// key of the administrator who set the item up, billed like any other.
const iqShowcaseKeyName = "智力监测"

var ErrIQShowcaseKeyNotAllowed = infraerrors.Forbidden("IQ_SHOWCASE_KEY_NOT_ALLOWED",
	"you may not create a key in this group; grant yourself access or choose another administrator's key")

// Reasons a key cannot be used, as shown to administrators.
var iqShowcaseKeyProblemText = map[string]string{
	"missing":        "it has been deleted",
	"wrong_group":    "it no longer belongs to the group",
	"inactive":       "it is not active",
	"expired":        "it has expired",
	"quota":          "its quota is used up",
	"not_admin":      "it does not belong to an administrator",
	"owner_inactive": "its owner is not active",
}

// IQShowcaseKeyProblem returns why the key (nil = deleted) cannot probe the
// group, or "" when it can.
func IQShowcaseKeyProblem(key *IQShowcaseRunKey, groupID int64, now time.Time) string {
	switch {
	case key == nil:
		return "missing"
	case key.UserRole != RoleAdmin:
		return "not_admin"
	case key.UserStatus != StatusActive:
		return "owner_inactive"
	case key.GroupID == nil || *key.GroupID != groupID:
		return "wrong_group"
	case key.Status != StatusAPIKeyActive:
		return "inactive"
	case key.ExpiresAt != nil && !key.ExpiresAt.After(now):
		return "expired"
	case key.Quota > 0 && key.QuotaUsed >= key.Quota:
		return "quota"
	}
	return ""
}

// monitorKey finds or creates the administrator's monitor key of a group.
func (s *IQShowcaseService) monitorKey(ctx context.Context, adminID, groupID int64) (int64, error) {
	if s.apiKeys == nil {
		return 0, errors.New("API key service is not available")
	}
	id, err := s.repo.WithMonitorKey(ctx, adminID, groupID, iqShowcaseKeyName, func(ctx context.Context) (int64, error) {
		key, err := s.apiKeys.Create(ctx, adminID, CreateAPIKeyRequest{Name: iqShowcaseKeyName, GroupID: &groupID})
		if err != nil {
			return 0, err
		}
		return key.ID, nil
	})
	if errors.Is(err, ErrGroupNotAllowed) {
		return 0, ErrIQShowcaseKeyNotAllowed
	}
	return id, err
}

// RebindKey gives an item the administrator's monitor key of its group.
func (s *IQShowcaseService) RebindKey(ctx context.Context, adminID, id int64) (*IQShowcaseItem, error) {
	item, err := s.repo.GetItem(ctx, id)
	if err != nil {
		return nil, err
	}
	keyID, err := s.monitorKey(ctx, adminID, item.GroupID)
	if err != nil {
		return nil, err
	}
	return s.repo.UpdateItem(ctx, id, func(cur *IQShowcaseItem) (*IQShowcaseItem, bool, error) {
		if cur.GroupID != item.GroupID {
			return nil, false, infraerrors.Conflict("IQ_SHOWCASE_ITEM_CHANGED", "the item was moved to another group, try again")
		}
		cur.APIKeyID = &keyID
		return cur, cur.PromptRev != nil, nil
	})
}

// ActiveSubscriptionGroupIDs returns the groups the user has an active
// subscription for. GetUserGroupVisibility mixes them with plain grants.
func (s *APIKeyService) ActiveSubscriptionGroupIDs(ctx context.Context, userID int64) (map[int64]struct{}, error) {
	subs, err := s.userSubRepo.ListActiveByUserID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list active subscriptions: %w", err)
	}
	out := make(map[int64]struct{}, len(subs))
	for _, sub := range subs {
		out[sub.GroupID] = struct{}{}
	}
	return out, nil
}
