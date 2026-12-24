package s3store

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/metap-org/metap/pkg/storage"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/google/uuid"
)

var (
	_ storage.Streamer    = (*S3ObjectStore)(nil)
	_ storage.PartsLinker = (*S3ObjectStore)(nil)
)

// streamPartBytes is how much of a stream PutStream holds in memory.
const streamPartBytes = 8 << 20

// Open implements storage.Streamer.
func (s *S3ObjectStore) Open(
	ctx context.Context,
	tenantID uuid.UUID,
	key string,
) (io.ReadCloser, int64, bool, error) {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return nil, 0, false, err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(scoped),
	})
	if isNotFound(err) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	return out.Body, aws.ToInt64(out.ContentLength), true, nil
}

// PutStream implements storage.Streamer. A short stream is one plain PUT, a longer one is stored in parts.
func (s *S3ObjectStore) PutStream(
	ctx context.Context,
	tenantID uuid.UUID,
	key string,
	body io.Reader,
	contentType string,
) error {
	buffer := make([]byte, streamPartBytes)
	read, err := io.ReadFull(body, buffer)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return s.Put(ctx, tenantID, key, buffer[:read], contentType)
	}
	if err != nil {
		return err
	}
	uploadID, err := s.StartParts(ctx, tenantID, key, contentType)
	if err != nil {
		return err
	}
	if err := s.putParts(ctx, tenantID, key, uploadID, buffer, body); err != nil {
		// Also when ctx has ended, or the parts would stay.
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return errors.Join(err, s.AbortParts(clean, tenantID, key, uploadID))
	}
	return nil
}

// putParts sends buffer, which is full, and then the rest of body.
func (s *S3ObjectStore) putParts(
	ctx context.Context,
	tenantID uuid.UUID,
	key, uploadID string,
	buffer []byte,
	body io.Reader,
) error {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return err
	}
	var parts []types.CompletedPart
	for last := false; ; {
		number := aws.Int32(int32(len(parts) + 1))
		if *number > storage.MaxParts {
			return fmt.Errorf(
				"the stream for %q is over %d bytes",
				key,
				int64(storage.MaxParts)*streamPartBytes,
			)
		}
		sent, err := s.client.UploadPart(ctx, &s3.UploadPartInput{
			Bucket: aws.String(s.bucket), Key: aws.String(scoped), UploadId: aws.String(uploadID),
			PartNumber: number, Body: bytes.NewReader(buffer),
		})
		if err != nil {
			return err
		}
		parts = append(parts, types.CompletedPart{ETag: sent.ETag, PartNumber: number})
		if last {
			break
		}
		read, err := io.ReadFull(body, buffer)
		if errors.Is(err, io.EOF) {
			break
		}
		if last = errors.Is(err, io.ErrUnexpectedEOF); err != nil && !last {
			return err
		}
		buffer = buffer[:read]
	}
	return s.complete(ctx, scoped, uploadID, parts)
}

func (s *S3ObjectStore) complete(
	ctx context.Context,
	scoped, uploadID string,
	parts []types.CompletedPart,
) error {
	_, err := s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: aws.String(s.bucket), Key: aws.String(scoped), UploadId: aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
	})
	return err
}

// StartParts implements storage.PartsLinker.
func (s *S3ObjectStore) StartParts(
	ctx context.Context,
	tenantID uuid.UUID,
	key, contentType string,
) (string, error) {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return "", err
	}
	input := &s3.CreateMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(scoped)}
	if contentType != "" {
		input.ContentType = aws.String(contentType)
	}
	out, err := s.client.CreateMultipartUpload(ctx, input)
	if err != nil {
		return "", fmt.Errorf("starting an upload in parts: %w", err)
	}
	return aws.ToString(out.UploadId), nil
}

// PartURL implements storage.PartsLinker.
func (s *S3ObjectStore) PartURL(
	ctx context.Context,
	tenantID uuid.UUID,
	key string,
	part storage.Part,
) (string, error) {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return "", err
	}
	if part.UploadID == "" || part.Number < 1 || part.Number > storage.MaxParts || part.Size <= 0 ||
		part.Lifetime <= 0 {
		return "", errors.New("a link for a part needs an upload, a number, a size and a lifetime")
	}
	request, err := s.signer.PresignUploadPart(ctx, &s3.UploadPartInput{
		Bucket: aws.String(s.bucket), Key: aws.String(scoped), UploadId: aws.String(part.UploadID),
		PartNumber: aws.Int32(part.Number), ContentLength: aws.Int64(part.Size),
	}, s3.WithPresignExpires(part.Lifetime))
	if err != nil {
		return "", fmt.Errorf("signing a link for a part: %w", err)
	}
	return request.URL, nil
}

// FinishParts implements storage.PartsLinker. It asks the storage which parts arrived, so the browser does not
// have to read the ETag of its answers, which a bucket hides without a CORS rule for it.
func (s *S3ObjectStore) FinishParts(
	ctx context.Context,
	tenantID uuid.UUID,
	key, uploadID string,
	size int64,
) error {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return err
	}
	var parts []types.CompletedPart
	arrived := int64(0)
	pages := s3.NewListPartsPaginator(s.client, &s3.ListPartsInput{
		Bucket: aws.String(s.bucket), Key: aws.String(scoped), UploadId: aws.String(uploadID),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if isNoUpload(err) {
			return storage.ErrNoUpload
		}
		if err != nil {
			return fmt.Errorf("listing the parts of an upload: %w", err)
		}
		for _, part := range page.Parts {
			parts = append(parts, types.CompletedPart{ETag: part.ETag, PartNumber: part.PartNumber})
			arrived += aws.ToInt64(part.Size)
		}
	}
	if len(parts) == 0 || arrived != size {
		return storage.ErrPartsMissing
	}
	slices.SortFunc(parts, func(a, b types.CompletedPart) int {
		return cmp.Compare(aws.ToInt32(a.PartNumber), aws.ToInt32(b.PartNumber))
	})
	if err := s.complete(ctx, scoped, uploadID, parts); err != nil {
		if isNoUpload(err) {
			return storage.ErrNoUpload
		}
		return fmt.Errorf("finishing an upload in parts: %w", err)
	}
	return nil
}

// AbortParts implements storage.PartsLinker.
func (s *S3ObjectStore) AbortParts(
	ctx context.Context,
	tenantID uuid.UUID,
	key, uploadID string,
) error {
	scoped, err := storage.ScopedKey(tenantID, key)
	if err != nil {
		return err
	}
	_, err = s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket: aws.String(s.bucket), Key: aws.String(scoped), UploadId: aws.String(uploadID),
	})
	if isNoUpload(err) {
		return nil
	}
	return err
}

func isNoUpload(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) &&
		(apiErr.ErrorCode() == "NoSuchUpload" || apiErr.ErrorCode() == "NotFound")
}
