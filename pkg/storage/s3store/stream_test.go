package s3store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/storage"
)

// fakeParts adds uploads in parts to fakeS3.
type fakeParts struct {
	fakeS3
	uploads sync.Mutex
	parts   map[string]map[int][]byte
}

func (f *fakeParts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	id := query.Get("uploadId")
	if !query.Has("uploads") && id == "" {
		f.fakeS3.ServeHTTP(w, r)
		return
	}
	f.uploads.Lock()
	defer f.uploads.Unlock()
	w.Header().Set("Content-Type", "application/xml")
	parts, known := f.parts[id]
	if id != "" && !known {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "<Error><Code>NoSuchUpload</Code></Error>")
		return
	}
	numbers := func() []int {
		var out []int
		for number := range parts {
			out = append(out, number)
		}
		slices.Sort(out)
		return out
	}
	switch {
	case r.Method == http.MethodPost && id == "":
		id = uuid.NewString()
		f.parts[id] = map[int][]byte{}
		_, _ = fmt.Fprintf(
			w,
			"<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>",
			id,
		)
	case r.Method == http.MethodPut:
		number, _ := strconv.Atoi(query.Get("partNumber"))
		parts[number], _ = io.ReadAll(r.Body)
		w.Header().Set("ETag", strconv.Quote(strconv.Itoa(number)))
	case r.Method == http.MethodGet:
		_, _ = io.WriteString(w, "<ListPartsResult>")
		for _, number := range numbers() {
			_, _ = fmt.Fprintf(
				w,
				"<Part><PartNumber>%d</PartNumber><ETag>%d</ETag><Size>%d</Size></Part>",
				number,
				number,
				len(parts[number]),
			)
		}
		_, _ = io.WriteString(w, "</ListPartsResult>")
	case r.Method == http.MethodPost:
		var whole []byte
		for _, number := range numbers() {
			whole = append(whole, parts[number]...)
		}
		f.objects[r.URL.Path] = whole
		delete(f.parts, id)
		_, _ = io.WriteString(w, "<CompleteMultipartUploadResult/>")
	case r.Method == http.MethodDelete:
		delete(f.parts, id)
		w.WriteHeader(http.StatusNoContent)
	}
}

func storeAt(t *testing.T, endpoint, key, secret string) *S3ObjectStore {
	t.Helper()
	store, err := NewS3ObjectStore(context.Background(), S3ObjectStoreConfig{
		EndpointURL: endpoint, Region: "us-east-1", AccessKey: key, SecretKey: secret,
		Bucket: "test-" + uuid.NewString(), ForcePathStyle: true,
	})
	require.NoError(t, err)
	return store
}

func TestStreamsAndParts(t *testing.T) {
	fake := &fakeParts{
		fakeS3: fakeS3{objects: map[string][]byte{}, types: map[string]string{}},
		parts:  map[string]map[int][]byte{},
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	checkStreamsAndParts(t, storeAt(t, server.URL, "k", "s"))
	require.Empty(t, fake.parts, "every upload was finished or aborted")
}

// Like TestLinksOnARealServer.
func TestStreamsAndPartsOnARealServer(t *testing.T) {
	endpoint := os.Getenv("S3_TEST_ENDPOINT")
	if endpoint == "" {
		t.Skip("S3_TEST_ENDPOINT is not set")
	}
	store := storeAt(t, endpoint, os.Getenv("S3_TEST_ACCESS_KEY"), os.Getenv("S3_TEST_SECRET_KEY"))
	require.NoError(t, store.EnsureBucket(context.Background()))
	checkStreamsAndParts(t, store)
}

func checkStreamsAndParts(t *testing.T, store *S3ObjectStore) {
	t.Helper()
	ctx, tenant := context.Background(), uuid.New()
	read := func(key string) []byte {
		body, size, found, err := store.Open(ctx, tenant, key)
		require.NoError(t, err)
		require.True(t, found, key)
		data, err := io.ReadAll(body)
		require.NoError(t, err)
		require.NoError(t, body.Close())
		require.EqualValues(t, len(data), size)
		return data
	}
	content := func(size int) []byte { return bytes.Repeat([]byte("0123456"), size/7+1)[:size] }

	_, _, found, err := store.Open(ctx, tenant, "nothing")
	require.NoError(t, err)
	require.False(t, found)

	for _, size := range []int{0, 5, streamPartBytes - 1, streamPartBytes, streamPartBytes + 5, 2 * streamPartBytes} {
		key := strconv.Itoa(size)
		// Less at a time than asked for, as a network does.
		body := iotest.DataErrReader(iotest.HalfReader(bytes.NewReader(content(size))))
		require.NoError(t, store.PutStream(ctx, tenant, key, body, "text/plain"))
		require.True(t, bytes.Equal(content(size), read(key)), key)
	}

	broken := errors.New("broken")
	for _, size := range []int{5, streamPartBytes + 5} {
		body := io.MultiReader(bytes.NewReader(content(size)), iotest.ErrReader(broken))
		require.ErrorIs(t, store.PutStream(ctx, tenant, "5", body, "text/plain"), broken)
	}
	require.Equal(t, content(5), read("5"), "a stream that breaks changes nothing")

	put := func(link string, body []byte) int {
		request, err := http.NewRequestWithContext(ctx, http.MethodPut, link, bytes.NewReader(body))
		require.NoError(t, err)
		answer, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		require.NoError(t, answer.Body.Close())
		return answer.StatusCode
	}
	upload, err := store.StartParts(ctx, tenant, "parts", "image/png")
	require.NoError(t, err)
	whole := content(storage.MinPartBytes + 3)
	link := func(number int32, size int64) string {
		out, err := store.PartURL(ctx, tenant, "parts", storage.Part{
			UploadID: upload, Number: number, Size: size, Lifetime: time.Minute,
		})
		require.NoError(t, err)
		return out
	}
	finish := func() error {
		return store.FinishParts(ctx, tenant, "parts", upload, int64(len(whole)))
	}
	require.ErrorIs(t, finish(), storage.ErrPartsMissing)
	// The last one first, and one of them twice.
	require.Equal(t, http.StatusOK, put(link(2, 3), whole[storage.MinPartBytes:]))
	require.ErrorIs(t, finish(), storage.ErrPartsMissing)
	for range 2 {
		require.Equal(
			t,
			http.StatusOK,
			put(link(1, storage.MinPartBytes), whole[:storage.MinPartBytes]),
		)
	}
	require.NoError(t, finish())
	require.True(t, bytes.Equal(whole, read("parts")))
	require.ErrorIs(t, finish(), storage.ErrNoUpload)
	require.NoError(t, store.AbortParts(ctx, tenant, "parts", upload))

	upload, err = store.StartParts(ctx, tenant, "aborted", "image/png")
	require.NoError(t, err)
	require.NoError(t, store.AbortParts(ctx, tenant, "aborted", upload))
	require.ErrorIs(t, store.FinishParts(ctx, tenant, "aborted", upload, 1), storage.ErrNoUpload)
}

func TestALinkForAPartNamesItsSize(t *testing.T) {
	store, _ := newStore(t)
	ctx, tenant := context.Background(), uuid.New()
	part := storage.Part{UploadID: "u", Number: 1, Size: 5, Lifetime: time.Minute}
	link, err := store.PartURL(ctx, tenant, "a.png", part)
	require.NoError(t, err)
	u, err := url.Parse(link)
	require.NoError(t, err)
	require.Equal(t, "content-length;host", u.Query().Get("X-Amz-SignedHeaders"))
	require.NotContains(t, strings.ToLower(link), "checksum")

	_, err = store.PartURL(ctx, tenant, "../x", part)
	require.Error(t, err)
	part.Number = 0
	_, err = store.PartURL(ctx, tenant, "a.png", part)
	require.Error(t, err)
}
