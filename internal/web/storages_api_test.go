package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
)

func addRemoteStorage(t *testing.T, srv *Server, cookie *http.Cookie, id string) {
	t.Helper()
	rec := postJSON(t, srv, "/api/admin/storages", settings.Storage{
		ID: id, Name: id, Type: "s3", Endpoint: "https://" + id + ".example.com",
		Bucket: "bucket", AccessKey: "key", SecretKey: "secret",
	}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("add storage %s status = %d body=%s", id, rec.Code, rec.Body.String())
	}
}

func TestStorageTestMessage(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: x", remote.ErrPathNotFound), "连接失败：WebDAV 路径不存在或无法创建目录，请检查 URL 指向的目录。"},
		{fmt.Errorf("%w: x", remote.ErrBucketNotFound), "连接失败：Bucket 不存在，请先在对象存储中创建。"},
		{fmt.Errorf("%w: x", remote.ErrUnauthorized), "连接失败：认证失败或无权访问该路径。"},
	}
	for _, c := range cases {
		if got := storageTestMessage(c.err); got != c.want {
			t.Fatalf("storageTestMessage(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

func TestStorageCRUDFlow(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	addRemoteStorage(t, srv, admin, "remote")

	rec := getJSON(t, srv, "/api/admin/storages", admin)
	var list struct {
		Storages []settings.Storage `json:"storages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Storages) != 2 || list.Storages[1].ID != "remote" || !list.Storages[1].SecretSet {
		t.Fatalf("storages = %+v", list.Storages)
	}
	if list.Storages[1].SecretKey != "" {
		t.Fatal("secret leaked")
	}

	req := jsonRequest("PATCH", "/api/admin/storages/remote", []byte(`{"clearSecret":true,"name":"Renamed"}`), admin)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("patch status = %d body=%s", res.Code, res.Body.String())
	}
	rec = getJSON(t, srv, "/api/admin/storages", admin)
	list.Storages = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Storages[1].Name != "Renamed" || list.Storages[1].SecretSet {
		t.Fatalf("storage after patch = %+v", list.Storages[1])
	}

	req = jsonRequest("DELETE", "/api/admin/storages/remote", nil, admin)
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("delete status = %d body=%s", res.Code, res.Body.String())
	}
}

func TestSettingsPatchRejectsStorages(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	req := jsonRequest("PATCH", "/api/admin/settings", []byte(`{"storages":[]}`), admin)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "storages_managed_separately" {
		t.Fatalf("code = %q", body.Error.Code)
	}
}

func TestStorageDeleteChecksPendingAndTransfers(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	addRemoteStorage(t, srv, admin, "remote")
	ctx := context.Background()

	if _, err := srv.store.DB.ExecContext(ctx, `INSERT INTO pending_remote_deletes
		(track_id, title, storage_id, object_key, last_error, created_at, updated_at)
		VALUES ('t1', 'T1', 'remote', 'originals/t1/original.mp3', '', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	req := jsonRequest("DELETE", "/api/admin/storages/remote", nil, admin)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusConflict {
		t.Fatalf("pending delete status = %d body=%s", res.Code, res.Body.String())
	}
	if _, err := srv.store.DB.ExecContext(ctx, `DELETE FROM pending_remote_deletes`); err != nil {
		t.Fatal(err)
	}

	if _, err := srv.store.DB.ExecContext(ctx, `INSERT INTO original_transfers
		(track_id, kind, target_storage, target_key, created_at, updated_at)
		VALUES ('t2', 'upload', 'remote', 'originals/t2/original.mp3', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	req = jsonRequest("DELETE", "/api/admin/storages/remote", nil, admin)
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusConflict {
		t.Fatalf("transfer delete status = %d body=%s", res.Code, res.Body.String())
	}
	if _, err := srv.store.DB.ExecContext(ctx, `DELETE FROM original_transfers`); err != nil {
		t.Fatal(err)
	}

	req = jsonRequest("DELETE", "/api/admin/storages/remote", nil, admin)
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("final delete status = %d body=%s", res.Code, res.Body.String())
	}
}

func TestStorageDeleteChecksUnfinishedTransfers(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	addRemoteStorage(t, srv, admin, "remote")
	ctx := context.Background()

	if _, err := srv.store.DB.ExecContext(ctx, `INSERT INTO original_transfers
		(track_id, kind, target_storage, target_key, state, created_at, updated_at)
		VALUES ('t3', 'upload', 'remote', 'originals/t3/original.mp3', 'failed', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	req := jsonRequest("DELETE", "/api/admin/storages/remote", nil, admin)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusConflict {
		t.Fatalf("failed transfer delete status = %d body=%s", res.Code, res.Body.String())
	}

	if _, err := srv.store.DB.ExecContext(ctx, `UPDATE original_transfers SET state = 'done' WHERE track_id = 't3'`); err != nil {
		t.Fatal(err)
	}
	req = jsonRequest("DELETE", "/api/admin/storages/remote", nil, admin)
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("done transfer delete status = %d body=%s", res.Code, res.Body.String())
	}
}

func TestMoveQueuesAllLocalTracks(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	addRemoteStorage(t, srv, admin, "remote")
	ctx := context.Background()
	dirID, err := srv.catalog.DefaultDirID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 205; i++ {
		id := fmt.Sprintf("track%03d", i)
		dir := filepath.Join(srv.cfg.DataDir, "originals", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "original.mp3")
		if err := os.WriteFile(path, []byte("0123456789"), 0o644); err != nil {
			t.Fatal(err)
		}
		track := catalog.Track{
			ID: id, DirID: dirID, Title: id, OriginalName: "song.mp3",
			OriginalPath: path, OriginalKept: true, OriginalStorage: "local", OriginalSizeBytes: 10,
			LibraryPath: "default/" + id, CreatedAt: int64(i + 1), UpdatedAt: 1,
		}
		if err := srv.catalog.CreateTrack(ctx, track); err != nil {
			t.Fatal(err)
		}
	}
	ids := make([]string, 0, 205)
	for i := 0; i < 205; i++ {
		ids = append(ids, fmt.Sprintf("track%03d", i))
	}
	rec := postJSON(t, srv, "/api/admin/originals/move", map[string]any{"trackIds": ids, "targetStorage": "remote"}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("move status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Queued int `json:"queued"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Queued != 205 {
		t.Fatalf("queued = %d, want 205", body.Queued)
	}
	var count int
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM original_transfers`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 205 {
		t.Fatalf("transfers = %d", count)
	}
}

func TestMoveReportsSkipReasons(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	addRemoteStorage(t, srv, admin, "remote")
	ctx := context.Background()
	dirID, err := srv.catalog.DefaultDirID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(srv.cfg.DataDir, "originals", "local1", "original.mp3")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	tracks := []catalog.Track{
		{ID: "local1", DirID: dirID, Title: "Local", OriginalName: "song.mp3", OriginalPath: path, OriginalKept: true, OriginalStorage: "local", OriginalSizeBytes: 10, LibraryPath: "default/local1", CreatedAt: 1, UpdatedAt: 1},
		{ID: "synced1", DirID: dirID, Title: "Synced", OriginalName: "song.mp3", OriginalPath: path, OriginalKept: true, OriginalStorage: "remote", OriginalKey: "originals/synced1/original.mp3", RemoteSynced: true, OriginalSizeBytes: 10, LibraryPath: "default/synced1", CreatedAt: 2, UpdatedAt: 2},
		{ID: "missing1", DirID: dirID, Title: "Missing", OriginalName: "song.mp3", OriginalKept: true, OriginalStorage: "remote", LibraryPath: "default/missing1", CreatedAt: 3, UpdatedAt: 3},
	}
	for _, track := range tracks {
		if err := srv.catalog.CreateTrack(ctx, track); err != nil {
			t.Fatal(err)
		}
	}
	rec := postJSON(t, srv, "/api/admin/originals/move", map[string]any{
		"trackIds": []string{"local1", "synced1", "missing1"}, "targetStorage": "local",
	}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("move status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Queued      int            `json:"queued"`
		Skipped     int            `json:"skipped"`
		SkipReasons map[string]int `json:"skipReasons"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Queued != 1 || body.Skipped != 2 {
		t.Fatalf("result = %+v", body)
	}
	if body.SkipReasons["already_on_target"] != 1 || body.SkipReasons["no_original"] != 1 {
		t.Fatalf("skip reasons = %+v", body.SkipReasons)
	}
}

func TestGlobalTransfersIncludesDone(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	if _, err := srv.store.DB.ExecContext(context.Background(), `INSERT INTO original_transfers
		(track_id, kind, target_storage, target_key, state, size_bytes, transferred_bytes, created_at, updated_at)
		VALUES ('done1', 'upload', 'a', 'originals/done1/original.mp3', 'done', 10, 10, 1, 2)`); err != nil {
		t.Fatal(err)
	}
	rec := getJSON(t, srv, "/api/admin/transfers", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Summary struct {
			Done int `json:"done"`
		} `json:"summary"`
		Items []struct {
			State string `json:"state"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Summary.Done != 1 || len(body.Items) != 1 || body.Items[0].State != "done" {
		t.Fatalf("body = %+v", body)
	}
}

func TestGlobalTransfersStatusAndActions(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	ctx := context.Background()
	if _, err := srv.store.DB.ExecContext(ctx, `INSERT INTO original_transfers
		(track_id, kind, source_storage, source_key, target_storage, target_key, state, last_error, created_at, updated_at)
		VALUES ('t1', 'migrate', 'a', 'originals/t1/original.mp3', 'b', 'originals/t1/original.mp3', 'failed', 'boom', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	rec := getJSON(t, srv, "/api/admin/transfers", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Summary struct {
			Failed int `json:"failed"`
		} `json:"summary"`
		Items []struct {
			SourceStorage string `json:"sourceStorage"`
			TargetStorage string `json:"targetStorage"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Summary.Failed != 1 || len(body.Items) != 1 || body.Items[0].SourceStorage != "a" || body.Items[0].TargetStorage != "b" {
		t.Fatalf("body = %+v", body)
	}

	rec = postJSON(t, srv, "/api/admin/transfers/retry", map[string]any{}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry status = %d body=%s", rec.Code, rec.Body.String())
	}
	var state string
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT state FROM original_transfers WHERE track_id = 't1'`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "pending" {
		t.Fatalf("state = %s", state)
	}
	if _, err := srv.store.DB.ExecContext(ctx, `UPDATE original_transfers SET state = 'failed' WHERE track_id = 't1'`); err != nil {
		t.Fatal(err)
	}
	rec = postJSON(t, srv, "/api/admin/transfers/clear-failed", map[string]any{}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear status = %d body=%s", rec.Code, rec.Body.String())
	}
	var count int
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM original_transfers`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("transfers = %d", count)
	}
}

func TestClearDoneTransfers(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	ctx := context.Background()
	if _, err := srv.store.DB.ExecContext(ctx, `INSERT INTO original_transfers
		(track_id, kind, target_storage, target_key, state, created_at, updated_at)
		VALUES ('done1', 'upload', 'a', 'originals/done1/original.mp3', 'done', 1, 1),
		       ('failed1', 'migrate', 'b', 'originals/failed1/original.mp3', 'failed', 2, 2)`); err != nil {
		t.Fatal(err)
	}
	rec := postJSON(t, srv, "/api/admin/transfers/clear-done", map[string]any{}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear done status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Removed int `json:"removed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Removed != 1 {
		t.Fatalf("removed = %d", body.Removed)
	}
	var count int
	var state string
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(state), '') FROM original_transfers`).Scan(&count, &state); err != nil {
		t.Fatal(err)
	}
	if count != 1 || state != "failed" {
		t.Fatalf("remaining count=%d state=%q", count, state)
	}
}

func TestMigrateQueuesRemoteTracks(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	addRemoteStorage(t, srv, admin, "source")
	addRemoteStorage(t, srv, admin, "target")
	ctx := context.Background()
	dirID, err := srv.catalog.DefaultDirID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	key := "originals/migrate1/original.mp3"
	track := catalog.Track{
		ID: "migrate1", DirID: dirID, Title: "Migrate", OriginalName: "song.mp3",
		OriginalKept: true, OriginalStorage: "source", OriginalKey: key, RemoteSynced: true,
		OriginalSizeBytes: 10, LibraryPath: "default/migrate1", CreatedAt: 1, UpdatedAt: 1,
	}
	if err := srv.catalog.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	rec := postJSON(t, srv, "/api/admin/originals/move", map[string]any{
		"trackIds": []string{"migrate1"}, "targetStorage": "target",
	}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("migrate status = %d body=%s", rec.Code, rec.Body.String())
	}
	var kind, target string
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT kind, target_storage FROM original_transfers WHERE track_id = ?`, track.ID).Scan(&kind, &target); err != nil {
		t.Fatal(err)
	}
	if kind != "move" || target != "target" {
		t.Fatalf("kind=%s target=%s", kind, target)
	}
}

func TestStorageSourcesAndPurge(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	ctx := context.Background()
	deleted := 0
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprint(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/dav/originals/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response><d:response><d:href>/dav/originals/purge1/original.mp3</d:href><d:propstat><d:prop><d:getcontentlength>7</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`)
		case "DELETE":
			deleted++
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer dav.Close()
	rec := postJSON(t, srv, "/api/admin/storages", settings.Storage{
		ID: "dav", Name: "DAV", Type: "webdav", URL: dav.URL + "/dav/",
	}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("add storage status = %d body=%s", rec.Code, rec.Body.String())
	}
	dir, err := srv.catalog.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if err := srv.catalog.CreateTrack(ctx, catalog.Track{
		ID: "purge1", DirID: dir.ID, Title: "Purge Me", DurationMS: 1000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 1,
		Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 1000}},
		LibraryPath: "A/purge1", CreatedAt: now, UpdatedAt: now,
		OriginalName: "original.mp3", OriginalStorage: "dav", OriginalKey: "originals/purge1/original.mp3",
		OriginalSizeBytes: 7, OriginalKept: true, RemoteSynced: true,
	}); err != nil {
		t.Fatal(err)
	}

	rec = getJSON(t, srv, "/api/admin/storages/dav/sources", admin)
	var sources struct {
		Items []storageSource `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sources); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || len(sources.Items) != 1 || sources.Items[0].TrackID != "purge1" {
		t.Fatalf("sources status=%d items=%+v", rec.Code, sources.Items)
	}

	req := jsonRequest("DELETE", "/api/admin/storages/dav?mode=purge", nil, admin)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("purge status = %d body=%s", res.Code, res.Body.String())
	}
	var kept, storageID string
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT original_kept, original_storage FROM tracks WHERE id = 'purge1'`).Scan(&kept, &storageID); err != nil {
		t.Fatal(err)
	}
	if kept != "0" || storageID != "local" {
		t.Fatalf("track original kept=%s storage=%s", kept, storageID)
	}
	if deleted != 1 {
		t.Fatalf("remote deletes = %d", deleted)
	}
	rec = getJSON(t, srv, "/api/admin/storages", admin)
	var list struct {
		Storages []settings.Storage `json:"storages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Storages) != 1 {
		t.Fatalf("storage config kept after purge: %+v", list.Storages)
	}
}

func TestCleanupBulkRemove(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := srv.store.DB.ExecContext(ctx, `INSERT INTO pending_remote_deletes
			(track_id, title, storage_id, object_key, last_error, created_at, updated_at)
			VALUES (?, ?, 'gone', 'originals/x/original.mp3', '', 1, 1)`, fmt.Sprintf("t%d", i), "T"); err != nil {
			t.Fatal(err)
		}
	}
	rec := postJSON(t, srv, "/api/admin/storage-cleanup/retry", map[string]any{"ids": []int64{1, 2}}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry status = %d body=%s", rec.Code, rec.Body.String())
	}
	var retry struct {
		Done   int `json:"done"`
		Failed int `json:"failed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &retry); err != nil {
		t.Fatal(err)
	}
	if retry.Failed != 2 {
		t.Fatalf("retry result = %+v", retry)
	}
	rec = postJSON(t, srv, "/api/admin/storage-cleanup/remove", map[string]any{"ids": []int64{1, 2}}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("remove status = %d body=%s", rec.Code, rec.Body.String())
	}
	var count int
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM pending_remote_deletes`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("pending deletes = %d", count)
	}
}

func TestStorageDeleteMigratesToLocal(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	addRemoteStorage(t, srv, admin, "remote")
	ctx := context.Background()
	dirID, err := srv.catalog.DefaultDirID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	key := "originals/down1/original.mp3"
	if err := srv.catalog.CreateTrack(ctx, catalog.Track{
		ID: "down1", DirID: dirID, Title: "Down", OriginalName: "song.mp3",
		OriginalKept: true, OriginalStorage: "remote", OriginalKey: key, RemoteSynced: true,
		OriginalSizeBytes: 10, LibraryPath: "default/down1", CreatedAt: 1, UpdatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	req := jsonRequest("DELETE", "/api/admin/storages/remote?mode=migrate&target=local", nil, admin)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("delete status = %d body=%s", res.Code, res.Body.String())
	}
	var kind, target string
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT kind, target_storage FROM original_transfers WHERE track_id = 'down1'`).Scan(&kind, &target); err != nil {
		t.Fatal(err)
	}
	if kind != "move" || target != "local" {
		t.Fatalf("kind=%s target=%s", kind, target)
	}
}
