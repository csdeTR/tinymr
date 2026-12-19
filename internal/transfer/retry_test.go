package transfer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/settings"
)

func TestRetryPolicyStandardAndSequential(t *testing.T) {
	env := setupTransfer(t)
	standard := env.q.retryPolicy(context.Background())
	if standard.fixed || standard.maxRetries != 2 {
		t.Fatalf("standard policy = %+v", standard)
	}
	env.q.cfg.LowMemory = true
	sequential := env.q.retryPolicy(context.Background())
	if !sequential.fixed || sequential.fixedDelay != 5*time.Second || sequential.maxRetries != 5 || sequential.maxTotal != 10*time.Minute {
		t.Fatalf("sequential policy = %+v", sequential)
	}
	env.q.cfg.LowMemory = false
	cfg, err := settings.Load(context.Background(), env.store.DB)
	if err != nil {
		t.Fatal(err)
	}
	cfg.LowMemory.SequentialImport = true
	if err := settings.Save(context.Background(), env.store.DB, cfg); err != nil {
		t.Fatal(err)
	}
	fromSetting := env.q.retryPolicy(context.Background())
	if !fromSetting.fixed || fromSetting.fixedDelay != 5*time.Second {
		t.Fatalf("setting policy = %+v", fromSetting)
	}
}

func TestFinishCountsRetriesOnlyWhenScheduling(t *testing.T) {
	env := setupTransfer(t)
	env.q.cfg.LowMemory = true
	env.q.cfg.BackoffBase = 10 * time.Millisecond
	track := env.addLocalTrack(t, "retry1")
	req := UploadRequest{TrackID: track.ID, TargetStorage: "remotea"}
	id, queued, err := env.q.EnqueueUploadWithID(context.Background(), req)
	if err != nil || !queued {
		t.Fatalf("enqueue id=%d queued=%v err=%v", id, queued, err)
	}
	transfer, err := env.q.claim(context.Background())
	if err != nil || transfer == nil {
		t.Fatalf("claim transfer=%v err=%v", transfer, err)
	}
	if transfer.Attempts != 0 {
		t.Fatalf("initial attempt count = %d", transfer.Attempts)
	}
	before := time.Now().UnixMilli()
	env.q.finish(context.Background(), *transfer, errors.New("temporary failure"))
	var state string
	var attempts int
	var next int64
	if err := env.store.DB.QueryRow(`SELECT state, attempts, next_attempt_at FROM original_transfers WHERE id = ?`, id).Scan(&state, &attempts, &next); err != nil {
		t.Fatal(err)
	}
	if state != "pending" || attempts != 1 {
		t.Fatalf("state=%s attempts=%d", state, attempts)
	}
	if next < before+4000 || next > before+6500 {
		t.Fatalf("next attempt = %d, before = %d", next, before)
	}
}
