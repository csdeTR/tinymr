package transfer

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (q *Queue) WaitAttempt(ctx context.Context, transferID int64) (AttemptResult, error) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		var state string
		var retries int
		var lastError string
		var nextAttemptAt int64
		err := q.cfg.Store.DB.QueryRowContext(ctx,
			`SELECT state, attempts, last_error, next_attempt_at FROM original_transfers WHERE id = ?`,
			transferID).Scan(&state, &retries, &lastError, &nextAttemptAt)
		result := AttemptResult{
			TransferID:    transferID,
			Retries:       retries,
			LastError:     lastError,
			NextAttemptAt: nextAttemptAt,
		}
		if errors.Is(err, sql.ErrNoRows) {
			result.Outcome = AttemptMissing
			return result, nil
		}
		if err != nil {
			return result, err
		}
		switch state {
		case string(StateDone):
			result.Outcome = AttemptSucceeded
			return result, nil
		case string(StateFailed):
			result.Outcome = AttemptPermanent
			return result, nil
		case string(StatePending):
			if !q.Running() {
				result.Outcome = AttemptPaused
				return result, nil
			}
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-ticker.C:
		}
	}
}
