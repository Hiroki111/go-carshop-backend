package domain

import "time"

type ProcessedEvent struct {
	EventID     string    `gorm:"primaryKey"`
	OrderID     uint      `gorm:"not null"`
	ProcessedAt time.Time `gorm:"not null"`
	OccurredAt  time.Time `gorm:"not null"`
}
