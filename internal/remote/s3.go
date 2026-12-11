package remote

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

var s3Transport = &http.Transport{
	DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout:   5 * time.Second,
	ResponseHeaderTimeout: 15 * time.Second,
	IdleConnTimeout:       30 * time.Second,
	MaxIdleConnsPerHost:   8,
}

type s3Client struct {
	client *minio.Client
	bucket string
}

func newS3(st settings.Storage) (Client, error) {
	if strings.TrimSpace(st.Endpoint) == "" || strings.TrimSpace(st.Bucket) == "" {
		return nil, errors.New("endpoint and bucket are required")
	}
	endpoint, secure, err := normalizeEndpoint(st.Endpoint)
	if err != nil {
		return nil, err
	}
	client, err := minio.New(endpoint, &minio.Options{
		Creds:     credentials.NewStaticV4(st.AccessKey, st.SecretKey, ""),
		Secure:    secure,
		Region:    st.Region,
		Transport: s3Transport,
	})
	if err != nil {
		return nil, err
	}
	return &s3Client{client: client, bucket: st.Bucket}, nil
}

func normalizeEndpoint(raw string) (host string, secure bool, err error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false, errors.New("invalid endpoint")
	}
	return u.Host, u.Scheme == "https", nil
}

func (c *s3Client) Test(ctx context.Context) error {
	ctx, cancel := testContext(ctx)
	defer cancel()
	ok, err := c.client.BucketExists(ctx, c.bucket)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("bucket does not exist")
	}
	return nil
}

func (c *s3Client) Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error {
	_, err := c.client.PutObject(ctx, c.bucket, key, body, size, minio.PutObjectOptions{ContentType: contentType})
	return err
}

func (c *s3Client) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	obj, err := c.client.GetObject(ctx, c.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, 0, err
	}
	info, err := obj.Stat()
	if err != nil {
		obj.Close()
		return nil, 0, err
	}
	return obj, info.Size, nil
}

func (c *s3Client) Stat(ctx context.Context, key string) (Object, error) {
	info, err := c.client.StatObject(ctx, c.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return Object{}, err
	}
	return Object{Key: key, Size: info.Size, Modified: info.LastModified}, nil
}

func (c *s3Client) List(ctx context.Context, prefix string) ([]Object, error) {
	var out []Object
	for info := range c.client.ListObjects(ctx, c.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if info.Err != nil {
			return nil, info.Err
		}
		out = append(out, Object{Key: info.Key, Size: info.Size, Modified: info.LastModified})
	}
	return out, nil
}

func (c *s3Client) Delete(ctx context.Context, key string) error {
	return c.client.RemoveObject(ctx, c.bucket, key, minio.RemoveObjectOptions{})
}
