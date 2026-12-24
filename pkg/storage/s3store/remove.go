package s3store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/metap-org/metap/pkg/storage"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/google/uuid"
)

var _ storage.TenantRemover = (*S3ObjectStore)(nil)

// StoredTenants implements storage.TenantRemover. Other names at the top of the bucket are left out.
func (s *S3ObjectStore) StoredTenants(ctx context.Context) ([]uuid.UUID, error) {
	found := map[uuid.UUID]struct{}{}
	add := func(key string) {
		name, _, _ := strings.Cut(key, "/")
		id, err := uuid.Parse(name)
		if err == nil && id != uuid.Nil && id.String() == name {
			found[id] = struct{}{}
		}
	}
	pages := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket), Delimiter: aws.String("/"),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing the tenants of a bucket: %w", err)
		}
		for _, prefix := range page.CommonPrefixes {
			add(aws.ToString(prefix.Prefix))
		}
	}
	err := s.eachUpload(ctx, "", func(key, _ string) error {
		add(key)
		return nil
	})
	if err != nil {
		return nil, err
	}
	tenants := make([]uuid.UUID, 0, len(found))
	for id := range found {
		tenants = append(tenants, id)
	}
	slices.SortFunc(
		tenants,
		func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) },
	)
	return tenants, nil
}

// DeleteTenant implements storage.TenantRemover.
func (s *S3ObjectStore) DeleteTenant(ctx context.Context, tenantID uuid.UUID) (int, error) {
	if tenantID == uuid.Nil {
		return 0, errors.New(
			"refusing to delete the objects of no tenant, which all tenants may share",
		)
	}
	prefix := tenantID.String() + "/"
	removed := 0
	pages := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket), Prefix: aws.String(prefix),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return removed, fmt.Errorf("listing the objects of a tenant: %w", err)
		}
		keys := make([]types.ObjectIdentifier, 0, len(page.Contents))
		for _, object := range page.Contents {
			// A server that does not know Prefix would name the objects of everybody.
			if !strings.HasPrefix(aws.ToString(object.Key), prefix) {
				return removed, fmt.Errorf(
					"the storage listed %q under %q",
					aws.ToString(object.Key),
					prefix,
				)
			}
			keys = append(keys, types.ObjectIdentifier{Key: object.Key})
		}
		if err := s.deleteKeys(ctx, keys); err != nil {
			return removed, err
		}
		removed += len(keys)
	}
	return removed, s.eachUpload(ctx, prefix, func(key, uploadID string) error {
		_, err := s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
			Bucket: aws.String(s.bucket), Key: aws.String(key), UploadId: aws.String(uploadID),
		})
		if err != nil && !isNoUpload(err) {
			return fmt.Errorf("aborting an upload of a tenant: %w", err)
		}
		return nil
	})
}

// deleteKeys deletes one page of keys, which has at most the 1000 that one request may name.
func (s *S3ObjectStore) deleteKeys(ctx context.Context, keys []types.ObjectIdentifier) error {
	if len(keys) == 0 {
		return nil
	}
	out, err := s.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(s.bucket),
		Delete: &types.Delete{Objects: keys, Quiet: aws.Bool(true)},
	})
	if err != nil {
		return fmt.Errorf("deleting the objects of a tenant: %w", err)
	}
	if len(out.Errors) > 0 {
		first := out.Errors[0]
		return fmt.Errorf(
			"deleting the objects of a tenant: %d of %d stay, such as %q: %s",
			len(out.Errors), len(keys), aws.ToString(first.Key), aws.ToString(first.Message),
		)
	}
	return nil
}

// eachUpload calls do for each unfinished upload in parts whose key starts with prefix.
func (s *S3ObjectStore) eachUpload(
	ctx context.Context,
	prefix string,
	do func(key, uploadID string) error,
) error {
	input := &s3.ListMultipartUploadsInput{Bucket: aws.String(s.bucket)}
	if prefix != "" {
		input.Prefix = aws.String(prefix)
	}
	for {
		page, err := s.client.ListMultipartUploads(ctx, input)
		if err != nil {
			return fmt.Errorf("listing unfinished uploads: %w", err)
		}
		for _, upload := range page.Uploads {
			key := aws.ToString(upload.Key)
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			if err := do(key, aws.ToString(upload.UploadId)); err != nil {
				return err
			}
		}
		if !aws.ToBool(page.IsTruncated) || aws.ToString(page.NextKeyMarker) == "" {
			return nil
		}
		input.KeyMarker, input.UploadIdMarker = page.NextKeyMarker, page.NextUploadIdMarker
	}
}
