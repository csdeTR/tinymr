package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type s3Client struct {
	client *minio.Client
	bucket string
	opts   Options
}

func newS3(st settings.Storage, opts Options) (Client, error) {
	if strings.TrimSpace(st.Endpoint) == "" || strings.TrimSpace(st.Bucket) == "" {
		return nil, errors.New("endpoint and bucket are required")
	}
	endpoint, secure, err := normalizeEndpoint(st.Endpoint)
	if err != nil {
		return nil, err
	}
	transport, err := newHTTPTransport(15 * time.Second)
	if err != nil {
		return nil, err
	}
	client, err := minio.New(endpoint, &minio.Options{
		Creds:     credentials.NewStaticV4(st.AccessKey, st.SecretKey, ""),
		Secure:    secure,
		Region:    st.Region,
		Transport: transport,
	})
	if err != nil {
		return nil, err
	}
	return &s3Client{client: client, bucket: st.Bucket, opts: opts}, nil
}

func normalizeEndpoint(raw string) (host string, secure bool, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false, errors.New("invalid endpoint")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false, errors.New("invalid endpoint")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false, errors.New("endpoint must use http or https")
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", false, errors.New("endpoint must not contain a path, query, or fragment")
	}
	return u.Host, u.Scheme == "https", nil
}

func s3Error(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrNotFound) {
		return err
	}
	response := minio.ToErrorResponse(err)
	if response.StatusCode == 404 || response.Code == "NoSuchKey" || response.Code == "NoSuchBucket" || response.Code == "NotFound" {
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	return &OpError{Op: op, Status: response.StatusCode, Err: err}
}

func (c *s3Client) Test(ctx context.Context) error {
	ctx, cancel := testContext(ctx)
	defer cancel()
	ok, err := c.client.BucketExists(ctx, c.bucket)
	if err != nil {
		return s3Error("s3 bucket check", err)
	}
	if !ok {
		return fmt.Errorf("%w: %s", ErrBucketNotFound, c.bucket)
	}
	key := probeKey()
	probe := []byte("tinymr")
	if _, err := PutVerified(ctx, c, key, bytes.NewReader(probe), int64(len(probe)), "text/plain"); err != nil {
		return err
	}
	cleanup := context.WithoutCancel(ctx)
	if err := c.Delete(cleanup, key); err != nil {
		return fmt.Errorf("delete test object: %w", err)
	}
	return nil
}

func (c *s3Client) Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error {
	opts := minio.PutObjectOptions{ContentType: contentType}
	if c.opts.PartSize > 0 {
		opts.PartSize = c.opts.PartSize
	}
	if c.opts.NumThreads > 0 {
		opts.NumThreads = c.opts.NumThreads
	}
	_, err := c.client.PutObject(ctx, c.bucket, key, body, size, opts)
	return s3Error("s3 put", err)
}

func (c *s3Client) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	info, err := c.client.StatObject(ctx, c.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return nil, 0, s3Error("s3 stat", err)
	}
	obj, err := c.client.GetObject(ctx, c.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, 0, s3Error("s3 get", err)
	}
	return obj, info.Size, nil
}

func (c *s3Client) Stat(ctx context.Context, key string) (Object, error) {
	info, err := c.client.StatObject(ctx, c.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return Object{}, s3Error("s3 stat", err)
	}
	return Object{Key: key, Size: info.Size, Modified: info.LastModified}, nil
}

func (c *s3Client) List(ctx context.Context, prefix string) ([]Object, error) {
	var out []Object
	for info := range c.client.ListObjects(ctx, c.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if info.Err != nil {
			return nil, s3Error("s3 list", info.Err)
		}
		out = append(out, Object{Key: info.Key, Size: info.Size, Modified: info.LastModified})
	}
	return out, nil
}

func (c *s3Client) Delete(ctx context.Context, key string) error {
	err := c.client.RemoveObject(ctx, c.bucket, key, minio.RemoveObjectOptions{})
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return s3Error("s3 delete", err)
}
