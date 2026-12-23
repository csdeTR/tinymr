package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestUploadSessionLifecycle(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UnixMilli()
	session := UploadSession{
		ID:             "session-1",
		Fingerprint:    "a.mp3:10485760:1",
		FileName:       "a.mp3",
		SizeBytes:      10 << 20,
		ChunkSize:      4 << 20,
		TotalChunks:    3,
		ReceivedBitmap: make([]byte, 1),
		State:          "open",
		CreatedAt:      now,
		UpdatedAt:      now,
		ExpiresAt:      now + 30*time.Minute.Milliseconds(),
	}
	if err := st.CreateUploadSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	if got, err := st.UploadSessionByFingerprint(ctx, session.Fingerprint); err != nil || got.ID != session.ID {
		t.Fatalf("fingerprint lookup: %+v %v", got, err)
	}
	updated, changed, err := st.UpdateUploadSessionChunk(ctx, session.ID, 0, now, now+1000)
	if err != nil || !changed || updated.ReceivedChunks != 1 || updated.ReceivedBytes != 4<<20 {
		t.Fatalf("first chunk: %+v changed=%v err=%v", updated, changed, err)
	}
	if _, changed, err := st.UpdateUploadSessionChunk(ctx, session.ID, 0, now, now+1000); err != nil || changed {
		t.Fatalf("duplicate chunk changed=%v err=%v", changed, err)
	}
	updated, changed, err = st.UpdateUploadSessionChunk(ctx, session.ID, 2, now, now+1000)
	if err != nil || !changed || updated.ReceivedChunks != 2 || updated.ReceivedBytes != 6<<20 {
		t.Fatalf("last chunk: %+v changed=%v err=%v", updated, changed, err)
	}
	usage, count, err := st.UploadSessionUsage(ctx)
	if err != nil || usage != 10<<20 || count != 1 {
		t.Fatalf("usage=%d count=%d err=%v", usage, count, err)
	}
	if err := st.MarkUploadSessionCompleting(ctx, session.ID, "final.mp3", now); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishUploadSession(ctx, session.ID, "final.mp3", now); err != nil {
		t.Fatal(err)
	}
	done, err := st.UploadSession(ctx, session.ID)
	if err != nil || done.State != "done" || done.FinalName != "final.mp3" {
		t.Fatalf("done session: %+v err=%v", done, err)
	}
	if usage, count, err := st.UploadSessionUsage(ctx); err != nil || usage != 0 || count != 0 {
		t.Fatalf("usage after done=%d count=%d err=%v", usage, count, err)
	}
	if err := st.DeleteUploadSession(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UploadSession(ctx, session.ID); !IsUploadSessionMissing(err) {
		t.Fatalf("deleted session error = %v", err)
	}
}

func TestUploadSessionFingerprintUniqueWhileActive(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UnixMilli()
	makeSession := func(id, state string) UploadSession {
		return UploadSession{
			ID: id, Fingerprint: "same:10:1", FileName: "same.mp3", SizeBytes: 1 << 20,
			ChunkSize: 4 << 20, TotalChunks: 1, ReceivedBitmap: make([]byte, 1),
			State: state, CreatedAt: now, UpdatedAt: now, ExpiresAt: now + 60000,
		}
	}
	if err := st.CreateUploadSession(ctx, makeSession("first", "open")); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUploadSession(ctx, makeSession("duplicate", "open")); err == nil {
		t.Fatal("duplicate active fingerprint accepted")
	}
	if err := st.MarkUploadSessionCompleting(ctx, "first", "final.mp3", now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUploadSession(ctx, makeSession("completing-duplicate", "open")); err == nil {
		t.Fatal("duplicate completing fingerprint accepted")
	}
	if err := st.FinishUploadSession(ctx, "first", "final.mp3", now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUploadSession(ctx, makeSession("after-done", "open")); err != nil {
		t.Fatalf("fingerprint after done rejected: %v", err)
	}
}

func TestUploadSessionBitmap(t *testing.T) {
	bitmap := make([]byte, 2)
	BitmapSet(bitmap, 0)
	BitmapSet(bitmap, 9)
	BitmapSet(bitmap, 9)
	if !BitmapHas(bitmap, 0) || !BitmapHas(bitmap, 9) {
		t.Fatal("expected bits set")
	}
	if BitmapHas(bitmap, 1) || BitmapHas(bitmap, 20) {
		t.Fatal("unexpected bit set")
	}
}
