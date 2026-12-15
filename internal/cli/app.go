package cli

import (
	"context"
	"net/http"
	"time"

	"github.com/aims519/timetrack-notion/internal/output"
	"github.com/aims519/timetrack-notion/internal/store"
)

// app holds common properties needed by every tt command. Holds a pointer to the db connection pool so that Run can safely close it
type app struct {
	syncClock        syncClock
	db               *store.Store
	format           *output.Format
	notionBaseURL    string
	notionHTTPClient *http.Client
	noInput          bool
	dbFilePath       string
}

// syncClock is an interface that allows testing of sync functionality in the cli package. The
// realClock is used when the app actually runs
type syncClock interface {
	NowUTC() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}
