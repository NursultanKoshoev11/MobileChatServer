package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/NursultanKoshoev11/MobileChatServer/internal/domain"
	"github.com/NursultanKoshoev11/MobileChatServer/internal/storage"
)

const (
	maxPublicRequestTitleLen   = 120
	maxPublicRequestTextLen    = 4000
	maxPublicRequestPayloadLen = 18 * 1024 * 1024
	maxPublicRequestPhotos     = 3
	maxPublicRequestPhotoBytes = 900 * 1024
	maxPublicRequestVideos     = 1
	maxPublicRequestVideoBytes = 12 * 1024 * 1024
	maxPublicCommentLen        = 1500
)

type CreatePublicRequestInput struct {
	RequestType     domain.PublicRequestType            `json:"request_type"`
	InteractionMode domain.PublicRequestInteractionMode `json:"interaction_mode"`
	Title           string                              `json:"title"`
	Body            string                              `json:"body"`
}

type CreatePublicRequestCommentInput struct {
	Body string `json:"body"`
}

type UpdatePublicRequestStatusInput struct {
	Status domain.PublicRequestStatus `json:"status"`
}

type publicRequestBodyMeta struct {
	Text           string
	ModerationText string
	PhotoCount     int
	VideoCount     int
	// FileIDs are the uploaded group files this body uses, so creating the
	// post can mark them referenced and the retention job knows to keep them.
	FileIDs []string
}

// publicRequestPayload is the structured request body. Older clients also send
// a "moderation_text" field; it is deliberately not decoded because moderation
// must always run on the server-extracted text, never on client-chosen input.
type publicRequestPayload struct {
	Version int                         `json:"version"`
	Text    string                      `json:"text"`
	Photos  []publicRequestPayloadPhoto `json:"photos"`
	Videos  []publicRequestPayloadVideo `json:"videos"`
}

type publicRequestPayloadPhoto struct {
	Name      string `json:"name"`
	SizeBytes int    `json:"size_bytes"`
	Base64    string `json:"base64"`
	FileID    string `json:"file_id"`
	URL       string `json:"url"`
}

type publicRequestPayloadVideo struct {
	Name      string `json:"name"`
	SizeBytes int    `json:"size_bytes"`
	Base64    string `json:"base64"`
	FileID    string `json:"file_id"`
	URL       string `json:"url"`
	MimeType  string `json:"mime_type"`
}

func (s *Service) CreatePublicRequest(ctx context.Context, authorID, groupID string, input CreatePublicRequestInput) (domain.PublicRequest, error) {
	return s.createPublicRequest(ctx, authorID, groupID, input, true)
}

func (s *Service) createPublicRequest(ctx context.Context, authorID, groupID string, input CreatePublicRequestInput, runModeration bool) (domain.PublicRequest, error) {
	groupID = strings.TrimSpace(groupID)
	title := strings.TrimSpace(input.Title)
	// Inline photos are stored as sent, so location and device metadata are
	// removed before anything is validated, moderated or persisted.
	body := stripInlinePublicRequestPhotoMetadata(strings.TrimSpace(input.Body))
	if groupID == "" {
		return domain.PublicRequest{}, NewValidationError("group_id is required")
	}
	if !validPublicRequestType(input.RequestType) {
		return domain.PublicRequest{}, NewValidationError("request_type is invalid")
	}
	if _, err := s.repo.GetMemberRole(ctx, groupID, authorID); err != nil {
		return domain.PublicRequest{}, err
	}
	mode := input.InteractionMode
	if mode == "" {
		mode = domain.InteractionModeDiscussion
	}
	if !validInteractionMode(mode) {
		return domain.PublicRequest{}, NewValidationError("interaction_mode is invalid")
	}
	if len(title) < 3 || len(title) > maxPublicRequestTitleLen {
		return domain.PublicRequest{}, NewValidationError(fmt.Sprintf("title must be between 3 and %d characters", maxPublicRequestTitleLen))
	}
	bodyMeta, err := validatePublicRequestBody(body, groupID)
	if err != nil {
		return domain.PublicRequest{}, err
	}
	// Claim the uploaded files this body uses before moderation runs, not when
	// the post is written: moderation may hold the post for review for a day
	// or more, and the retention job must not reclaim its media in the
	// meantime. Marking is scoped to the group and ignores ids already
	// claimed, so the approval path marking them again is harmless.
	if err := s.repo.MarkUploadsReferenced(ctx, groupID, bodyMeta.FileIDs); err != nil {
		return domain.PublicRequest{}, err
	}
	var moderationNotice *ContentModerationReviewNotice
	if runModeration {
		notice, err := s.moderateContent(ctx, domain.ContentModerationItem{
			GroupID:         groupID,
			ContentType:     domain.ContentTypePublicRequest,
			AuthorID:        authorID,
			Title:           title,
			Body:            body,
			RequestType:     input.RequestType,
			InteractionMode: mode,
		})
		if err != nil {
			return domain.PublicRequest{}, err
		}
		moderationNotice = notice
	}
	requestInput := domain.PublicRequest{
		ID:              "REQ-" + strings.ToUpper(randomHex(12)),
		GroupID:         groupID,
		AuthorID:        authorID,
		RequestType:     input.RequestType,
		InteractionMode: mode,
		Title:           title,
		Body:            body,
	}
	var request domain.PublicRequest
	_, err = s.persistModeratedPublicationWithAudit(ctx, moderationNotice, func(repo *storage.Repository) (string, error) {
		var createErr error
		request, createErr = repo.CreatePublicRequest(ctx, requestInput)
		return request.ID, createErr
	}, storage.AuditEvent{
		ID:           "EVT-" + strings.ToUpper(randomHex(12)),
		ActorUserID:  authorID,
		EventType:    "public_request_created",
		ResourceType: "group",
		ResourceID:   groupID,
		MetadataJSON: "{}",
	})
	if err != nil {
		return domain.PublicRequest{}, err
	}
	notificationBody := bodyMeta.NotificationBody()
	s.Go("push.public_request_created", func(ctx context.Context) {
		s.notifyGroupAboutNewPublicRequest(ctx, authorID, groupID, request.ID, request.Title, notificationBody)
	})
	return request, nil
}

func (s *Service) MarkPublicRequestsRead(ctx context.Context, userID, groupID string) error {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return NewValidationError("group_id is required")
	}
	return s.repo.MarkPublicRequestsRead(ctx, groupID, userID)
}

func (s *Service) ListPublicRequests(ctx context.Context, viewerID, groupID string, limit int, before time.Time, beforeID string, mineOnly bool) ([]domain.PublicRequest, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return nil, NewValidationError("group_id is required")
	}
	return s.repo.ListPublicRequests(ctx, groupID, viewerID, limit, before, beforeID, mineOnly)
}

func (s *Service) VotePublicRequest(ctx context.Context, userID, requestID, voteType string) (domain.PublicRequestVoteUpdate, error) {
	requestID = strings.TrimSpace(requestID)
	voteType = strings.TrimSpace(voteType)
	if requestID == "" {
		return domain.PublicRequestVoteUpdate{}, NewValidationError("request_id is required")
	}
	if voteType != "support" && voteType != "oppose" {
		return domain.PublicRequestVoteUpdate{}, NewValidationError("vote_type must be support or oppose")
	}
	var update domain.PublicRequestVoteUpdate
	err := s.recordAuditedMutation(ctx, userID, "public_request_voted", "public_request", requestID, func(repo *storage.Repository) error {
		var voteErr error
		update, voteErr = repo.VotePublicRequest(ctx, requestID, userID, voteType)
		return voteErr
	})
	if err != nil {
		return domain.PublicRequestVoteUpdate{}, err
	}
	return update, nil
}

func (s *Service) ClearPublicRequestVote(ctx context.Context, userID, requestID string) (domain.PublicRequestVoteUpdate, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return domain.PublicRequestVoteUpdate{}, NewValidationError("request_id is required")
	}
	var update domain.PublicRequestVoteUpdate
	err := s.recordAuditedMutation(ctx, userID, "public_request_vote_cleared", "public_request", requestID, func(repo *storage.Repository) error {
		var clearErr error
		update, clearErr = repo.ClearPublicRequestVote(ctx, requestID, userID)
		return clearErr
	})
	if err != nil {
		return domain.PublicRequestVoteUpdate{}, err
	}
	return update, nil
}

func (s *Service) CreatePublicRequestComment(ctx context.Context, authorID, requestID string, input CreatePublicRequestCommentInput) (domain.PublicRequestComment, error) {
	return s.createPublicRequestComment(ctx, authorID, requestID, input, true)
}

func (s *Service) createPublicRequestComment(ctx context.Context, authorID, requestID string, input CreatePublicRequestCommentInput, runModeration bool) (domain.PublicRequestComment, error) {
	requestID = strings.TrimSpace(requestID)
	body := strings.TrimSpace(input.Body)
	if requestID == "" {
		return domain.PublicRequestComment{}, NewValidationError("request_id is required")
	}
	if len(body) < 1 || len(body) > maxPublicCommentLen {
		return domain.PublicRequestComment{}, NewValidationError(fmt.Sprintf("comment must be between 1 and %d characters", maxPublicCommentLen))
	}
	if err := s.ensureCanCommentPublicRequest(ctx, authorID, requestID); err != nil {
		return domain.PublicRequestComment{}, err
	}
	var moderationNotice *ContentModerationReviewNotice
	if runModeration {
		requestContext, err := s.GetPublicRequestRealtimeContext(ctx, requestID)
		if err != nil {
			return domain.PublicRequestComment{}, err
		}
		notice, err := s.moderateContent(ctx, domain.ContentModerationItem{
			GroupID:     requestContext.GroupID,
			ContentType: domain.ContentTypePublicRequestComment,
			AuthorID:    authorID,
			TargetID:    requestID,
			Body:        body,
		})
		if err != nil {
			return domain.PublicRequestComment{}, err
		}
		moderationNotice = notice
	}
	commentInput := domain.PublicRequestComment{
		ID:        "COM-" + strings.ToUpper(randomHex(12)),
		RequestID: requestID,
		AuthorID:  authorID,
		Body:      body,
	}
	var comment domain.PublicRequestComment
	_, err := s.persistModeratedPublicationWithAudit(ctx, moderationNotice, func(repo *storage.Repository) (string, error) {
		var createErr error
		comment, createErr = repo.CreatePublicRequestComment(ctx, commentInput)
		return comment.ID, createErr
	}, storage.AuditEvent{
		ID:           "EVT-" + strings.ToUpper(randomHex(12)),
		ActorUserID:  authorID,
		EventType:    "public_request_commented",
		ResourceType: "public_request",
		ResourceID:   requestID,
		MetadataJSON: "{}",
	})
	if err != nil {
		return domain.PublicRequestComment{}, err
	}
	return comment, nil
}

func (s *Service) ListPublicRequestComments(ctx context.Context, viewerID, requestID string) ([]domain.PublicRequestComment, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return nil, NewValidationError("request_id is required")
	}
	return s.repo.ListPublicRequestComments(ctx, requestID, viewerID)
}

func (s *Service) DeletePublicRequestComment(ctx context.Context, moderatorID, commentID string) (string, error) {
	commentID = strings.TrimSpace(commentID)
	if commentID == "" {
		return "", NewValidationError("comment_id is required")
	}
	var requestID string
	err := s.recordAuditedMutation(ctx, moderatorID, "public_request_comment_deleted", "comment", commentID, func(repo *storage.Repository) error {
		var deleteErr error
		requestID, deleteErr = repo.DeletePublicRequestComment(ctx, commentID, moderatorID)
		return deleteErr
	})
	if err != nil {
		return "", err
	}
	return requestID, nil
}

func (s *Service) HidePublicRequest(ctx context.Context, moderatorID, requestID string) error {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return NewValidationError("request_id is required")
	}
	return s.recordAuditedMutation(ctx, moderatorID, "public_request_hidden", "public_request", requestID, func(repo *storage.Repository) error {
		return repo.HidePublicRequest(ctx, requestID, moderatorID)
	})
}

func (s *Service) UpdatePublicRequestStatus(ctx context.Context, adminID, requestID string, status domain.PublicRequestStatus) error {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return NewValidationError("request_id is required")
	}
	if !validPublicRequestStatus(status) {
		return NewValidationError("status is invalid")
	}
	return s.recordAuditedMutation(ctx, adminID, "public_request_status_updated", "public_request", requestID, func(repo *storage.Repository) error {
		return repo.UpdatePublicRequestStatus(ctx, requestID, adminID, status)
	})
}

func validatePublicRequestBody(body, groupID string) (publicRequestBodyMeta, error) {
	if len(body) > maxPublicRequestPayloadLen {
		return publicRequestBodyMeta{}, NewValidationError(fmt.Sprintf("body must be less than %d bytes", maxPublicRequestPayloadLen))
	}
	meta, isPayload, err := parsePublicRequestBodyPayload(body, groupID)
	if err != nil {
		return publicRequestBodyMeta{}, err
	}
	if isPayload {
		if strings.TrimSpace(meta.Text) == "" && meta.PhotoCount == 0 && meta.VideoCount == 0 {
			return publicRequestBodyMeta{}, NewValidationError("body text, photo or video is required")
		}
		if meta.PhotoCount == 0 && meta.VideoCount == 0 && (len(meta.Text) < 5 || len(meta.Text) > maxPublicRequestTextLen) {
			return publicRequestBodyMeta{}, NewValidationError(fmt.Sprintf("body text must be between 5 and %d characters", maxPublicRequestTextLen))
		}
		if len(meta.Text) > maxPublicRequestTextLen {
			return publicRequestBodyMeta{}, NewValidationError(fmt.Sprintf("body text must be less than %d characters", maxPublicRequestTextLen))
		}
		return meta, nil
	}
	if len(body) < 5 || len(body) > maxPublicRequestTextLen {
		return publicRequestBodyMeta{}, NewValidationError(fmt.Sprintf("body must be between 5 and %d characters", maxPublicRequestTextLen))
	}
	return publicRequestBodyMeta{Text: body, ModerationText: body}, nil
}

func parsePublicRequestBodyPayload(body, groupID string) (publicRequestBodyMeta, bool, error) {
	raw := strings.TrimSpace(body)
	if raw == "" || !strings.HasPrefix(raw, "{") {
		return publicRequestBodyMeta{}, false, nil
	}
	var payload publicRequestPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return publicRequestBodyMeta{}, false, nil
	}
	text := strings.TrimSpace(payload.Text)
	if len(payload.Photos) > maxPublicRequestPhotos {
		return publicRequestBodyMeta{}, true, NewValidationError(fmt.Sprintf("only %d photos are allowed", maxPublicRequestPhotos))
	}
	if len(payload.Videos) > maxPublicRequestVideos {
		return publicRequestBodyMeta{}, true, NewValidationError(fmt.Sprintf("only %d video is allowed", maxPublicRequestVideos))
	}
	for _, photo := range payload.Photos {
		if err := validatePublicRequestPhotoPayload(photo, groupID); err != nil {
			return publicRequestBodyMeta{}, true, err
		}
	}
	for _, video := range payload.Videos {
		if err := validatePublicRequestVideoPayload(video, groupID); err != nil {
			return publicRequestBodyMeta{}, true, err
		}
	}
	moderationText := buildPublicRequestMediaModerationText(text, len(payload.Photos), len(payload.Videos))
	return publicRequestBodyMeta{
		Text:           text,
		ModerationText: moderationText,
		PhotoCount:     len(payload.Photos),
		VideoCount:     len(payload.Videos),
		FileIDs:        publicRequestPayloadFileIDs(payload),
	}, true, nil
}

// publicRequestPayloadFileIDs collects the uploaded-file ids a body refers to,
// from file_id or from the tail of the url, whichever the client sent. It runs
// after validation, so every id it returns has already been checked. Media
// sent inline as base64 has no id and contributes nothing.
func publicRequestPayloadFileIDs(payload publicRequestPayload) []string {
	// No capacity hint: a body carries at most maxPublicRequestPhotos +
	// maxPublicRequestVideos ids, and summing two lengths here reads as an
	// unbounded size computation to anything that cannot see those caps.
	var ids []string
	add := func(fileID, rawURL string) {
		if id := publicRequestFileIDFrom(fileID, rawURL); id != "" {
			ids = append(ids, id)
		}
	}
	for _, photo := range payload.Photos {
		add(photo.FileID, photo.URL)
	}
	for _, video := range payload.Videos {
		add(video.FileID, video.URL)
	}
	return ids
}

// publicRequestFileIDFrom returns the file id named by fileID, or the last
// segment of rawURL when only the url was sent.
func publicRequestFileIDFrom(fileID, rawURL string) string {
	if id := strings.TrimSpace(fileID); id != "" {
		return id
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	id := trimmed[strings.LastIndex(trimmed, "/")+1:]
	if !validPublicRequestFileID(id) {
		return ""
	}
	return id
}

func validatePublicRequestPhotoPayload(photo publicRequestPayloadPhoto, groupID string) error {
	if photo.SizeBytes > 0 && photo.SizeBytes > maxPublicRequestPhotoBytes {
		return NewValidationError(fmt.Sprintf("photo must be less than %d bytes", maxPublicRequestPhotoBytes))
	}

	fileID := strings.TrimSpace(photo.FileID)
	url := strings.TrimSpace(photo.URL)
	if fileID != "" || url != "" {
		if fileID != "" && !validPublicRequestFileID(fileID) {
			return NewValidationError("photo file_id is invalid")
		}
		if url != "" && !validPublicRequestFileURL(url, groupID) {
			return NewValidationError("photo url is invalid")
		}
		if fileID != "" && url != "" && !strings.HasSuffix(url, "/"+fileID) {
			return NewValidationError("photo file_id and url do not match")
		}
		return nil
	}

	data := strings.TrimSpace(photo.Base64)
	if data == "" {
		return NewValidationError("photo data is required")
	}
	if comma := strings.LastIndex(data, ","); comma >= 0 {
		data = data[comma+1:]
	}
	if len(data) > ((maxPublicRequestPhotoBytes+2)/3)*4+8 {
		return NewValidationError(fmt.Sprintf("photo must be less than %d bytes", maxPublicRequestPhotoBytes))
	}
	decoded, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return NewValidationError("photo data is invalid")
	}
	if len(decoded) == 0 {
		return NewValidationError("photo data is required")
	}
	if len(decoded) > maxPublicRequestPhotoBytes {
		return NewValidationError(fmt.Sprintf("photo must be less than %d bytes", maxPublicRequestPhotoBytes))
	}
	return nil
}

func validPublicRequestFileID(fileID string) bool {
	if len(fileID) < 8 || len(fileID) > 80 || !strings.HasPrefix(fileID, "PF-") {
		return false
	}
	for _, char := range fileID {
		if !((char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '-') {
			return false
		}
	}
	return true
}

func validPublicRequestFileURL(value, groupID string) bool {
	if value == "" || groupID == "" || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.ContainsAny(value, "%?#\\") {
		return false
	}
	parsed, err := url.ParseRequestURI(value)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.User != nil || parsed.Opaque != "" {
		return false
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != value {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(value, "/"), "/")
	if len(parts) != 4 || parts[0] != "api" || parts[1] != "public-files" || parts[2] != groupID {
		return false
	}
	return validPublicRequestFileID(parts[3])
}

func validatePublicRequestVideoPayload(video publicRequestPayloadVideo, groupID string) error {
	if video.SizeBytes > maxPublicRequestVideoBytes {
		return NewValidationError(fmt.Sprintf("video must be less than %d bytes", maxPublicRequestVideoBytes))
	}
	fileID := strings.TrimSpace(video.FileID)
	url := strings.TrimSpace(video.URL)
	if fileID != "" || url != "" {
		if fileID != "" && !validPublicRequestFileID(fileID) {
			return NewValidationError("video file_id is invalid")
		}
		if url != "" && !validPublicRequestFileURL(url, groupID) {
			return NewValidationError("video url is invalid")
		}
		if fileID != "" && url != "" && !strings.HasSuffix(url, "/"+fileID) {
			return NewValidationError("video file_id and url do not match")
		}
		return nil
	}
	data := strings.TrimSpace(video.Base64)
	if data == "" {
		return NewValidationError("video data is required")
	}
	if comma := strings.LastIndex(data, ","); comma >= 0 {
		data = data[comma+1:]
	}
	if len(data) > ((maxPublicRequestVideoBytes+2)/3)*4+8 {
		return NewValidationError(fmt.Sprintf("video must be less than %d bytes", maxPublicRequestVideoBytes))
	}
	decoded, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return NewValidationError("video data is invalid")
	}
	if len(decoded) == 0 {
		return NewValidationError("video data is required")
	}
	if len(decoded) > maxPublicRequestVideoBytes {
		return NewValidationError(fmt.Sprintf("video must be less than %d bytes", maxPublicRequestVideoBytes))
	}
	return nil
}

func buildPublicRequestMediaModerationText(text string, photoCount, videoCount int) string {
	return strings.TrimSpace(text)
}

func moderationBodyForInput(item domain.ContentModerationItem) string {
	if item.ContentType != domain.ContentTypePublicRequest {
		return item.Body
	}
	meta, isPayload, err := parsePublicRequestBodyPayload(item.Body, item.GroupID)
	if err != nil || !isPayload {
		return item.Body
	}
	if strings.TrimSpace(meta.ModerationText) != "" {
		return meta.ModerationText
	}
	return buildPublicRequestMediaModerationText(meta.Text, meta.PhotoCount, meta.VideoCount)
}

func (m publicRequestBodyMeta) NotificationBody() string {
	if strings.TrimSpace(m.Text) != "" {
		return m.Text
	}
	if m.PhotoCount > 0 && m.VideoCount > 0 {
		return "[photo/video]"
	}
	if m.PhotoCount > 0 {
		return "[photo]"
	}
	if m.VideoCount > 0 {
		return "[video]"
	}
	return ""
}

func validPublicRequestType(value domain.PublicRequestType) bool {
	switch value {
	case domain.PublicRequestAnnouncement, domain.PublicRequestSuggestion, domain.PublicRequestComplaint, domain.PublicRequestRequirement, domain.PublicRequestProblem, domain.PublicRequestIdea:
		return true
	default:
		return false
	}
}

func validInteractionMode(value domain.PublicRequestInteractionMode) bool {
	switch value {
	case domain.InteractionModeReadOnly, domain.InteractionModeVoteOnly, domain.InteractionModeDiscussion:
		return true
	default:
		return false
	}
}

func validPublicRequestStatus(value domain.PublicRequestStatus) bool {
	switch value {
	case domain.PublicRequestStatusNew, domain.PublicRequestStatusUnderReview, domain.PublicRequestStatusAccepted, domain.PublicRequestStatusRejected, domain.PublicRequestStatusResolved:
		return true
	default:
		return false
	}
}
