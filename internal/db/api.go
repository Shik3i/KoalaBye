package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// APICampaignSummary is a campaign visible to a user through the JSON API
// together with the effective role and response counters.
type APICampaignSummary struct {
	Campaign         Campaign
	EffectiveRole    string
	SubmissionCount  int64
	UnreadCount      int64
	LastSubmissionAt sql.NullString
}

// ListAPICampaignsForUser mirrors the campaign visibility rules of the web UI:
// organization owners and admins see every campaign of their organization,
// other members only campaigns with an explicit campaign_members entry.
func (q *Querier) ListAPICampaignsForUser(ctx context.Context, userID int64, orgPublicID string) ([]APICampaignSummary, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT c.id,c.public_id,c.organization_id,o.public_id,o.name,o.slug,c.slug,c.name,c.description,c.status,c.public_link_enabled,c.created_by_user_id,u.username,c.created_at,c.updated_at,c.archived_at,c.disabled_at,
			CASE WHEN om.role IN ('owner','admin') THEN 'owner' ELSE cm.role END,
			(SELECT COUNT(*) FROM campaign_members owners WHERE owners.campaign_id=c.id AND owners.role='owner'),
			(SELECT COUNT(*) FROM campaign_submissions s WHERE s.campaign_id=c.id),
			(SELECT COUNT(*) FROM campaign_submissions s WHERE s.campaign_id=c.id AND NOT EXISTS (SELECT 1 FROM campaign_submission_reads r WHERE r.submission_id=s.id AND r.user_id=?)),
			(SELECT MAX(s.submitted_at) FROM campaign_submissions s WHERE s.campaign_id=c.id)
		FROM campaigns c
		JOIN organizations o ON o.id=c.organization_id
		JOIN users u ON u.id=c.created_by_user_id
		JOIN organization_members om ON om.organization_id=c.organization_id AND om.user_id=?
		LEFT JOIN campaign_members cm ON cm.campaign_id=c.id AND cm.user_id=?
		WHERE o.disabled_at IS NULL
			AND (?='' OR o.public_id=?)
			AND (om.role IN ('owner','admin') OR cm.user_id IS NOT NULL)
		ORDER BY c.updated_at DESC, c.id DESC`, userID, userID, userID, orgPublicID, orgPublicID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APICampaignSummary
	for rows.Next() {
		var summary APICampaignSummary
		c := &summary.Campaign
		if err := rows.Scan(&c.ID, &c.PublicID, &c.OrganizationID, &c.OrganizationPublicID, &c.OrganizationName, &c.OrganizationSlug, &c.Slug, &c.Name, &c.Description, &c.Status, &c.PublicLinkEnabled, &c.CreatedByUserID, &c.CreatorUsername, &c.CreatedAt, &c.UpdatedAt, &c.ArchivedAt, &c.DisabledAt, &c.ExplicitRole, &c.ExplicitOwnerCount, &summary.SubmissionCount, &summary.UnreadCount, &summary.LastSubmissionAt); err != nil {
			return nil, err
		}
		summary.EffectiveRole = c.ExplicitRole.String
		out = append(out, summary)
	}
	return out, rows.Err()
}

// apiSubmissionSortKey renders a fixed-width chronological sort key for a
// stored RFC3339 timestamp. Go's RFC3339Nano trims trailing fractional zeros,
// so plain text comparison is not chronological within the same second
// ("...00.5Z" sorts after "...00.55Z" and before "...00Z" is wrong too). The
// key pads or truncates the fraction to exactly nine digits.
func apiSubmissionSortKey(column string) string {
	fraction := "CASE WHEN instr(" + column + ",'.')>0 THEN replace(substr(" + column + ",instr(" + column + ",'.')+1,9),'Z','') ELSE '' END"
	return "(substr(" + column + ",1,19) || '.' || substr(substr(" + fraction + ",1,9) || '000000000',1,9))"
}

// ListAPISubmissionPage returns submissions ordered by (submitted_at, id) for
// cursor-based delta sync. afterTime/afterID are exclusive; an empty afterTime
// starts from the first row. Answers (raw JSON values), tags, assignee and
// URL context are attached, but never readers, notes, or internal IDs.
func (q *Querier) ListAPISubmissionPage(ctx context.Context, campaignID int64, afterTime string, afterID int64, limit int) ([]Submission, error) {
	keyColumn := apiSubmissionSortKey("s.submitted_at")
	cursorKey := ""
	if afterTime != "" {
		parsed, err := time.Parse(time.RFC3339Nano, afterTime)
		if err != nil {
			return nil, fmt.Errorf("invalid after time: %w", err)
		}
		// Same fixed-width layout as apiSubmissionSortKey (without the Z).
		cursorKey = parsed.UTC().Format("2006-01-02T15:04:05.000000000")
	}
	rows, err := q.db.QueryContext(ctx, `SELECT s.id,s.public_id,s.campaign_id,v.public_id,s.install_token_hash IS NOT NULL,s.submitted_at,s.triage_status,v.context_json,s.has_text,s.starred,
			COALESCE((SELECT CASE WHEN u.display_name <> '' THEN u.display_name ELSE u.username END FROM users u WHERE u.id=s.assignee_user_id),'')
		FROM campaign_submissions s
		LEFT JOIN campaign_visits v ON v.id=s.visit_id
		WHERE s.campaign_id=?
			AND (?='' OR `+keyColumn+` > ? OR (`+keyColumn+` = ? AND s.id > ?))
		ORDER BY `+keyColumn+` ASC, s.id ASC
		LIMIT ?`, campaignID, afterTime, cursorKey, cursorKey, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var submissions []Submission
	var ids []any
	for rows.Next() {
		var s Submission
		var contextJSON sql.NullString
		if err := rows.Scan(&s.ID, &s.PublicID, &s.CampaignID, &s.VisitPublicID, &s.HasInstallTokenHash, &s.SubmittedAt, &s.TriageStatus, &contextJSON, &s.HasText, &s.Starred, &s.AssigneeName); err != nil {
			return nil, err
		}
		if contextJSON.Valid {
			_ = json.Unmarshal([]byte(contextJSON.String), &s.URLContext)
		}
		submissions = append(submissions, s)
		ids = append(ids, s.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return submissions, nil
	}
	index := make(map[int64]int, len(submissions))
	for i := range submissions {
		index[submissions[i].ID] = i
	}
	answerRows, err := q.db.QueryContext(ctx, `SELECT submission_id,field_id,field_public_id,field_type,field_label_snapshot,value_json
		FROM campaign_submission_answers WHERE submission_id IN (`+placeholders(len(ids))+`) ORDER BY id`, ids...)
	if err != nil {
		return nil, err
	}
	defer answerRows.Close()
	for answerRows.Next() {
		var submissionID int64
		var fieldID sql.NullInt64
		var answer SubmissionAnswer
		if err := answerRows.Scan(&submissionID, &fieldID, &answer.FieldPublicID, &answer.FieldType, &answer.FieldLabelSnapshot, &answer.ValueJSON); err != nil {
			return nil, err
		}
		answer.FieldID = fieldID.Int64
		position := index[submissionID]
		submissions[position].Answers = append(submissions[position].Answers, answer)
	}
	if err := answerRows.Err(); err != nil {
		return nil, err
	}
	if err := q.loadSubmissionTags(ctx, submissions); err != nil {
		return nil, err
	}
	return submissions, nil
}
