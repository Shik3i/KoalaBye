// Package api implements the JSON API under /api/v1. Requests authenticate
// exclusively with a personal API key ("Authorization: Bearer <key>") and
// never read cookies or CSRF tokens. A key acts as its owner with exactly the
// owner's web permissions, so every authorization decision mirrors the
// corresponding HTML handler.
package api

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/koalastuff/koalabye/internal/auth"
	"github.com/koalastuff/koalabye/internal/config"
	"github.com/koalastuff/koalabye/internal/db"
)

const (
	defaultResponsesLimit = 100
	maxResponsesLimit     = 200
)

var errInvalidCursor = errors.New("invalid cursor")

type Handler struct {
	cfg config.Config
	q   *db.Querier
}

func NewHandler(cfg config.Config, queries *db.Querier) *Handler {
	return &Handler{cfg: cfg, q: queries}
}

// NotFound renders JSON for unknown API paths instead of the HTML error page.
func (h *Handler) NotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, codeNotFound, messageNotFound)
}

// MethodNotAllowed keeps the fixed error envelope for unsupported methods.
func (h *Handler) MethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "Method not allowed.")
}

func (h *Handler) internalError(w http.ResponseWriter, err error) {
	slog.Error("api request failed", "error", err)
	writeError(w, http.StatusInternalServerError, codeInternal, messageInternal)
}

func currentUser(r *http.Request) db.User {
	user, _ := auth.UserFromContext(r.Context())
	return user
}

type meResponse struct {
	User          meUser    `json:"user"`
	InstanceRoles []string  `json:"instance_roles"`
	Organizations []orgItem `json:"organizations"`
	ServerTime    string    `json:"server_time"`
}

type meUser struct {
	PublicID    string `json:"public_id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
}

type orgItem struct {
	PublicID string `json:"public_id"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Role     string `json:"role"`
}

func orgItems(orgs []db.Organization) []orgItem {
	items := make([]orgItem, 0, len(orgs))
	for _, org := range orgs {
		items = append(items, orgItem{PublicID: org.PublicID, Slug: org.Slug, Name: org.Name, Role: org.Role})
	}
	return items
}

// Me returns the authenticated user, active instance roles (read fresh from
// the database), organization memberships, and the server time.
func (h *Handler) Me(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	roles, err := h.q.ListInstanceRolesForUser(r.Context(), user.ID)
	if err != nil {
		h.internalError(w, err)
		return
	}
	orgs, err := h.q.ListOrganizationsForUser(r.Context(), user.ID)
	if err != nil {
		h.internalError(w, err)
		return
	}
	if roles == nil {
		roles = []string{}
	}
	writeJSON(w, http.StatusOK, meResponse{
		User:          meUser{PublicID: user.PublicID, Username: user.Username, DisplayName: user.DisplayName},
		InstanceRoles: roles,
		Organizations: orgItems(orgs),
		ServerTime:    time.Now().UTC().Format(time.RFC3339),
	})
}

// Orgs lists the organizations the key owner is a member of.
func (h *Handler) Orgs(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	orgs, err := h.q.ListOrganizationsForUser(r.Context(), user.ID)
	if err != nil {
		h.internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"orgs": orgItems(orgs)})
}

type campaignItem struct {
	PublicID             string  `json:"public_id"`
	OrganizationPublicID string  `json:"organization_public_id"`
	Name                 string  `json:"name"`
	Slug                 string  `json:"slug"`
	Status               string  `json:"status"`
	Role                 string  `json:"role"`
	UnreadCount          int64   `json:"unread_count"`
	SubmissionCount      int64   `json:"submission_count"`
	LastSubmissionAt     *string `json:"last_submission_at"`
}

// Campaigns lists the campaigns the key owner can access, optionally filtered
// by organization public ID.
func (h *Handler) Campaigns(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	orgPublicID := strings.TrimSpace(r.URL.Query().Get("org"))
	campaigns, err := h.q.ListAPICampaignsForUser(r.Context(), user.ID, orgPublicID)
	if err != nil {
		h.internalError(w, err)
		return
	}
	items := make([]campaignItem, 0, len(campaigns))
	for _, summary := range campaigns {
		items = append(items, campaignItem{
			PublicID:             summary.Campaign.PublicID,
			OrganizationPublicID: summary.Campaign.OrganizationPublicID,
			Name:                 summary.Campaign.Name,
			Slug:                 summary.Campaign.Slug,
			Status:               summary.Campaign.Status,
			Role:                 summary.EffectiveRole,
			UnreadCount:          summary.UnreadCount,
			SubmissionCount:      summary.SubmissionCount,
			LastSubmissionAt:     nullableString(summary.LastSubmissionAt),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"campaigns": items})
}

// loadResponseCampaign resolves {campaignPublicID} and applies the same
// authorization as responseCampaign in internal/campaigns/forms.go: actual
// organization membership plus an owner, editor, or analyst campaign role.
// Unknown campaigns and non-members both receive 404; a member with a role
// without response access receives 403. Instance Owner status alone grants
// nothing here.
func (h *Handler) loadResponseCampaign(w http.ResponseWriter, r *http.Request, user db.User) (db.Campaign, bool) {
	ctx := r.Context()
	campaign, err := h.q.GetCampaignByPublicIDAnyOrg(ctx, chi.URLParam(r, "campaignPublicID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, codeNotFound, "Campaign not found.")
			return db.Campaign{}, false
		}
		h.internalError(w, err)
		return db.Campaign{}, false
	}
	if _, err := h.q.OrganizationRole(ctx, user.ID, campaign.OrganizationID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, codeNotFound, "Campaign not found.")
			return db.Campaign{}, false
		}
		h.internalError(w, err)
		return db.Campaign{}, false
	}
	role, err := h.q.CampaignRole(ctx, campaign.ID, user.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, codeNotFound, "Campaign not found.")
			return db.Campaign{}, false
		}
		h.internalError(w, err)
		return db.Campaign{}, false
	}
	if role != "owner" && role != "editor" && role != "analyst" {
		writeError(w, http.StatusForbidden, codeForbidden, messageForbidden)
		return db.Campaign{}, false
	}
	return campaign, true
}

type responsesResponse struct {
	Items      []responseItem `json:"items"`
	NextCursor *string        `json:"next_cursor"`
	HasMore    bool           `json:"has_more"`
}

type responseItem struct {
	PublicID            string             `json:"public_id"`
	SubmittedAt         string             `json:"submitted_at"`
	TriageStatus        string             `json:"triage_status"`
	Starred             bool               `json:"starred"`
	HasText             bool               `json:"has_text"`
	Tags                []string           `json:"tags"`
	Assignee            *string            `json:"assignee"`
	HasInstallTokenHash bool               `json:"has_install_token_hash"`
	Answers             []answerItem       `json:"answers"`
	Context             *map[string]string `json:"context,omitempty"`
}

type answerItem struct {
	FieldPublicID string `json:"field_public_id"`
	Label         string `json:"label"`
	Type          string `json:"type"`
	Value         any    `json:"value"`
}

// Responses returns a campaign's responses as a cursor-based delta feed,
// privacy-bounded like the JSON export. Internal IDs, readers, notes, IP
// addresses, user agents, and install-token values or hashes are never exposed.
func (h *Handler) Responses(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	campaign, ok := h.loadResponseCampaign(w, r, user)
	if !ok {
		return
	}
	query := r.URL.Query()
	var afterTime string
	var afterID int64
	if raw := query.Get("since"); raw != "" {
		decodedTime, decodedID, err := decodeCursor(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, codeInvalidRequest, "Invalid since cursor.")
			return
		}
		afterTime, afterID = decodedTime, decodedID
	}
	limit, err := parseLimit(query.Get("limit"))
	if err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "Invalid limit.")
		return
	}
	settings, err := h.q.GetCampaignSettings(r.Context(), campaign.ID)
	if err != nil {
		h.internalError(w, err)
		return
	}
	submissions, err := h.q.ListAPISubmissionPage(r.Context(), campaign.ID, afterTime, afterID, limit+1)
	if err != nil {
		h.internalError(w, err)
		return
	}
	hasMore := len(submissions) > limit
	if hasMore {
		submissions = submissions[:limit]
	}
	items := make([]responseItem, 0, len(submissions))
	for _, submission := range submissions {
		item := responseItem{
			PublicID:            submission.PublicID,
			SubmittedAt:         submission.SubmittedAt,
			TriageStatus:        submission.TriageStatus,
			Starred:             submission.Starred,
			HasText:             submission.HasText,
			Tags:                append([]string{}, submission.Tags...),
			HasInstallTokenHash: submission.HasInstallTokenHash,
			Answers:             make([]answerItem, 0, len(submission.Answers)),
		}
		if submission.AssigneeName != "" {
			name := submission.AssigneeName
			item.Assignee = &name
		}
		if settings.CollectURLContext {
			context := map[string]string{}
			for key, value := range submission.URLContext {
				context[key] = value
			}
			item.Context = &context
		}
		for _, answer := range submission.Answers {
			var value any
			if json.Unmarshal([]byte(answer.ValueJSON), &value) != nil {
				value = nil
			}
			item.Answers = append(item.Answers, answerItem{
				FieldPublicID: answer.FieldPublicID,
				Label:         answer.FieldLabelSnapshot,
				Type:          answer.FieldType,
				Value:         value,
			})
		}
		items = append(items, item)
	}
	response := responsesResponse{Items: items, HasMore: hasMore}
	if hasMore {
		last := submissions[len(submissions)-1]
		cursor := encodeCursor(last.SubmittedAt, last.ID)
		response.NextCursor = &cursor
	}
	writeJSON(w, http.StatusOK, response)
}

func encodeCursor(submittedAt string, id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%s|%d", submittedAt, id)))
}

func decodeCursor(cursor string) (string, int64, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", 0, errInvalidCursor
	}
	value := string(decoded)
	separator := strings.LastIndex(value, "|")
	if separator <= 0 || separator == len(value)-1 {
		return "", 0, errInvalidCursor
	}
	timestampText := value[:separator]
	timestamp, err := time.Parse(time.RFC3339Nano, timestampText)
	if err != nil {
		return "", 0, errInvalidCursor
	}
	id, err := strconv.ParseInt(value[separator+1:], 10, 64)
	if err != nil || id <= 0 {
		return "", 0, errInvalidCursor
	}
	// Normalize to UTC with a fixed nanosecond width so cursors with offsets
	// or trimmed fractions compare identically to stored timestamps.
	return timestamp.UTC().Format("2006-01-02T15:04:05.000000000Z"), id, nil
}

func parseLimit(value string) (int, error) {
	if value == "" {
		return defaultResponsesLimit, nil
	}
	limit, err := strconv.Atoi(value)
	if err != nil {
		return 0, errors.New("invalid limit")
	}
	if limit < 1 {
		limit = 1
	}
	if limit > maxResponsesLimit {
		limit = maxResponsesLimit
	}
	return limit, nil
}

type statsResponse struct {
	Range    string        `json:"range"`
	Overview statsOverview `json:"overview"`
	Trend    []statsTrend  `json:"trend"`
	Fields   []statsField  `json:"fields"`
}

type statsOverview struct {
	RawVisits               int64   `json:"raw_visits"`
	UniqueVisits            int64   `json:"unique_visits"`
	CurrentMonthVisits      int64   `json:"current_month_visits"`
	LatestVisitAt           *string `json:"latest_visit_at"`
	Submissions             int64   `json:"submissions"`
	CurrentMonthSubmissions int64   `json:"current_month_submissions"`
	LatestSubmissionAt      *string `json:"latest_submission_at"`
}

type statsTrend struct {
	Day          string `json:"day"`
	RawVisits    int64  `json:"raw_visits"`
	UniqueVisits int64  `json:"unique_visits"`
	Submissions  int64  `json:"submissions"`
}

type statsField struct {
	PublicID        string       `json:"public_id"`
	FieldType       string       `json:"field_type"`
	Label           string       `json:"label"`
	Archived        bool         `json:"archived"`
	Answered        int64        `json:"answered"`
	Skipped         int64        `json:"skipped"`
	TotalSelections int64        `json:"total_selections"`
	Average         float64      `json:"average"`
	Values          []statsValue `json:"values"`
}

type statsValue struct {
	Value      string  `json:"value"`
	Label      string  `json:"label"`
	Count      int64   `json:"count"`
	Percentage float64 `json:"percentage"`
}

// Stats exposes the existing campaign analytics for a preset range. It reuses
// CampaignAnalytics and adds no new metrics.
func (h *Handler) Stats(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	campaign, ok := h.loadResponseCampaign(w, r, user)
	if !ok {
		return
	}
	now := time.Now().UTC()
	rangeKey, start := apiAnalyticsRange(r.URL.Query().Get("range"), now)
	analytics, err := h.q.CampaignAnalytics(r.Context(), campaign.ID, start, now)
	if err != nil {
		h.internalError(w, err)
		return
	}
	response := statsResponse{
		Range: rangeKey,
		Overview: statsOverview{
			RawVisits:               analytics.Overview.RawVisits,
			UniqueVisits:            analytics.Overview.UniqueVisits,
			CurrentMonthVisits:      analytics.Overview.CurrentMonthVisits,
			LatestVisitAt:           nullableString(analytics.Overview.LatestVisitAt),
			Submissions:             analytics.Overview.Submissions,
			CurrentMonthSubmissions: analytics.Overview.CurrentMonthSubmissions,
			LatestSubmissionAt:      nullableString(analytics.Overview.LatestSubmissionAt),
		},
		Trend:  make([]statsTrend, 0, len(analytics.Trend)),
		Fields: make([]statsField, 0, len(analytics.Fields)),
	}
	for _, point := range analytics.Trend {
		response.Trend = append(response.Trend, statsTrend{
			Day: point.Day, RawVisits: point.RawVisits, UniqueVisits: point.UniqueVisits, Submissions: point.Submissions,
		})
	}
	for _, field := range analytics.Fields {
		item := statsField{
			PublicID: field.PublicID, FieldType: field.FieldType, Label: field.Label, Archived: field.Archived,
			Answered: field.Answered, Skipped: field.Skipped, TotalSelections: field.TotalSelections,
			Average: field.Average, Values: make([]statsValue, 0, len(field.Values)),
		}
		for _, value := range field.Values {
			item.Values = append(item.Values, statsValue{Value: value.Value, Label: value.Label, Count: value.Count, Percentage: value.Percentage})
		}
		response.Fields = append(response.Fields, item)
	}
	writeJSON(w, http.StatusOK, response)
}

// apiAnalyticsRange mirrors analyticsRange in internal/campaigns/analytics.go
// but uses the documented API range values 7d, 30d, 90d, and all. Unknown or
// missing values fall back to the 30-day default like the HTML page.
func apiAnalyticsRange(value string, now time.Time) (string, *time.Time) {
	days := 30
	key := "30d"
	switch value {
	case "7d":
		days, key = 7, "7d"
	case "30d":
		days, key = 30, "30d"
	case "90d":
		days, key = 90, "90d"
	case "all":
		return "all", nil
	}
	start := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(days - 1))
	return key, &start
}

func nullableString(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	text := value.String
	return &text
}
