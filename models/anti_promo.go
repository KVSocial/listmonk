package models

import (
	null "gopkg.in/volatiletech/null.v6"
)

// Anti-promo generation statuses.
const (
	AntiPromoStatusPending = "pending"
	AntiPromoStatusRunning = "running"
	AntiPromoStatusReady   = "ready"
	AntiPromoStatusFailed  = "failed"
)

// AntiPromo is the generated Gmail anti-promo text of a campaign.
type AntiPromo struct {
	CampaignID  int       `db:"campaign_id" json:"campaign_id"`
	Status      string    `db:"status" json:"status"`
	HTML        string    `db:"html" json:"html"`
	SourceHash  string    `db:"source_hash" json:"source_hash"`
	Stats       JSON      `db:"stats" json:"stats"`
	Error       string    `db:"error" json:"error"`
	Progress    JSON      `db:"progress" json:"progress"`
	StartedAt   null.Time `db:"started_at" json:"started_at"`
	GeneratedAt null.Time `db:"generated_at" json:"generated_at"`
	CreatedAt   null.Time `db:"created_at" json:"created_at"`
	UpdatedAt   null.Time `db:"updated_at" json:"updated_at"`
}

// AntiPromoVariantStats are the results of one half of an anti-promo A/B test.
type AntiPromoVariantStats struct {
	WithText   bool  `db:"with_text" json:"with_text"`
	Delivered  int64 `db:"delivered" json:"delivered"`
	Opens      int64 `db:"opens" json:"opens"`
	Clicks     int64 `db:"clicks" json:"clicks"`
	Bounces    int64 `db:"bounces" json:"bounces"`
	Complaints int64 `db:"complaints" json:"complaints"`
}

// AntiPromoVariant reports whether a subscriber gets the anti-promo text in
// an A/B test. The split is deterministic, so it is the same on every send
// and retry, and it flips between campaigns. It must match the SQL in the
// get-anti-promo-ab-stats query: (subscriber_id + campaign_id) % 2 = 0.
func AntiPromoVariant(campID, subID int) bool {
	return (subID+campID)%2 == 0
}
