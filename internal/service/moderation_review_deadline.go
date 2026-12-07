package service

import (
	"context"
	"log"
	"time"

	"github.com/NursultanKoshoev11/MobileChatServer/internal/domain"
)

const (
	// moderationReviewDeadline is how long held content waits for a moderator
	// before it is published anyway.
	//
	// Nothing used to publish it. An item the rules were unsure about stayed
	// pending until somebody opened the queue, and when nobody did it stayed
	// there: production held three items for 69 and 144 days, their authors
	// shown "sent for review" once and never told anything after.
	//
	// Publishing is the right way to fail here. Content the rules were sure
	// about is blocked outright and never reaches this queue; what lands here
	// is the uncertain remainder, and a civic app that quietly swallows a
	// resident's report is worse than one that publishes a doubtful one, which
	// a moderator can still hide afterwards.
	moderationReviewDeadline = 7 * 24 * time.Hour

	moderationReviewInterval = time.Hour

	// moderationAutoApproveBatch bounds one pass; the rest follow next hour.
	moderationAutoApproveBatch = 50
)

// AutoApproveStaleModerationItems publishes held content that has waited longer
// than moderationReviewDeadline, and tells each author. It returns how many it
// published.
func (s *Service) AutoApproveStaleModerationItems(ctx context.Context, now time.Time) (int, error) {
	items, err := s.repo.ListStalePendingContentModerationItems(ctx, now.Add(-moderationReviewDeadline), moderationAutoApproveBatch)
	if err != nil {
		return 0, err
	}
	published := 0
	for _, item := range items {
		if ctx.Err() != nil {
			return published, ctx.Err()
		}
		result, err := s.approveContentModerationItem(ctx, "", item.ID, "content_moderation_auto_approved", false)
		if err != nil {
			// One stuck item must not stop the rest: a body that no longer
			// passes validation, or a group deleted since, would otherwise
			// block the queue behind it forever.
			log.Printf("moderation review deadline: item_id=%s group_id=%s waited=%s could not be published: %v",
				item.ID, item.GroupID, now.Sub(item.CreatedAt).Round(time.Hour), err)
			continue
		}
		published++
		reviewed := result.Item
		s.Go("push.content_moderation_reviewed", func(ctx context.Context) {
			s.NotifyAuthorAboutContentModerationReview(ctx, reviewed)
		})
	}
	return published, nil
}

// RunModerationReviewDeadline publishes overdue held content at start-up and
// then hourly until ctx is cancelled.
func (s *Service) RunModerationReviewDeadline(ctx context.Context, logger *log.Logger) {
	run := func() {
		runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		published, err := s.AutoApproveStaleModerationItems(runCtx, time.Now().UTC())
		if err != nil {
			if ctx.Err() == nil && logger != nil {
				logger.Printf("moderation review deadline failed: %v", err)
			}
			return
		}
		if published > 0 && logger != nil {
			logger.Printf("moderation review deadline published=%d waited_over=%s", published, moderationReviewDeadline)
		}
	}
	run()
	ticker := time.NewTicker(moderationReviewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

// NotifyAuthorAboutContentModerationReview tells the author what became of
// content that was held for review. Without it they saw "sent for review" at
// submission and nothing ever again, whichever way it went.
func (s *Service) NotifyAuthorAboutContentModerationReview(ctx context.Context, item domain.ContentModerationItem) {
	authorID := item.AuthorID
	if authorID == "" {
		return
	}
	title := "Публикация одобрена"
	if item.Status == domain.ContentModerationStatusRejected {
		title = "Публикация отклонена"
	}
	body := pushBody(item.Title, item.Body)
	if body == "" {
		body = string(item.ContentType)
	}
	s.NotifyUsers(ctx, []string{authorID}, PushMessage{
		Title: title,
		Body:  body,
		Data: map[string]string{
			"type":     "content_moderation.reviewed",
			"group_id": item.GroupID,
			"item_id":  item.ID,
			"status":   string(item.Status),
		},
	})
}
