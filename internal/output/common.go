package output

import (
	"fmt"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
)

const localTimeFormat = "15:04"
const localDateTimeFormat = "2006-01-02 15:04"

func formatEntryLabel(e Entry) string {
	var label string
	if e.Description != nil {
		label = *e.Description
	} else {
		label = "(no description)"
	}

	return label
}

// formatEntryShortID returns the first 7 characters of
// the provided entry's ID
func formatEntryShortID(e Entry) string {
	return formatShortID(e.ID)
}

// formatShortID returns the first 7 characters of
// the provided ID
func formatShortID(id string) string {
	var shortID string
	if len(id) >= 7 {
		shortID = id[:7]
	} else {
		shortID = id
	}

	return shortID
}

func formatEntryEndTime(e Entry, loc *time.Location) (string, error) {
	if e.End == nil {
		return "", &clierr.Error{Code: clierr.Internal, Message: "end time not set"}
	}
	endTimeFormatted := e.End.t.In(loc).Format(localTimeFormat)
	return endTimeFormatted, nil
}

func formatPlural(n int, singular, plural string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, singular)
	}

	return fmt.Sprintf("%d %s", n, plural)
}

func formatMinutes(totalMinutes int) string {
	hours, minutes := totalMinutes/60, totalMinutes%60

	if hours == 0 {
		return fmt.Sprintf("%dm", minutes)
	}

	return fmt.Sprintf("%dh %dm", hours, minutes)
}

func formatMilliseconds(d time.Duration) string {
	if d.Seconds() < 1 {
		return d.Round(time.Millisecond).String()
	}

	return d.Round(100 * time.Millisecond).String()
}

// formatTaskLabel returns the task name plus shortID if present, otherwise just the task name
func formatTaskLabel(t TaskRef) string {
	var taskLabel string
	if t.ShortID != "" {
		taskLabel = fmt.Sprintf("\"%s\" [task %s]", t.Name, t.ShortID)
	} else {
		taskLabel = fmt.Sprintf("\"%s\"", t.Name)
	}

	return taskLabel
}
