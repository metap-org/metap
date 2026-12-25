// Package s3store is the S3-compatible storage.ObjectStore (AWS S3, SeaweedFS, MinIO). It lives
// apart from package storage so importing the ObjectStore interface never links the AWS SDK.
package s3store

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/metap-org/metap/pkg/storage"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsv2config "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/google/uuid"
)

type S3ObjectStoreConfig struct {
	// EndpointURL e.g. "http://localhost:8333" for a local SeaweedFS S3 gateway. Real AWS S3
	// leaves this empty and lets the SDK resolve the standard AWS endpoint for Region.
	EndpointURL string
	// PublicEndpointURL is the same storage as browsers reach it, for links (storage.Linker), when that is
	// another address, e.g. http://localhost:8333 for a service that itself uses http://seaweedfs:8333.
	// "" = EndpointURL.
	PublicEndpointURL string
	// Region: every self-hosted S3-compatible server under consideration ignores the region
	// value itself but the SDK still requires one.
	Region string
	// AccessKey and SecretKey: with both empty the SDK looks for credentials where AWS puts them, such as the
	// identity of the pod. A link then ends with those credentials, even if its own lifetime is longer.
	AccessKey string
	SecretKey string
	Bucket    string
	// ForcePathStyle: SeaweedFS (and most self-hosted S3-compatible servers) need path-style
	// addressing (http://host/bucket/key) rather than virtual-hosted-style DNS. true for
	// SeaweedFS.
	ForcePathStyle bool
}

// S3ObjectStore is ObjectStore over the S3 HTTP API — works unmodified against SeaweedFS and any
// other S3-API-compatible server by changing S3ObjectStoreConfig alone.
type S3ObjectStore struct {
	client *s3.Client
	signer *s3.PresignClient
	bucket string
}

func NewS3ObjectStore(ctx context.Context, cfg S3ObjectStoreConfig) (*S3ObjectStore, error) {
	options := []func(*awsv2config.LoadOptions) error{awsv2config.WithRegion(cfg.Region)}
	if cfg.AccessKey != "" || cfg.SecretKey != "" {
		options = append(options, awsv2config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, ""),
		))
	}
	awsCfg, err := awsv2config.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("loading AWS SDK config: %w", err)
	}
	client := func(endpoint string) *s3.Client {
		return s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			if endpoint != "" {
				o.BaseEndpoint = aws.String(endpoint)
			}
			o.UsePathStyle = cfg.ForcePathStyle
			// A browser does not send the checksum the SDK would sign into an upload link, and not every
			// S3-compatible server knows it.
			o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
			o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		})
	}
	return &S3ObjectStore{
		client: client(cfg.EndpointURL),
		signer: s3.NewPresignClient(client(cmp.Or(cfg.PublicEndpointURL, cfg.EndpointURL))),
		bucket: cfg.Bucket,
	}, nil
}

func isNotFound(err error) bool {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchKey", "NotFound":
			return true
		}
	}
	return false
}

func (s *S3ObjectStore) Put(
	ctx context.Context,
	tenantID uuid.UUID,
	key string,
	data []byte,
	contentType string,
) error {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return err
	}
	input := &s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(scoped),
		Body:   bytes.NewReader(data),
	}
	if contentType != "" {
		input.ContentType = aws.String(contentType)
	}
	_, err = s.client.PutObject(ctx, input)
	return err
}

// MaxGetBytes bounds Get, which returns the whole object in memory. A caller that needs larger
// objects needs a streaming API, not a bigger limit.
const MaxGetBytes = 256 << 20

func (s *S3ObjectStore) Get(
	ctx context.Context,
	tenantID uuid.UUID,
	key string,
) ([]byte, bool, error) {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return nil, false, err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(scoped),
	})
	if isNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer out.Body.Close()
	if out.ContentLength != nil && *out.ContentLength > MaxGetBytes {
		return nil, false, fmt.Errorf(
			"object %q is %d bytes, over the %d byte limit for a whole-object read",
			key,
			*out.ContentLength,
			int64(MaxGetBytes),
		)
	}
	data, err := io.ReadAll(io.LimitReader(out.Body, MaxGetBytes+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > MaxGetBytes {
		return nil, false, fmt.Errorf(
			"object %q is over the %d byte limit for a whole-object read",
			key,
			int64(MaxGetBytes),
		)
	}
	return data, true, nil
}

func (s *S3ObjectStore) Delete(ctx context.Context, tenantID uuid.UUID, key string) error {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return err
	}
	_, err = s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(scoped),
	})
	return err
}

func (s *S3ObjectStore) Exists(ctx context.Context, tenantID uuid.UUID, key string) (bool, error) {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return false, err
	}
	_, err = s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(scoped),
	})
	if isNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

var (
	_ storage.ObjectStore = (*S3ObjectStore)(nil)
	_ storage.Linker      = (*S3ObjectStore)(nil)
)

// EnsureBucket creates the bucket when it is missing: for development and tests, where nobody else does.
func (s *S3ObjectStore) EnsureBucket(ctx context.Context) error {
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.bucket)})
	var response *awshttp.ResponseError
	if err == nil || !errors.As(err, &response) ||
		response.HTTPStatusCode() != http.StatusNotFound {
		return err
	}
	_, err = s.client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(s.bucket)})
	return err
}

// Ping asks whether the bucket answers, for app.Options.Dependencies.
func (s *S3ObjectStore) Ping(ctx context.Context) error {
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.bucket)})
	return err
}

// UploadURL implements storage.Linker.
func (s *S3ObjectStore) UploadURL(
	ctx context.Context,
	tenantID uuid.UUID,
	key string,
	upload storage.Upload,
) (string, error) {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return "", err
	}
	if upload.Size <= 0 || upload.ContentType == "" || upload.Lifetime <= 0 {
		return "", errors.New("an upload link needs a size, a content type and a lifetime")
	}
	request, err := s.signer.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(scoped),
		ContentLength: aws.Int64(upload.Size),
		ContentType:   aws.String(upload.ContentType),
	}, s3.WithPresignExpires(upload.Lifetime))
	if err != nil {
		return "", fmt.Errorf("signing an upload link: %w", err)
	}
	return request.URL, nil
}

// DownloadURL implements storage.Linker.
func (s *S3ObjectStore) DownloadURL(
	ctx context.Context,
	tenantID uuid.UUID,
	key, filename string,
	lifetime time.Duration,
) (string, error) {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return "", err
	}
	if lifetime <= 0 {
		return "", errors.New("a download link needs a lifetime")
	}
	input := &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(scoped),
	}
	if filename != "" {
		input.ResponseContentDisposition = aws.String(
			mime.FormatMediaType("attachment", map[string]string{"filename": filename}),
		)
	}
	request, err := s.signer.PresignGetObject(ctx, input, s3.WithPresignExpires(lifetime))
	if err != nil {
		return "", fmt.Errorf("signing a download link: %w", err)
	}
	return request.URL, nil
}
