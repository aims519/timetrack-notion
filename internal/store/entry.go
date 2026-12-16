package store

import "time"

type Entry struct {
	ID            string
	Description   *string
	StartUTC      time.Time
	EndUTC        *time.Time
	TaskPageID    *string
	TaskName      *string
	EntryPageID   *string
	SyncState     string
	SyncError     *string
	SyncErrorCode *string
	UpdatedAt     time.Time
	DeletedAt     *time.Time
}
