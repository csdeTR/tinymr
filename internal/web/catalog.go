package web

import (
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/library"
	"github.com/csdeTR/tinymr/internal/transcode"
)

func (s *Server) handleAdminData(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/admin/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		return
	}
	switch parts[0] {
	case "dirs":
		s.handleDirs(w, r, parts[1:])
	case "tracks":
		s.handleTracks(w, r, parts[1:])
	case "playlists":
		s.handlePlaylists(w, r, parts[1:])
	case "queue":
		s.handleQueue(w, r, parts[1:])
	case "listeners":
		s.handleListeners(w, r, parts[1:])
	case "import":
		s.handleImport(w, r, parts[1:])
	case "upload":
		if len(parts) != 1 || r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		s.handleUpload(w, r)
	case "originals":
		s.handleOriginals(w, r)
	case "storages":
		s.handleStorages(w, r, parts[1:])
	case "transfers":
		s.handleTransfers(w, r, parts[1:])
	case "storage-cleanup":
		s.handleStorageCleanup(w, r, parts[1:])
	default:
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
	}
}

func (s *Server) handleDirs(w http.ResponseWriter, r *http.Request, parts []string) {
	ctx := r.Context()
	if len(parts) == 0 {
		switch r.Method {
		case http.MethodGet:
			dirs, err := s.catalog.ListDirs(ctx)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"dirs": dirs})
		case http.MethodPost:
			var body struct {
				Name     string `json:"name"`
				ParentID *int64 `json:"parentId"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			if body.ParentID != nil && *body.ParentID == 0 {
				body.ParentID = nil
			}
			dir, err := s.catalog.CreateChildDir(ctx, body.ParentID, body.Name)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"dir": dir})
		default:
			methodNotAllowed(w)
		}
		return
	}

	if len(parts) == 1 && (parts[0] == "batch-move" || parts[0] == "batch-delete") && r.Method == http.MethodPost {
		s.handleDirBatch(w, r, parts[0] == "batch-delete")
		return
	}

	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "目录编号无效。")
		return
	}
	if len(parts) == 2 && parts[1] == "retranscode" && r.Method == http.MethodPost {
		var body struct {
			Bitrate int `json:"bitrate"`
		}
		if r.ContentLength > 0 && !decodeJSON(w, r, &body) {
			return
		}
		queued, skipped, err := s.transcode.RetranscodeDirBitrate(ctx, id, body.Bitrate)
		if err != nil {
			s.dataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"queued": queued, "skipped": skipped})
		return
	}
	if len(parts) != 1 {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		return
	}

	switch r.Method {
	case http.MethodPatch:
		var body struct {
			Name     string `json:"name"`
			ParentID *int64 `json:"parentId"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		if body.ParentID != nil && *body.ParentID == 0 {
			body.ParentID = nil
		}
		dir, playheadChanged, err := s.library.MoveDir(ctx, id, body.Name, body.ParentID)
		if err != nil {
			s.dataError(w, err)
			return
		}
		if playheadChanged {
			if err := s.engine.RefreshCurrent(ctx); err != nil {
				s.dataError(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"dir": dir})
	case http.MethodDelete:
		query := r.URL.Query()
		mode := query.Get("mode")
		if mode == "" {
			mode = "delete"
		}
		var targetID *int64
		if raw := query.Get("targetId"); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid_target", "目标目录编号无效。")
				return
			}
			targetID = &value
		}
		count, playheadChanged, err := s.library.DeleteDir(ctx, id, mode, targetID)
		if err != nil {
			s.dataError(w, err)
			return
		}
		s.engine.InvalidateMissingTimeline(ctx)
		if playheadChanged {
			if err := s.engine.Reload(ctx); err != nil {
				s.dataError(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "count": count, "mode": mode})
	default:
		methodNotAllowed(w)
	}
}

func (s *Server) handleDirBatch(w http.ResponseWriter, r *http.Request, remove bool) {
	ctx := r.Context()
	var body struct {
		IDs      []int64 `json:"ids"`
		ParentID *int64  `json:"parentId"`
		Mode     string  `json:"mode"`
		TargetID *int64  `json:"targetId"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	dirs, err := s.catalog.ListDirs(ctx)
	if err != nil {
		s.dataError(w, err)
		return
	}
	byID := make(map[int64]catalog.Dir, len(dirs))
	for _, dir := range dirs {
		byID[dir.ID] = dir
	}
	selected := make(map[int64]bool)
	for _, id := range body.IDs {
		selected[id] = true
	}
	roots := make([]catalog.Dir, 0, len(body.IDs))
	for _, id := range body.IDs {
		dir, ok := byID[id]
		if !ok || !selected[id] {
			continue
		}
		blocked := false
		parent := dir.ParentID
		for parent != nil {
			if selected[*parent] {
				blocked = true
				break
			}
			p, ok := byID[*parent]
			if !ok {
				break
			}
			parent = p.ParentID
		}
		if !blocked {
			roots = append(roots, dir)
		}
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].Path < roots[j].Path })
	type result struct {
		ID      int64  `json:"id"`
		OK      bool   `json:"ok"`
		Error   string `json:"error,omitempty"`
		Deleted int    `json:"deleted,omitempty"`
	}
	results := make([]result, 0, len(roots))
	if !remove {
		if body.ParentID == nil || *body.ParentID <= 0 {
			writeError(w, http.StatusBadRequest, "dir_parent_required", "请选择有效的上级目录。")
			return
		}
		parent, ok := byID[*body.ParentID]
		if !ok {
			writeError(w, http.StatusBadRequest, "dir_parent_invalid", "上级目录不存在。")
			return
		}
		for current := &parent; current != nil; {
			if selected[current.ID] {
				s.dataError(w, catalog.ErrDirCycle)
				return
			}
			if current.ParentID == nil {
				break
			}
			next, ok := byID[*current.ParentID]
			if !ok {
				break
			}
			current = &next
		}
		names := make(map[string]bool, len(roots))
		for _, dir := range roots {
			if dir.System {
				s.dataError(w, catalog.ErrSystemDir)
				return
			}
			if names[dir.Name] {
				s.dataError(w, catalog.ErrExists)
				return
			}
			names[dir.Name] = true
			for _, other := range dirs {
				if other.ID == dir.ID || selected[other.ID] {
					continue
				}
				if sameDirParent(other.ParentID, body.ParentID) && other.Name == dir.Name {
					s.dataError(w, catalog.ErrExists)
					return
				}
			}
		}
	}
	playheadChanged := false
	deleted := 0
	for _, dir := range roots {
		if remove {
			mode := body.Mode
			if mode == "" {
				mode = "delete"
			}
			count, changed, err := s.library.DeleteDir(ctx, dir.ID, mode, body.TargetID)
			if err != nil {
				results = append(results, result{ID: dir.ID, Error: err.Error()})
				continue
			}
			deleted += count
			playheadChanged = playheadChanged || changed
			results = append(results, result{ID: dir.ID, OK: true, Deleted: count})
			continue
		}
		_, changed, err := s.library.MoveDir(ctx, dir.ID, dir.Name, body.ParentID)
		if err != nil {
			results = append(results, result{ID: dir.ID, Error: err.Error()})
			continue
		}
		playheadChanged = playheadChanged || changed
		results = append(results, result{ID: dir.ID, OK: true})
	}
	if remove {
		s.engine.InvalidateMissingTimeline(ctx)
	}
	if playheadChanged {
		if err := s.engine.Reload(ctx); err != nil {
			s.dataError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results, "deleted": deleted})
}

func (s *Server) handleTracks(w http.ResponseWriter, r *http.Request, parts []string) {
	ctx := r.Context()
	if len(parts) == 0 {
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		query := r.URL.Query()
		var dirID *int64
		if raw := query.Get("dir"); raw != "" {
			id, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid_dir", "目录编号无效。")
				return
			}
			dirID = &id
		}
		limit, _ := strconv.Atoi(query.Get("limit"))
		offset, _ := strconv.Atoi(query.Get("offset"))
		tracks, total, err := s.catalog.Tracks(ctx, dirID, query.Get("q"), limit, offset)
		if err != nil {
			s.dataError(w, err)
			return
		}
		for i := range tracks {
			tracks[i].Segments = nil
		}
		writeJSON(w, http.StatusOK, map[string]any{"tracks": tracks, "total": total})
		return
	}

	if (parts[0] == "batch-move" || parts[0] == "batch-copy") && r.Method == http.MethodPost {
		var body struct {
			IDs   []string `json:"ids"`
			DirID int64    `json:"dirId"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		var count int
		var err error
		if parts[0] == "batch-copy" {
			count, err = s.library.CopyTracks(ctx, body.IDs, body.DirID)
		} else {
			count, err = s.library.MoveTracks(ctx, body.IDs, body.DirID)
			if err == nil {
				_ = s.engine.RefreshCurrent(ctx)
			}
		}
		if err != nil {
			s.dataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"count": count})
		return
	}
	if parts[0] == "batch-delete" && r.Method == http.MethodPost {
		var body struct {
			IDs         []string `json:"ids"`
			ConfirmRefs bool     `json:"confirmRefs"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		references := make(map[string]catalog.TrackRefs)
		for _, trackID := range body.IDs {
			refs, err := s.catalog.Refs(ctx, trackID)
			if err != nil {
				s.dataError(w, err)
				return
			}
			if refs.Playing || len(refs.Queue) > 0 || len(refs.Playlists) > 0 {
				references[trackID] = refs
			}
		}
		if len(references) > 0 && !body.ConfirmRefs {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":      map[string]string{"code": "track_in_use", "message": "所选音频仍被播放、队列或播放列表引用。"},
				"references": references,
			})
			return
		}
		deleted, playheadCleared, err := s.library.DeleteTracks(ctx, body.IDs)
		if err != nil {
			s.dataError(w, err)
			return
		}
		s.engine.InvalidateTimeline(ctx, body.IDs)
		if playheadCleared {
			if err := s.engine.Reload(ctx); err != nil {
				s.dataError(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "playheadCleared": playheadCleared})
		return
	}

	if parts[0] == "batch-retranscode" && r.Method == http.MethodPost {
		var body struct {
			IDs     []string `json:"ids"`
			Bitrate int      `json:"bitrate"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		queued, skipped, err := s.transcode.RetranscodeTracks(ctx, body.IDs, body.Bitrate)
		if err != nil {
			s.dataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"queued": queued, "skipped": skipped})
		return
	}

	id := parts[0]
	if len(parts) == 2 && parts[1] == "retry-upload" && r.Method == http.MethodPost {
		if _, err := s.transcode.RetryUploadTrack(ctx, id); err != nil {
			s.dataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"queued": true})
		return
	}
	if len(parts) == 2 && parts[1] == "retranscode" && r.Method == http.MethodPost {
		var body struct {
			Metadata *transcode.Metadata `json:"metadata"`
			Bitrate  int                 `json:"bitrate"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		if err := s.transcode.RetranscodeBitrate(ctx, id, body.Metadata, body.Bitrate); err != nil {
			switch {
			case errors.Is(err, transcode.ErrOriginalUnavailable):
				writeError(w, http.StatusConflict, "original_unavailable", "该音频未保存原始文件，无法重新转码。")
			case errors.Is(err, transcode.ErrTrackPlaying):
				writeError(w, http.StatusConflict, "track_playing", "该音频正在播放，无法重新转码。")
			case errors.Is(err, transcode.ErrTrackInCacheWindow):
				writeError(w, http.StatusConflict, "track_in_cache_window", "该音频仍在缓存流窗口中，请等待离开窗口后再重新转码。")
			case errors.Is(err, transcode.ErrAlreadyTranscoding):
				writeError(w, http.StatusConflict, "already_transcoding", "该音频已在转码队列中。")
			case errors.Is(err, transcode.ErrTransferActive):
				writeError(w, http.StatusConflict, "transfer_active", "该音频有尚未完成的传输任务，请先等待完成或移除任务。")
			default:
				s.dataError(w, err)
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if len(parts) >= 2 && parts[1] == "original" {
		s.handleTrackOriginal(w, r, id, parts[2:])
		return
	}
	if len(parts) != 1 {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		return
	}

	switch r.Method {
	case http.MethodGet:
		track, err := s.catalog.Track(ctx, id)
		if err != nil {
			s.dataError(w, err)
			return
		}
		track.Segments = nil
		writeJSON(w, http.StatusOK, map[string]any{"track": track})
	case http.MethodPatch:
		var body struct {
			Title  string `json:"title"`
			Artist string `json:"artist"`
			Album  string `json:"album"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		if err := s.catalog.UpdateTrackMeta(ctx, id, body.Title, body.Artist, body.Album); err != nil {
			s.dataError(w, err)
			return
		}
		track, err := s.catalog.Track(ctx, id)
		if err != nil {
			s.dataError(w, err)
			return
		}
		track.Segments = nil
		writeJSON(w, http.StatusOK, map[string]any{"track": track})
	case http.MethodDelete:
		refs, err := s.catalog.Refs(ctx, id)
		if err != nil {
			s.dataError(w, err)
			return
		}
		if refs.Playing || len(refs.Queue) > 0 || len(refs.Playlists) > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":      map[string]string{"code": "track_in_use", "message": "该音频仍被引用，请先移除引用。"},
				"references": refs,
			})
			return
		}
		deleted, playheadCleared, err := s.library.DeleteTracks(ctx, []string{id})
		if err != nil {
			s.dataError(w, err)
			return
		}
		if deleted == 0 {
			s.dataError(w, catalog.ErrNotFound)
			return
		}
		s.engine.InvalidateTimeline(ctx, []string{id})
		if playheadCleared {
			if err := s.engine.Reload(ctx); err != nil {
				s.dataError(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		methodNotAllowed(w)
	}
}

func (s *Server) handlePlaylists(w http.ResponseWriter, r *http.Request, parts []string) {
	ctx := r.Context()
	if len(parts) == 0 {
		switch r.Method {
		case http.MethodGet:
			playlists, err := s.catalog.Playlists(ctx)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"playlists": playlists})
		case http.MethodPost:
			var body struct {
				Name string `json:"name"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			playlist, err := s.catalog.CreatePlaylist(ctx, body.Name)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"playlist": playlist})
		default:
			methodNotAllowed(w)
		}
		return
	}

	playlistID, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "播放列表编号无效。")
		return
	}
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			playlist, items, err := s.catalog.Playlist(ctx, playlistID)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"playlist": playlist, "items": items})
		case http.MethodPatch:
			var body struct {
				Name       *string `json:"name"`
				ShowArtist *bool   `json:"showArtist"`
				ShowAlbum  *bool   `json:"showAlbum"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			if err := s.catalog.UpdatePlaylist(ctx, playlistID, body.Name, body.ShowArtist, body.ShowAlbum); err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		case http.MethodDelete:
			if err := s.catalog.DeletePlaylist(ctx, playlistID); err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			methodNotAllowed(w)
		}
		return
	}

	if parts[1] != "items" {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		return
	}
	if len(parts) == 2 {
		switch r.Method {
		case http.MethodGet:
			items, err := s.catalog.PlaylistItems(ctx, playlistID)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": items})
		case http.MethodPost:
			var body struct {
				TrackIDs       []string `json:"trackIds"`
				SkipDuplicates *bool    `json:"skipDuplicates"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			added, skipped, err := s.catalog.AddPlaylistItems(ctx, playlistID, body.TrackIDs, boolDefaultTrue(body.SkipDuplicates))
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"added": added, "skipped": skipped})
		case http.MethodPatch:
			var body struct {
				ItemIDs []int64 `json:"itemIds"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			if err := s.catalog.ReorderPlaylistItems(ctx, playlistID, body.ItemIDs); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_order", "排序列表不完整。")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			methodNotAllowed(w)
		}
		return
	}
	if len(parts) != 3 {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		return
	}
	if r.Method == http.MethodPost && (parts[2] == "remove" || parts[2] == "copy") {
		if parts[2] == "remove" {
			var body struct {
				ItemIDs []int64 `json:"itemIds"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			removed, err := s.catalog.RemovePlaylistItems(ctx, playlistID, body.ItemIDs)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
			return
		}
		var body struct {
			ItemIDs          []int64 `json:"itemIds"`
			TargetPlaylistID int64   `json:"targetPlaylistId"`
			Move             bool    `json:"move"`
			SkipDuplicates   *bool   `json:"skipDuplicates"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		added, skipped, removed, err := s.catalog.CopyPlaylistItems(ctx, playlistID, body.TargetPlaylistID, body.ItemIDs, body.Move, boolDefaultTrue(body.SkipDuplicates))
		if err != nil {
			s.dataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"added": added, "skipped": skipped, "removed": removed})
		return
	}
	itemID, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "条目编号无效。")
		return
	}
	switch r.Method {
	case http.MethodPatch:
		var body struct {
			AliasTitle  string `json:"aliasTitle"`
			AliasArtist string `json:"aliasArtist"`
			AliasAlbum  string `json:"aliasAlbum"`
			ShowTitle   bool   `json:"showTitle"`
			ShowArtist  bool   `json:"showArtist"`
			ShowAlbum   bool   `json:"showAlbum"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		if err := s.catalog.UpdatePlaylistItem(ctx, playlistID, itemID,
			body.AliasTitle, body.AliasArtist, body.AliasAlbum,
			body.ShowTitle, body.ShowArtist, body.ShowAlbum); err != nil {
			s.dataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodDelete:
		if err := s.catalog.RemovePlaylistItem(ctx, playlistID, itemID); err != nil {
			s.dataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		methodNotAllowed(w)
	}
}

func (s *Server) handleImport(w http.ResponseWriter, r *http.Request, parts []string) {
	ctx := r.Context()
	if len(parts) == 1 {
		switch parts[0] {
		case "scan":
			if r.Method != http.MethodPost {
				methodNotAllowed(w)
				return
			}
			var body struct {
				DirID *int64   `json:"dirId"`
				Files []string `json:"files"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			if body.DirID != nil && *body.DirID == 0 {
				body.DirID = nil
			}
			var created int
			var err error
			if len(body.Files) > 0 {
				created, err = s.transcode.ScanPaths(ctx, body.Files, body.DirID)
			} else {
				created, err = s.transcode.Scan(ctx, body.DirID)
			}
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"created": created})
		case "pause":
			if r.Method != http.MethodPost {
				methodNotAllowed(w)
				return
			}
			var body struct {
				IDs       []string `json:"ids"`
				Interrupt bool     `json:"interrupt"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			paused, err := s.transcode.Pause(ctx, body.IDs, body.Interrupt)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"paused": paused})
		case "resume":
			if r.Method != http.MethodPost {
				methodNotAllowed(w)
				return
			}
			var body struct {
				IDs []string `json:"ids"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			resumed, err := s.transcode.Resume(ctx, body.IDs)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"resumed": resumed})
		case "pause-all":
			if r.Method != http.MethodPost {
				methodNotAllowed(w)
				return
			}
			var body struct {
				Interrupt bool `json:"interrupt"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			paused, err := s.transcode.PauseAll(ctx, body.Interrupt)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"paused": paused})
		case "resume-all":
			if r.Method != http.MethodPost {
				methodNotAllowed(w)
				return
			}
			resumed, err := s.transcode.ResumeAll(ctx)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"resumed": resumed})
		case "clear-finished":
			if r.Method != http.MethodPost {
				methodNotAllowed(w)
				return
			}
			removed, err := s.transcode.ClearFinished(ctx)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
		case "delete":
			if r.Method != http.MethodPost {
				methodNotAllowed(w)
				return
			}
			var body struct {
				IDs  []string `json:"ids"`
				Mode string   `json:"mode"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			deleted, err := s.transcode.DeleteTasks(ctx, body.IDs, body.Mode)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
		case "status":
			if r.Method != http.MethodGet {
				methodNotAllowed(w)
				return
			}
			jobs, err := s.transcode.Jobs(ctx)
			if err != nil {
				s.dataError(w, err)
				return
			}
			if jobs == nil {
				jobs = []transcode.Job{}
			}
			writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
		case "incoming":
			if r.Method != http.MethodGet {
				methodNotAllowed(w)
				return
			}
			files, err := s.transcode.IncomingFiles(ctx)
			if err != nil {
				s.dataError(w, err)
				return
			}
			if files == nil {
				files = []transcode.IncomingFile{}
			}
			writeJSON(w, http.StatusOK, map[string]any{"files": files})
		default:
			if r.Method == http.MethodDelete {
				if err := s.transcode.DeleteJob(ctx, parts[0]); err != nil {
					s.dataError(w, err)
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true})
				return
			}
			writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		}
		return
	}
	if len(parts) == 2 && parts[0] == "incoming" && parts[1] == "delete" && r.Method == http.MethodPost {
		var body struct {
			Paths []string `json:"paths"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		removed, missing, err := s.transcode.DeleteIncomingFiles(ctx, body.Paths)
		if err != nil {
			s.dataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": removed, "missing": missing})
		return
	}
	if len(parts) == 2 && parts[1] == "retry" && r.Method == http.MethodPost {
		if err := s.transcode.Retry(ctx, parts[0]); err != nil {
			s.dataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if len(parts) == 2 && parts[1] == "retry-upload" && r.Method == http.MethodPost {
		if _, err := s.transcode.RetryUploadJob(ctx, parts[0]); err != nil {
			s.dataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"queued": true})
		return
	}
	writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
}

func boolDefaultTrue(v *bool) bool {
	return v == nil || *v
}

func sameDirParent(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (s *Server) dataError(w http.ResponseWriter, err error) {
	var remoteDelete *library.RemoteDeleteError
	if errors.As(err, &remoteDelete) {
		slog.Error("remote delete failed", "error", err)
		writeErrorDetail(w, http.StatusBadGateway, "remote_delete_failed", "删除远端原始文件失败。", remoteDelete.Error())
		return
	}
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "记录不存在。")
	case errors.Is(err, catalog.ErrExists):
		writeError(w, http.StatusConflict, "already_exists", "同名记录已存在。")
	case errors.Is(err, catalog.ErrDirNotEmpty):
		writeError(w, http.StatusConflict, "dir_not_empty", "目录不为空，无法删除。")
	case errors.Is(err, catalog.ErrDirCycle):
		writeError(w, http.StatusBadRequest, "invalid_move", "不能移动到自身或其子目录。")
	case errors.Is(err, catalog.ErrSystemDir):
		writeError(w, http.StatusConflict, "system_dir_locked", "默认目录不允许重命名、移动或删除。")
	case errors.Is(err, catalog.ErrParentRequired):
		writeError(w, http.StatusBadRequest, "dir_parent_required", "请选择有效的上级目录。")
	case errors.Is(err, catalog.ErrParentInvalid):
		writeError(w, http.StatusBadRequest, "dir_parent_invalid", "上级目录不存在。")
	case errors.Is(err, catalog.ErrTrackInUse):
		writeError(w, http.StatusConflict, "track_in_use", "该音频仍被引用。")
	case errors.Is(err, library.ErrDirTargetExists):
		writeError(w, http.StatusConflict, "target_exists", "目标目录已存在，无法移动。")
	case errors.Is(err, library.ErrInvalidDirName):
		writeError(w, http.StatusBadRequest, "invalid_name", "目录名无效。")
	case errors.Is(err, library.ErrInvalidMode):
		writeError(w, http.StatusBadRequest, "invalid_mode", "目录删除方式无效。")
	case errors.Is(err, library.ErrStorageMissing):
		writeError(w, http.StatusConflict, "storage_missing", "音频原始文件所在的远端存储不存在。")
	case errors.Is(err, transcode.ErrOriginalUnavailable):
		writeError(w, http.StatusConflict, "original_unavailable", "音频原始文件不可用。")
	case errors.Is(err, transcode.ErrIncomingUnsafePath):
		writeError(w, http.StatusBadRequest, "invalid_path", "文件路径无效。")
	case errors.Is(err, transcode.ErrIncomingInUse):
		writeError(w, http.StatusConflict, "file_in_use", "文件正在转码或已有任务，无法删除。")
	case errors.Is(err, transcode.ErrRecycleTargetExists):
		writeErrorDetail(w, http.StatusConflict, "recycle_target_exists", "收件目录已有同名文件，未回收任务。", err.Error())
	case errors.Is(err, transcode.ErrTrackQueued):
		writeErrorDetail(w, http.StatusConflict, "track_queued", "该音频仍在播放队列中，需先从队列移除。", err.Error())
	case errors.Is(err, transcode.ErrTrackInCacheWindow):
		writeError(w, http.StatusConflict, "track_in_cache_window", "该音频仍在缓存流窗口中，请等待离开窗口后再重新转码。")
	case errors.Is(err, transcode.ErrJobActive):
		writeError(w, http.StatusConflict, "track_busy", "该音频有正在进行的转码任务，请稍后再试。")
	case errors.Is(err, transcode.ErrOriginalChanged):
		writeError(w, http.StatusConflict, "original_changed", "原始文件在转码期间发生变化，请重新发起转码。")
	default:
		slog.Error("admin data error", "error", err)
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "操作失败。", err.Error())
	}
}
