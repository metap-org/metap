package s3store

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeS3 is a path-style S3 endpoint keeping objects in memory: just enough of PUT, GET, HEAD and
// DELETE for the store, so the tests need no S3 server.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	types   map[string]string
	// huge, when set, is a key answered with a Content-Length over MaxGetBytes and no body.
	huge string
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.URL.Path
	if f.huge != "" && strings.HasSuffix(key, f.huge) && r.Method == http.MethodGet {
		w.Header().Set("Content-Length", strconv.Itoa(MaxGetBytes+1))
		w.WriteHeader(http.StatusOK)
		return
	}
	switch r.Method {
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		f.objects[key] = body
		f.types[key] = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusOK)
	case http.MethodGet, http.MethodHead:
		body, ok := f.objects[key]
		if !ok {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(
					`<?xml version="1.0"?><Error><Code>NoSuchKey</Code><Message>none</Message></Error>`,
				))
			}
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method == http.MethodGet {
			_, _ = w.Write(body)
		}
	case http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func newStore(t *testing.T) (*S3ObjectStore, *fakeS3) {
	t.Helper()
	fake := &fakeS3{objects: map[string][]byte{}, types: map[string]string{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	store, err := NewS3ObjectStore(context.Background(), S3ObjectStoreConfig{
		EndpointURL:    srv.URL,
		Region:         "us-east-1",
		AccessKey:      "k",
		SecretKey:      "s",
		Bucket:         "b",
		ForcePathStyle: true,
	})
	require.NoError(t, err)
	return store, fake
}

func TestPutGetExistsDelete(t *testing.T) {
	store, fake := newStore(t)
	ctx := context.Background()
	tenant := uuid.New()

	require.NoError(t, store.Put(ctx, tenant, "a/b.txt", []byte("hello"), "text/plain"))
	assert.Contains(t, fake.objects, "/b/"+tenant.String()+"/a/b.txt")

	data, found, err := store.Get(ctx, tenant, "a/b.txt")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "hello", string(data))

	ok, err := store.Exists(ctx, tenant, "a/b.txt")
	require.NoError(t, err)
	assert.True(t, ok)

	require.NoError(t, store.Delete(ctx, tenant, "a/b.txt"))
	ok, err = store.Exists(ctx, tenant, "a/b.txt")
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestGetMissingIsNotAnError(t *testing.T) {
	store, _ := newStore(t)
	data, found, err := store.Get(context.Background(), uuid.New(), "nope")
	require.NoError(t, err)
	assert.False(t, found)
	assert.Nil(t, data)
}

func TestOtherTenantCannotReadAnObject(t *testing.T) {
	store, _ := newStore(t)
	ctx := context.Background()
	owner, other := uuid.New(), uuid.New()
	require.NoError(t, store.Put(ctx, owner, "secret", []byte("x"), ""))

	_, found, err := store.Get(ctx, other, "secret")
	require.NoError(t, err)
	assert.False(t, found)
}

func TestBadKeysAreRefusedBeforeTheBackend(t *testing.T) {
	store, fake := newStore(t)
	ctx := context.Background()
	for _, key := range []string{"", "/abs", "../escape", "a/../b"} {
		require.Error(t, store.Put(ctx, uuid.New(), key, []byte("x"), ""), key)
	}
	assert.Empty(t, fake.objects)
}

func TestGetRefusesAnObjectOverTheLimit(t *testing.T) {
	store, fake := newStore(t)
	fake.huge = "big"
	_, found, err := store.Get(context.Background(), uuid.New(), "big")
	require.Error(t, err)
	assert.False(t, found)
	assert.Contains(t, err.Error(), "limit")
}
