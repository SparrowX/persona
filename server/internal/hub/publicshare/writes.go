package publicshare

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/reviewshares/reviewsections"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	MaxCommentLen          = 4000
	reviewMaxNameLen       = 40
	reviewMaxQuoteLen      = 1000
	reviewMaxQuoteAffixLen = 256
)

var (
	sectionKeyPattern = lazyre.New(`^[A-Za-z0-9._:-]{1,128}$`)
	clientIDPattern   = lazyre.New(`^[A-Za-z0-9_-]{16,64}$`)
)

func ValidSectionKey(key string) bool { return sectionKeyPattern.MatchString(key) }

func ValidateDisplayName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("display name cannot contain control characters")
		}
	}
	n := utf8.RuneCountInString(trimmed)
	if n < 1 || n > reviewMaxNameLen {
		return "", errors.New("display name must be 1..40 characters")
	}
	return trimmed, nil
}

func decodePublicJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) bool {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		Error(w, http.StatusBadRequest, "invalid_request", "JSON content-type required")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		Error(w, http.StatusBadRequest, "invalid_request", "Invalid request JSON")
		return false
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		Error(w, http.StatusBadRequest, "invalid_request", "Invalid request JSON")
		return false
	}
	return true
}

func (access *Access) unlock(w http.ResponseWriter, r *http.Request, store Store, gateway Gateway, snap *db.ReviewSnapshot, reviewer *db.ReviewReviewerIdentity, ipHash string, now time.Time) {
	var req struct {
		Passcode string `json:"passcode"`
	}
	if !decodePublicJSON(w, r, &req, 4<<10) {
		return
	}
	if !snap.HasPasscode {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"unlocked": true})
		return
	}
	// Strict brute-force limit per (ip_hash, snapshot_id) and per ip_hash.
	if !access.unlockLimit.allow("unlock:"+ipHash+":"+snap.ID, 1.0/30.0, 5, now) ||
		!access.unlockLimit.allow("unlock-ip:"+ipHash, 1.0/10.0, 15, now) {
		w.Header().Set("Retry-After", "30")
		Error(w, http.StatusTooManyRequests, "rate_limited", "Too many unlock attempts; please wait before retrying")
		return
	}
	if !gateway.CheckPasscode(snap.PasscodeHash, req.Passcode) {
		Error(w, http.StatusForbidden, "invalid_passcode", "Incorrect passcode")
		return
	}
	if err := store.RecordReviewUnlock(r.Context(), snap.ID, reviewer.ID, snap.PasscodeVersion, ""); err != nil {
		Error(w, http.StatusServiceUnavailable, "unavailable", "Failed to save unlock state")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"unlocked": true})
}

func profile(w http.ResponseWriter, r *http.Request, store Store, snap *db.ReviewSnapshot, reviewer *db.ReviewReviewerIdentity, inv *db.ReviewSnapshotInvite) {
	var req struct {
		DisplayName string `json:"display_name"`
	}
	if !decodePublicJSON(w, r, &req, 4<<10) {
		return
	}
	name, err := ValidateDisplayName(req.DisplayName)
	if err != nil {
		Error(w, http.StatusBadRequest, "invalid_display_name", err.Error())
		return
	}
	updated, err := store.UpdateReviewReviewerName(r.Context(), snap.ID, reviewer.ID, name)
	if err != nil {
		Error(w, http.StatusServiceUnavailable, "unavailable", "Failed to update display name")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"viewer": Viewer(updated.DisplayName, inv),
	})
}

// retryableCommentID is the ID of the comment a reviewer sends with clientID, the same on every try, so the comment's
// primary key keeps a retry from storing a second one, also while the first is still being saved.
func retryableCommentID(snapshotID, reviewerID, clientID string) string {
	sum := sha256.Sum256([]byte("review-comment\x00" + snapshotID + "\x00" + reviewerID + "\x00" + clientID))
	return hex.EncodeToString(sum[:16])
}

func sameOptional[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func writeComment(w http.ResponseWriter, status int, comment db.ReviewComment, authorName string, inv *db.ReviewSnapshotInvite) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"comment": comment,
		"viewer":  Viewer(authorName, inv),
	})
}

// answerRetry answers a client_id that already has a stored comment: that comment for the same contents, a refusal for
// others.
func answerRetry(w http.ResponseWriter, stored, sent db.ReviewComment, authorName string, inv *db.ReviewSnapshotInvite) {
	if stored.SectionKey != sent.SectionKey || stored.Body != sent.Body || stored.QuoteText != sent.QuoteText ||
		!sameOptional(stored.ParentID, sent.ParentID) || !sameOptional(stored.QuoteStart, sent.QuoteStart) || !sameOptional(stored.QuoteEnd, sent.QuoteEnd) {
		Error(w, http.StatusConflict, "client_id_reused", "client_id was already used for another comment")
		return
	}
	writeComment(w, http.StatusOK, stored, authorName, inv)
}

// lockedComment answers a comment sent to a locked review: refused, unless its client_id has a comment saved before the
// lock.
func lockedComment(w http.ResponseWriter, r *http.Request, store Store, snap *db.ReviewSnapshot, reviewer *db.ReviewReviewerIdentity, inv *db.ReviewSnapshotInvite, clientID string, sent db.ReviewComment) {
	if clientID != "" {
		comments, err := store.ReviewComments(r.Context(), snap.ID, reviewer.ID)
		if err != nil {
			Error(w, http.StatusServiceUnavailable, "unavailable", "Failed to load review comments")
			return
		}
		id := retryableCommentID(snap.ID, reviewer.ID, clientID)
		for _, comment := range comments {
			if comment.ID == id {
				answerRetry(w, comment, sent, reviewer.DisplayName, inv)
				return
			}
		}
	}
	Error(w, http.StatusLocked, "locked", "Comments are locked for this review")
}

func (access *Access) comment(w http.ResponseWriter, r *http.Request, store Store, gateway Gateway, snap *db.ReviewSnapshot, reviewer *db.ReviewReviewerIdentity, inv *db.ReviewSnapshotInvite, ipHash string, now time.Time) {
	var req struct {
		// ClientID names this comment across retries; pages loaded before it existed send none.
		ClientID    string  `json:"client_id"`
		SectionKey  string  `json:"section_key"`
		ParentID    *string `json:"parent_id"`
		Body        string  `json:"body"`
		DisplayName string  `json:"display_name"`
		QuoteText   string  `json:"quote_text"`
		QuotePrefix string  `json:"quote_prefix"`
		QuoteSuffix string  `json:"quote_suffix"`
		QuoteStart  *int    `json:"quote_start"`
		QuoteEnd    *int    `json:"quote_end"`
	}
	if !decodePublicJSON(w, r, &req, 16<<10) {
		return
	}
	if req.ClientID != "" && !clientIDPattern.MatchString(req.ClientID) {
		Error(w, http.StatusBadRequest, "invalid_request", "Invalid client_id")
		return
	}
	sectionKey := strings.TrimSpace(req.SectionKey)
	body := strings.TrimSpace(req.Body)
	quoteText := strings.TrimSpace(req.QuoteText)
	var parentID *string
	if req.ParentID != nil && strings.TrimSpace(*req.ParentID) != "" {
		p := strings.TrimSpace(*req.ParentID)
		parentID = &p
	}
	if snap.Locked {
		lockedComment(w, r, store, snap, reviewer, inv, req.ClientID, db.ReviewComment{
			SectionKey: sectionKey,
			ParentID:   parentID,
			Body:       body,
			QuoteText:  quoteText,
			QuoteStart: req.QuoteStart,
			QuoteEnd:   req.QuoteEnd,
		})
		return
	}
	if !ValidSectionKey(sectionKey) {
		Error(w, http.StatusBadRequest, "invalid_section", "Invalid section anchor")
		return
	}
	if body == "" || utf8.RuneCountInString(body) > MaxCommentLen || !utf8.ValidString(body) {
		Error(w, http.StatusBadRequest, "invalid_comment", "Comment must be 1..4000 characters")
		return
	}
	if !utf8.ValidString(quoteText) || utf8.RuneCountInString(quoteText) > reviewMaxQuoteLen {
		Error(w, http.StatusBadRequest, "invalid_quote", "Quoted text must be valid UTF-8 up to 1000 characters")
		return
	}
	if !utf8.ValidString(req.QuotePrefix) || utf8.RuneCountInString(req.QuotePrefix) > reviewMaxQuoteAffixLen ||
		!utf8.ValidString(req.QuoteSuffix) || utf8.RuneCountInString(req.QuoteSuffix) > reviewMaxQuoteAffixLen {
		Error(w, http.StatusBadRequest, "invalid_quote", "Quote context must be valid UTF-8 up to 256 characters")
		return
	}
	var quoteStart, quoteEnd *int
	if req.QuoteStart != nil || req.QuoteEnd != nil {
		if req.QuoteStart == nil || req.QuoteEnd == nil || *req.QuoteStart < 0 || *req.QuoteEnd <= *req.QuoteStart || *req.QuoteEnd > math.MaxInt32 {
			Error(w, http.StatusBadRequest, "invalid_quote", "quote_start and quote_end must be non-negative 32-bit integers with quote_end > quote_start")
			return
		}
		qs, qe := *req.QuoteStart, *req.QuoteEnd
		quoteStart, quoteEnd = &qs, &qe
	}
	authorName := reviewer.DisplayName
	desiredName := req.DisplayName
	if strings.TrimSpace(desiredName) == "" && authorName == "" && inv != nil {
		desiredName = inv.ReviewerLabel
	}
	if strings.TrimSpace(desiredName) != "" {
		name, err := ValidateDisplayName(desiredName)
		if err != nil {
			Error(w, http.StatusBadRequest, "invalid_display_name", err.Error())
			return
		}
		if name != reviewer.DisplayName {
			updated, err := store.UpdateReviewReviewerName(r.Context(), snap.ID, reviewer.ID, name)
			if err != nil {
				Error(w, http.StatusServiceUnavailable, "unavailable", "Failed to save display name")
				return
			}
			reviewer = updated
		}
		authorName = reviewer.DisplayName
	}
	if authorName == "" {
		Error(w, http.StatusBadRequest, "display_name_required", "Please enter a display name before commenting")
		return
	}
	if !access.writeLimit.allow("comment-ip:"+ipHash, 1.0/3.0, 10, now) ||
		!access.writeLimit.allow("comment-rev:"+reviewer.ID+":"+snap.ID, 1.0/2.0, 8, now) {
		w.Header().Set("Retry-After", "5")
		Error(w, http.StatusTooManyRequests, "rate_limited", "Commenting too fast; please wait a moment")
		return
	}
	cid, err := NewID()
	if err != nil {
		Error(w, http.StatusInternalServerError, "internal", "Failed to allocate comment ID")
		return
	}
	if req.ClientID != "" {
		cid = retryableCommentID(snap.ID, reviewer.ID, req.ClientID)
	}
	var inviteID, inviteLabel string
	if inv != nil {
		inviteID = inv.ID
		inviteLabel = inv.ReviewerLabel
	}
	sectionLabel := reviewsections.Label(snap.Markdown, sectionKey, "", quoteText)
	sent := db.ReviewComment{
		ID:           cid,
		SnapshotID:   snap.ID,
		ReviewerID:   reviewer.ID,
		ParentID:     parentID,
		SectionKey:   sectionKey,
		SectionLabel: sectionLabel,
		AuthorName:   authorName,
		AuthorRole:   "reviewer",
		Visibility:   "public",
		QuoteText:    quoteText,
		QuotePrefix:  req.QuotePrefix,
		QuoteSuffix:  req.QuoteSuffix,
		QuoteStart:   quoteStart,
		QuoteEnd:     quoteEnd,
		InviteID:     inviteID,
		InviteLabel:  inviteLabel,
		Body:         body,
		IPHash:       ipHash,
	}
	created, err := store.CreateReviewComment(r.Context(), sent)
	if errors.Is(err, db.ErrReviewCommentParent) {
		Error(w, http.StatusBadRequest, "invalid_parent", "Parent comment not found")
		return
	}
	if errors.Is(err, db.ErrReviewCommentExists) {
		answerRetry(w, created, sent, authorName, inv)
		return
	}
	if err != nil {
		Error(w, http.StatusServiceUnavailable, "unavailable", "Failed to save comment")
		return
	}
	gateway.WakeDigest()
	writeComment(w, http.StatusCreated, created, authorName, inv)
}
