package service

import (
	"context"
	"strings"

	"github.com/NursultanKoshoev11/MobileChatServer/internal/storage"
)

func (s *Service) recordAuditedMutation(ctx context.Context, actorUserID, eventType, resourceType, resourceID string, mutate func(*storage.Repository) error) error {
	return s.repo.WithAuditEvent(ctx, storage.AuditEvent{
		ID:           "EVT-" + strings.ToUpper(randomHex(12)),
		ActorUserID:  actorUserID,
		EventType:    eventType,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		MetadataJSON: "{}",
	}, mutate)
}

// recordSystemAuditedMutation is recordAuditedMutation for a change the server
// makes on its own, with no person behind it. The audit row keeps no actor, so
// the trail does not imply somebody decided.
func (s *Service) recordSystemAuditedMutation(ctx context.Context, eventType, resourceType, resourceID string, mutate func(*storage.Repository) error) error {
	return s.repo.WithAuditEvent(ctx, storage.AuditEvent{
		ID:           "EVT-" + strings.ToUpper(randomHex(12)),
		EventType:    eventType,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		MetadataJSON: "{}",
		SystemActor:  true,
	}, mutate)
}
