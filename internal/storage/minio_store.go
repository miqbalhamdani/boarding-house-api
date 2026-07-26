package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// MinioStore is a private-bucket Store backed by an S3-compatible object store
// (MinIO in local dev). Buckets are created private and never given a public
// read policy; access is always via short-lived presigned URLs.
//
// It holds two clients (split-horizon signing): `client` talks to the internal
// endpoint for server-side operations, while `presignClient` signs URLs against
// the browser-facing public endpoint so frontends can reach them directly.
type MinioStore struct {
	client        *minio.Client
	presignClient *minio.Client
	bucket        string
}

// NewMinioStore constructs a MinioStore. publicEndpoint is the browser-facing
// host presigned URLs are signed against; when empty or equal to endpoint, the
// internal client is reused. It does not create the bucket; call EnsureBucket
// once at startup.
func NewMinioStore(endpoint, publicEndpoint, accessKey, secretKey, bucket string, useSSL, publicUseSSL bool) (*MinioStore, error) {
	client, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure: useSSL,
	})
	if err != nil {
		return nil, fmt.Errorf("init object storage client: %w", err)
	}

	presignClient := client
	if publicEndpoint != "" && publicEndpoint != endpoint {
		presignClient, err = minio.New(publicEndpoint, &minio.Options{
			Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
			Secure: publicUseSSL,
		})
		if err != nil {
			return nil, fmt.Errorf("init public object storage client: %w", err)
		}
	}

	return &MinioStore{client: client, presignClient: presignClient, bucket: bucket}, nil
}

// EnsureBucket creates the private bucket if it does not already exist. It is
// fail-fast on startup, mirroring the database pool's startup behaviour.
func (s *MinioStore) EnsureBucket(ctx context.Context) error {
	exists, err := s.client.BucketExists(ctx, s.bucket)
	if err != nil {
		return fmt.Errorf("check object storage bucket: %w", err)
	}
	if exists {
		return nil
	}
	if err := s.client.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{}); err != nil {
		return fmt.Errorf("create object storage bucket: %w", err)
	}
	// Intentionally no public bucket policy: the bucket stays private.
	return nil
}

func (s *MinioStore) Put(ctx context.Context, key string, content io.Reader, size int64, contentType string) error {
	_, err := s.client.PutObject(ctx, s.bucket, key, content, size, minio.PutObjectOptions{
		ContentType: contentType,
	})
	if err != nil {
		return fmt.Errorf("upload object: %w", err)
	}
	return nil
}

func (s *MinioStore) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	u, err := s.presignClient.PresignedGetObject(ctx, s.bucket, key, ttl, nil)
	if err != nil {
		return "", fmt.Errorf("presign object url: %w", err)
	}
	return u.String(), nil
}

func (s *MinioStore) PresignPost(ctx context.Context, key, contentType string, maxSize int64, ttl time.Duration) (string, map[string]string, error) {
	policy := minio.NewPostPolicy()
	if err := policy.SetBucket(s.bucket); err != nil {
		return "", nil, fmt.Errorf("presign post policy: %w", err)
	}
	if err := policy.SetKey(key); err != nil {
		return "", nil, fmt.Errorf("presign post policy: %w", err)
	}
	if err := policy.SetContentType(contentType); err != nil {
		return "", nil, fmt.Errorf("presign post policy: %w", err)
	}
	if err := policy.SetContentLengthRange(1, maxSize); err != nil {
		return "", nil, fmt.Errorf("presign post policy: %w", err)
	}
	if err := policy.SetExpires(time.Now().UTC().Add(ttl)); err != nil {
		return "", nil, fmt.Errorf("presign post policy: %w", err)
	}

	u, fields, err := s.presignClient.PresignedPostPolicy(ctx, policy)
	if err != nil {
		return "", nil, fmt.Errorf("presign upload url: %w", err)
	}
	return u.String(), fields, nil
}

// Get returns the object's content. The caller must Close the reader. Note
// that minio fetches lazily: a missing key surfaces as an error on the first
// Read, not here.
func (s *MinioStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	obj, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("get object: %w", err)
	}
	return obj, nil
}

func (s *MinioStore) Stat(ctx context.Context, key string) (*ObjectInfo, error) {
	info, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		var resp minio.ErrorResponse
		if errors.As(err, &resp) && resp.Code == "NoSuchKey" {
			return nil, ErrObjectNotFound
		}
		return nil, fmt.Errorf("stat object: %w", err)
	}
	return &ObjectInfo{Size: info.Size, ContentType: info.ContentType}, nil
}

func (s *MinioStore) Remove(ctx context.Context, key string) error {
	if err := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("remove object: %w", err)
	}
	return nil
}
