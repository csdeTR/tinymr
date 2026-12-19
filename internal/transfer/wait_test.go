package transfer

import (
	"context"
	"errors"
	"testing"
	"time"
)

func insertWaitTransfer(t *testing.T, env *transferEnv, trackID, state string) int64 {
	t.Helper()
	now := time.Now().UnixMilli()
	res, err := env.store.DB.Exec(`INSERT INTO original_transfers
		(track_id, kind, target_storage, target_key, state, attempts, last_error, next_attempt_at, created_at, updated_at)
		VALUES (?, 'upload', 'remotea', ?, ?, 2, 'boom', ?, ?, ?)`,
		trackID, "originals/"+trackID+"/original.mp3", state, now+int64(time.Hour/time.Millisecond), now, now)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestWaitAttemptTerminalStates(t *testing.T) {
	env := setupTransfer(t)
	for _, tc := range []struct {
		state string
		want  AttemptOutcome
	}{
		{"done", AttemptSucceeded},
		{"failed", AttemptPermanent},
	} {
		id := insertWaitTransfer(t, env, "wait-"+tc.state, tc.state)
		result, err := env.q.WaitAttempt(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if result.Outcome != tc.want || result.Retries != 2 || result.LastError != "boom" {
			t.Fatalf("%s result = %+v", tc.state, result)
		}
	}
}

func TestWaitAttemptMissing(t *testing.T) {
	env := setupTransfer(t)
	result, err := env.q.WaitAttempt(context.Background(), 99999)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != AttemptMissing {
		t.Fatalf("outcome = %v", result.Outcome)
	}
}

func TestWaitAttemptPausedWhenQueueStopped(t *testing.T) {
	env := setupTransfer(t)
	id := insertWaitTransfer(t, env, "wait-paused", "pending")
	result, err := env.q.WaitAttempt(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != AttemptPaused {
		t.Fatalf("outcome = %v", result.Outcome)
	}
}

func TestWaitAttemptCancelled(t *testing.T) {
	env := setupTransfer(t)
	id := insertWaitTransfer(t, env, "wait-cancel", "pending")
	env.start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := env.q.WaitAttempt(ctx, id)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}
