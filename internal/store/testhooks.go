package store

import (
	"context"
	"time"
)

// SetJobUpdatedAt lets tests in other packages simulate replay age without waiting.
func (s *SQLite) SetJobUpdatedAt(ctx context.Context, jobID int64, t time.Time) error {
	// Match SQLite's UTC CURRENT_TIMESTAMP format. A local offset breaks
	// the lexical comparison against datetime('now', ...) in PendingJobs.
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET updated_at=? WHERE id=?`,
		t.UTC().Format("2006-01-02 15:04:05"), jobID)
	return err
}
