package main

// Where proof-of-need files are kept when they are not in the database (docs/evidence.md).
//
//	EVIDENCE_STORE=s3          keep new documents in an S3 bucket (unset or "db": in Postgres, as before)
//	EVIDENCE_S3_BUCKET         the bucket (required with s3). It should be private, with Block Public Access on and default encryption on.
//	EVIDENCE_S3_PREFIX         key prefix, default "evidence/"; the API's AWS role needs s3:PutObject, GetObject and DeleteObject on it
//	EVIDENCE_S3_REGION         optional; otherwise the AWS default for this server
//
// The object is the file already sealed with the vault key (the same AES-GCM as in the database, bound to its id and case), so the bucket holds only
// ciphertext and an exposed bucket would not expose a document.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type evidenceObjects interface {
	Put(ctx context.Context, key string, data []byte) error
	Get(ctx context.Context, key string) ([]byte, error)
	Delete(ctx context.Context, key string) error
}

type s3Objects struct {
	client *s3.Client
	bucket string
}

func evidenceObjectsFromEnv(getenv func(string) string) (evidenceObjects, string, error) {
	switch v := strings.ToLower(strings.TrimSpace(getenv("EVIDENCE_STORE"))); v {
	case "", "db":
		return nil, "", nil
	case "s3":
		bucket := strings.TrimSpace(getenv("EVIDENCE_S3_BUCKET"))
		if bucket == "" {
			return nil, "", errors.New("EVIDENCE_STORE=s3 needs EVIDENCE_S3_BUCKET")
		}
		prefix := strings.TrimSpace(getenv("EVIDENCE_S3_PREFIX"))
		if prefix == "" {
			prefix = "evidence/"
		}
		if strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "..") || !strings.HasSuffix(prefix, "/") {
			return nil, "", errors.New("EVIDENCE_S3_PREFIX must be like evidence/ : no leading slash, no .., ending in a slash")
		}
		var opts []func(*awsconfig.LoadOptions) error
		if r := strings.TrimSpace(getenv("EVIDENCE_S3_REGION")); r != "" {
			opts = append(opts, awsconfig.WithRegion(r))
		}
		cfg, err := awsconfig.LoadDefaultConfig(context.Background(), opts...)
		if err != nil {
			return nil, "", fmt.Errorf("EVIDENCE_STORE=s3: %w", err)
		}
		o := &s3Objects{client: s3.NewFromConfig(cfg), bucket: bucket}
		// A wrong bucket or a missing permission should be loud at start, but must not stop the API: uploads then fail with their own error.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := o.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)}); err != nil {
			log.Printf("api: WARNING: the evidence bucket %q cannot be reached (%v): uploads will fail until it can", bucket, err)
		}
		return o, prefix, nil
	default:
		return nil, "", fmt.Errorf("EVIDENCE_STORE must be db or s3, not %q", v)
	}
}

func (s *s3Objects) Put(ctx context.Context, key string, data []byte) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key), Body: bytes.NewReader(data), ContentType: aws.String("application/octet-stream")})
	return err
}

func (s *s3Objects) Get(ctx context.Context, key string) ([]byte, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		return nil, err
	}
	defer out.Body.Close()
	return io.ReadAll(io.LimitReader(out.Body, evidenceMaxBytes+1024))
}

func (s *s3Objects) Delete(ctx context.Context, key string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	return err
}
