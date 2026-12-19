package transfer

import (
	"errors"
	"path/filepath"
	"strings"
)

var ErrJobActive = errors.New("track transcode job is active")

type Kind string

const (
	KindUpload  Kind = "upload"
	KindMigrate Kind = "migrate"
	KindMove    Kind = "move"
)

type State string

const (
	StatePending State = "pending"
	StateRunning State = "running"
	StateFailed  State = "failed"
	StateDone    State = "done"
)

type Transfer struct {
	ID               int64  `json:"id"`
	TrackID          string `json:"trackId"`
	Title            string `json:"title,omitempty"`
	Kind             Kind   `json:"kind"`
	SourceStorage    string `json:"sourceStorage,omitempty"`
	SourceKey        string `json:"sourceKey,omitempty"`
	SourcePath       string `json:"-"`
	SourceSHA256     string `json:"-"`
	TargetStorage    string `json:"targetStorage"`
	TargetKey        string `json:"targetKey"`
	State            State  `json:"state"`
	Attempts         int    `json:"attempts"`
	NextAttemptAt    int64  `json:"nextAttemptAt,omitempty"`
	SizeBytes        int64  `json:"sizeBytes"`
	TransferredBytes int64  `json:"transferredBytes"`
	LastError        string `json:"lastError,omitempty"`
	CleanupStorage   string `json:"-"`
	CleanupKey       string `json:"-"`
	CancelRequested  bool   `json:"-"`
	StartedAt        int64  `json:"-"`
	CreatedAt        int64  `json:"createdAt"`
	UpdatedAt        int64  `json:"updatedAt"`
}

type Summary struct {
	Pending int        `json:"pending"`
	Running int        `json:"running"`
	Failed  int        `json:"failed"`
	Done    int        `json:"done"`
	Items   []Transfer `json:"items"`
}

type EnqueueResult struct {
	Queued      int            `json:"queued"`
	Skipped     int            `json:"skipped"`
	SkipReasons map[string]int `json:"skipReasons,omitempty"`
}

const (
	SkipNoLocalOriginal = "no_local_original"
	SkipNoOriginal      = "no_original"
	SkipAlreadyOnTarget = "already_on_target"
	SkipNotOnSource     = "not_on_source"
	SkipAlreadyQueued   = "already_queued"
	SkipTrackBusy       = "track_busy"
	SkipQueueError      = "queue_error"
)

type UploadRequest struct {
	TrackID        string
	TargetStorage  string
	SourcePath     string
	TargetKey      string
	CleanupStorage string
	CleanupKey     string
}

type AttemptOutcome string

const (
	AttemptSucceeded AttemptOutcome = "succeeded"
	AttemptPermanent AttemptOutcome = "failed_permanent"
	AttemptPaused    AttemptOutcome = "paused"
	AttemptCancelled AttemptOutcome = "cancelled"
	AttemptMissing   AttemptOutcome = "missing"
)

type AttemptResult struct {
	TransferID    int64
	Outcome       AttemptOutcome
	Retries       int
	LastError     string
	NextAttemptAt int64
}

type MigrationRequest struct {
	TrackID       string
	SourceStorage string
	SourceKey     string
	TargetStorage string
	TargetKey     string
}

type MoveRequest struct {
	TrackID       string
	TargetStorage string
}

func objectKey(trackID, originalName string) string {
	ext := strings.ToLower(filepath.Ext(originalName))
	return "originals/" + trackID + "/original" + ext
}

func contentTypeFor(key string) string {
	switch strings.ToLower(filepath.Ext(key)) {
	case ".mp3":
		return "audio/mpeg"
	case ".flac":
		return "audio/flac"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".wav":
		return "audio/wav"
	case ".m4a", ".mp4", ".aac":
		return "audio/mp4"
	default:
		return "application/octet-stream"
	}
}
