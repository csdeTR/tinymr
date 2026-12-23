package remote

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/csdeTR/tinymr/internal/settings"
)

var ErrUnsupported = errors.New("remote storage type not supported")
var ErrNotFound = errors.New("remote object not found")
var ErrPathNotFound = errors.New("remote path not found")
var ErrUnauthorized = errors.New("remote authentication failed")
var ErrBucketNotFound = errors.New("remote bucket not found")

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

type OpError struct {
	Op     string
	Status int
	Err    error
}

func (e *OpError) Error() string {
	if e.Status > 0 {
		return fmt.Sprintf("%s returned status %d: %v", e.Op, e.Status, e.Err)
	}
	return fmt.Sprintf("%s failed: %v", e.Op, e.Err)
}

func (e *OpError) Unwrap() error { return e.Err }

func (e *OpError) Temporary() bool {
	if e.Status == 0 {
		return true
	}
	return e.Status == http.StatusRequestTimeout || e.Status == http.StatusTooManyRequests || e.Status >= 500
}

func IsPermanent(err error) bool {
	var op *OpError
	if errors.As(err, &op) {
		return !op.Temporary()
	}
	return false
}

type Options struct {
	PartSize   uint64
	NumThreads uint
}

func New(st settings.Storage) (Client, error) {
	return NewWithOptions(st, Options{})
}

func NewWithOptions(st settings.Storage, opts Options) (Client, error) {
	switch st.Type {
	case "s3":
		return newS3(st, opts)
	case "webdav":
		return newWebDAV(st)
	default:
		return nil, ErrUnsupported
	}
}

func PutVerified(ctx context.Context, client Client, key string, body io.Reader, size int64, contentType string) (string, error) {
	sourceHash := sha256.New()
	if err := client.Put(ctx, key, io.TeeReader(body, sourceHash), size, contentType); err != nil {
		return "", err
	}
	sourceSHA := hex.EncodeToString(sourceHash.Sum(nil))
	var object Object
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		object, err = client.Stat(ctx, key)
		if err == nil {
			break
		}
	}
	if err != nil {
		cleanupRemoteObject(ctx, client, key)
		return "", fmt.Errorf("verify upload: %w", err)
	}
	if size >= 0 && object.Size != size {
		cleanupRemoteObject(ctx, client, key)
		return "", fmt.Errorf("upload size mismatch: got %d, want %d", object.Size, size)
	}
	remoteBody, _, err := client.Get(ctx, key)
	if err != nil {
		cleanupRemoteObject(ctx, client, key)
		return "", fmt.Errorf("read back upload: %w", err)
	}
	remoteHash := sha256.New()
	readLimit := int64(1<<63 - 1)
	if size >= 0 {
		readLimit = size + 1
	}
	copied, copyErr := io.Copy(remoteHash, io.LimitReader(remoteBody, readLimit))
	closeErr := remoteBody.Close()
	if copyErr != nil {
		cleanupRemoteObject(ctx, client, key)
		return "", fmt.Errorf("read back upload: %w", copyErr)
	}
	if closeErr != nil {
		cleanupRemoteObject(ctx, client, key)
		return "", fmt.Errorf("read back upload: %w", closeErr)
	}
	if size >= 0 && copied != size {
		cleanupRemoteObject(ctx, client, key)
		return "", fmt.Errorf("upload readback size mismatch: got %d, want %d", copied, size)
	}
	remoteSHA := hex.EncodeToString(remoteHash.Sum(nil))
	if remoteSHA != sourceSHA {
		cleanupRemoteObject(ctx, client, key)
		return "", fmt.Errorf("upload checksum mismatch: got %s, want %s", remoteSHA, sourceSHA)
	}
	return sourceSHA, nil
}

func cleanupRemoteObject(ctx context.Context, client Client, key string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = client.Delete(cleanupCtx, key)
}

func AttemptBudget(sizeBytes int64) time.Duration {
	budget := 2*time.Minute + time.Duration(sizeBytes/(1<<20))*time.Second
	if budget > 6*time.Hour {
		return 6 * time.Hour
	}
	return budget
}

func WithAttemptDeadline(ctx context.Context, sizeBytes int64) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, AttemptBudget(sizeBytes))
}

func newHTTPTransport(responseHeaderTimeout time.Duration) (*http.Transport, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 5 * time.Second
	transport.ResponseHeaderTimeout = responseHeaderTimeout
	transport.IdleConnTimeout = 30 * time.Second
	transport.MaxIdleConnsPerHost = 8
	transport.ExpectContinueTimeout = time.Second
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	return transport, nil
}

func probeKey() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "originals/.tinymr-test"
	}
	return "originals/.tinymr-test-" + hex.EncodeToString(buf)
}
