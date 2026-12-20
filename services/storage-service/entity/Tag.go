package entity

import (
	"strings"
	"time"

	"github.com/google/uuid"
)

// Tag is a tag of the global vocabulary (table tag).
type Tag struct {
	Id   uuid.UUID `gorm:"type:uuid;primaryKey"`
	Name string
	// Description tells the decision model what the tag means.
	Description string
	// Threshold overrides the global tagging threshold; nil uses it.
	Threshold *float64
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (Tag) TableName() string { return "tag" }

// NormalizeTagName is the stored form of a tag name: trimmed, lowercase.
func NormalizeTagName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}
