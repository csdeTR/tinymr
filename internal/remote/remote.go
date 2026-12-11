package remote

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/csdeTR/tinymr/internal/settings"
)

var ErrUnsupported = errors.New("remote storage type not supported")

var testTimeout = 8 * time.Second

func testContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, testTimeout)
}

type Object struct {
	Key      string    `json:"key"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

type Client interface {
	Test(ctx context.Context) error
	Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
	Stat(ctx context.Context, key string) (Object, error)
	List(ctx context.Context, prefix string) ([]Object, error)
	Delete(ctx context.Context, key string) error
}

func New(st settings.Storage) (Client, error) {
	switch st.Type {
	case "s3":
		return newS3(st)
	case "webdav":
		return newWebDAV(st)
	default:
		return nil, ErrUnsupported
	}
}
