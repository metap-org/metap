// Package storage is object storage — a swappable interface. Same shape as Cache / a secret store:
// one interface, callers hold an ObjectStore, never the concrete type.
// ObjectStore deliberately doesn't expose S3 concepts (buckets, ETags, versioning, multipart) —
// a plain key/bytes blob store, the smallest shape that still fits every backend under
// consideration.
// Security-first, not caller discipline: every method takes tenantID as a mandatory first
// parameter. S3ObjectStore turns (tenantID, key) into the real S3 key (tenantID/key) internally —
// a caller can never construct a request that reads/writes another tenant's objects, and
// validateKey rejects a key shaped to escape its own tenant prefix before it ever reaches the
// backend.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

// ObjectStore is the swappable interface — S3ObjectStore is the only impl today.
type ObjectStore interface {
	// Put overwrites whatever was already at key, if anything — "last write wins", same as a
	// plain S3 PUT.
	Put(ctx context.Context, tenantID uuid.UUID, key string, data []byte, contentType string) error
	// Get returns (nil, false, nil) for "no object at this key" — a normal, expected outcome,
	// never mixed into the error return.
	Get(ctx context.Context, tenantID uuid.UUID, key string) ([]byte, bool, error)
	// Delete on a key that doesn't exist is not an error — matches S3's own idempotent DELETE.
	Delete(ctx context.Context, tenantID uuid.UUID, key string) error
	Exists(ctx context.Context, tenantID uuid.UUID, key string) (bool, error)
}

// Linker makes links with which a browser reads or writes one object straight from the storage, without a
// login and without the bytes passing through the service. Not every ObjectStore can, so it is an interface
// of its own.
//
// Whoever has a link can use it until it ends. Check the caller's rights before you make one, and keep
// lifetime short.
type Linker interface {
	// UploadURL accepts one PUT of exactly size bytes with this Content-Type. It replaces an object that
	// is already at key.
	UploadURL(ctx context.Context, tenantID uuid.UUID, key string, upload Upload) (string, error)
	// DownloadURL reads the object at key. With a filename the browser saves it under that name, "" shows it.
	DownloadURL(
		ctx context.Context,
		tenantID uuid.UUID,
		key, filename string,
		lifetime time.Duration,
	) (string, error)
}

// Upload is what an upload link accepts.
type Upload struct {
	Size        int64
	ContentType string
	Lifetime    time.Duration
}

// Streamer reads and writes objects that are too large to be held in memory. Not every ObjectStore can, so it
// is an interface of its own.
type Streamer interface {
	// Open returns the object at key and its size. The caller closes the body. found is false, without an
	// error, when there is no object.
	Open(
		ctx context.Context,
		tenantID uuid.UUID,
		key string,
	) (body io.ReadCloser, size int64, found bool, err error)
	// PutStream stores what body has until its end. When body fails, nothing is stored and an object that
	// was at key stays.
	PutStream(
		ctx context.Context,
		tenantID uuid.UUID,
		key string,
		body io.Reader,
		contentType string,
	) error
}

// PartsLinker takes one large object from a browser in parts, so that a part that fails can be sent again
// alone. StartParts names the upload, PartURL makes a link for each part, and FinishParts puts them together:
// only then is there an object. Each part but the last needs MinPartBytes.
//
// An upload that is never finished keeps its parts, which cost storage. Call AbortParts for it, or let the
// bucket remove old ones with a lifecycle rule.
type PartsLinker interface {
	StartParts(
		ctx context.Context,
		tenantID uuid.UUID,
		key, contentType string,
	) (uploadID string, err error)
	PartURL(ctx context.Context, tenantID uuid.UUID, key string, part Part) (string, error)
	// FinishParts returns ErrPartsMissing when the parts that arrived do not have size bytes together, and
	// ErrNoUpload when the upload was finished or aborted before.
	FinishParts(ctx context.Context, tenantID uuid.UUID, key, uploadID string, size int64) error
	// AbortParts on an upload that does not exist is not an error.
	AbortParts(ctx context.Context, tenantID uuid.UUID, key, uploadID string) error
}

// TenantRemover finds and removes everything that tenants stored, for tenants that were deleted. It cannot be
// undone, and it does not ask who the tenant is: the caller does.
type TenantRemover interface {
	// StoredTenants lists the tenants that have an object or an unfinished upload. uuid.Nil is never in it.
	// It may name a tenant that has nothing any more: SeaweedFS keeps the empty folders.
	StoredTenants(ctx context.Context) ([]uuid.UUID, error)
	// DeleteTenant removes all of a tenant and returns how many objects it had. After a failure call it again.
	// uuid.Nil is refused.
	DeleteTenant(ctx context.Context, tenantID uuid.UUID) (objects int, err error)
}

// Part is what a link of PartsLinker accepts: one PUT of exactly Size bytes.
type Part struct {
	UploadID string
	// Number starts at 1 and goes to MaxParts.
	Number   int32
	Size     int64
	Lifetime time.Duration
}

// The limits of S3.
const (
	MinPartBytes = 5 << 20
	MaxParts     = 10_000
)

var (
	ErrPartsMissing = errors.New("not all parts of the upload have arrived")
	ErrNoUpload     = errors.New("there is no such upload")
)

// validateKey rejects a key shaped to misbehave once prefixed with a tenant id — ".."/"."  path
// segments, a leading '/', empty, over S3's own 1024-byte key limit, or a control character.
func validateKey(key string) error {
	if key == "" {
		return errors.New("object key must not be empty")
	}
	if len(key) > 1024 {
		return errors.New("object key must be at most 1024 bytes")
	}
	if strings.HasPrefix(key, "/") {
		return errors.New("object key must not start with '/'")
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == ".." || segment == "." {
			return errors.New("object key must not contain '.' or '..' path segments")
		}
	}
	for _, r := range key {
		if unicode.IsControl(r) {
			return errors.New("object key must not contain control characters")
		}
	}
	return nil
}

// ScopedKey validates key and prefixes it with the tenant id, so one tenant can never address
// another tenant's objects. Every ObjectStore implementation must store objects under it.
func ScopedKey(tenantID uuid.UUID, key string) (string, error) {
	if err := validateKey(key); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/%s", tenantID, key), nil
}
