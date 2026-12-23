package transfer

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/csdeTR/tinymr/internal/remote"
)

func (q *Queue) WaitAttempt(ctx context.Context, transferID int64) (AttemptResult, error) {
	var sizeBytes int64
	if err := q.cfg.Store.DB.QueryRowContext(ctx,
		`SELECT size_bytes FROM original_transfers WHERE id = ?`, transferID).Scan(&sizeBytes); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return AttemptResult{}, err
	}
	deadline := time.Now().Add(6 * remote.AttemptBudget(sizeBytes))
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
		wait := time.Until(deadline)
		if wait <= 0 {
			result.Outcome = AttemptPermanent
			result.LastError = "远端传输等待超时"
			return result, nil
		}
		if wait > 250*time.Millisecond {
			wait = 250 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(wait):
		}
	}
}
