package s3store

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/metap-org/metap/pkg/storage"
)

// listingS3 is an S3 endpoint with keys and unfinished uploads, and pages of two.
type listingS3 struct {
	keys    []string
	uploads []string
	// ignoresPrefix lists everything whatever is asked for. keeps is a key it does not delete.
	ignoresPrefix bool
	keeps         string
}

func (f *listingS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	prefix := query.Get("prefix")
	if f.ignoresPrefix {
		prefix = ""
	}
	var out strings.Builder
	switch {
	case r.Method == http.MethodGet && query.Get("list-type") == "2":
		seen, prefixes, contents := 0, "", ""
		last := query.Get("continuation-token")
		truncated := false
		for _, key := range slices.Sorted(slices.Values(f.keys)) {
			if !strings.HasPrefix(key, prefix) || key <= query.Get("continuation-token") {
				continue
			}
			group := ""
			if query.Get("delimiter") == "/" {
				if name, _, found := strings.Cut(key, "/"); found {
					group = name + "/"
				}
			}
			if group != "" && strings.HasPrefix(last, group) {
				last = key
				continue
			}
			if seen == 2 {
				truncated = true
				break
			}
			seen, last = seen+1, key
			if group != "" {
				prefixes += "<CommonPrefixes><Prefix>" + group + "</Prefix></CommonPrefixes>"
			} else {
				contents += "<Contents><Key>" + key + "</Key></Contents>"
			}
		}
		fmt.Fprintf(&out, "<ListBucketResult><IsTruncated>%t</IsTruncated>", truncated)
		if truncated {
			fmt.Fprintf(&out, "<NextContinuationToken>%s</NextContinuationToken>", last)
		}
		out.WriteString(contents + prefixes + "</ListBucketResult>")
	case r.Method == http.MethodGet && query.Has("uploads"):
		out.WriteString("<ListMultipartUploadsResult>")
		for _, key := range f.uploads {
			fmt.Fprintf(&out, "<Upload><Key>%s</Key><UploadId>1</UploadId></Upload>", key)
		}
		out.WriteString("</ListMultipartUploadsResult>")
	case r.Method == http.MethodPost && query.Has("delete"):
		var asked struct {
			Objects []struct{ Key string } `xml:"Object"`
		}
		_ = xml.NewDecoder(r.Body).Decode(&asked)
		out.WriteString("<DeleteResult>")
		for _, object := range asked.Objects {
			if object.Key == f.keeps {
				fmt.Fprintf(&out, "<Error><Key>%s</Key><Message>no</Message></Error>", object.Key)
				continue
			}
			f.keys = slices.DeleteFunc(f.keys, func(k string) bool { return k == object.Key })
		}
		out.WriteString("</DeleteResult>")
	case r.Method == http.MethodDelete && query.Has("uploadId"):
		key := strings.TrimPrefix(r.URL.Path, "/b/")
		f.uploads = slices.DeleteFunc(f.uploads, func(k string) bool { return k == key })
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	_, _ = io.WriteString(w, out.String())
}

func listingStore(t *testing.T, fake *listingS3) *S3ObjectStore {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	store, err := NewS3ObjectStore(context.Background(), S3ObjectStoreConfig{
		EndpointURL: server.URL, Region: "us-east-1", AccessKey: "k", SecretKey: "s", Bucket: "b",
		ForcePathStyle: true,
	})
	require.NoError(t, err)
	return store
}

func TestDeletingATenantLeavesTheOthers(t *testing.T) {
	ctx := context.Background()
	gone, other, uploads := uuid.New(), uuid.New(), uuid.New()
	stays := []string{
		uuid.Nil.String() + "/shared",
		other.String() + "/a",
		"readme",
		"backup/" + gone.String() + "/a",
	}
	fake := &listingS3{keys: slices.Clone(stays), uploads: []string{uploads.String() + "/half"}}
	for i := range 5 {
		fake.keys = append(fake.keys, fmt.Sprintf("%s/folder/%d", gone, i))
	}
	fake.uploads = append(fake.uploads, gone.String()+"/half")
	store := listingStore(t, fake)

	found, err := store.StoredTenants(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []uuid.UUID{gone, other, uploads}, found)

	removed, err := store.DeleteTenant(ctx, gone)
	require.NoError(t, err)
	require.Equal(t, 5, removed)
	require.ElementsMatch(t, stays, fake.keys)
	require.Equal(t, []string{uploads.String() + "/half"}, fake.uploads)

	removed, err = store.DeleteTenant(ctx, gone)
	require.NoError(t, err, "again changes nothing")
	require.Zero(t, removed)
	_, err = store.DeleteTenant(ctx, uuid.Nil)
	require.Error(t, err, "what no tenant owns")
	require.ElementsMatch(t, stays, fake.keys)
}

func TestDeletingATenantSaysWhatWentWrong(t *testing.T) {
	ctx, gone, other := context.Background(), uuid.New(), uuid.New()
	fake := &listingS3{
		keys:  []string{gone.String() + "/a", gone.String() + "/b"},
		keeps: gone.String() + "/a",
	}
	_, err := listingStore(t, fake).DeleteTenant(ctx, gone)
	require.ErrorContains(t, err, "/a")

	fake = &listingS3{keys: []string{other.String() + "/a"}, ignoresPrefix: true}
	_, err = listingStore(t, fake).DeleteTenant(ctx, gone)
	require.Error(t, err)
	require.Len(t, fake.keys, 1, "a server that lists more than was asked for deletes nothing")
}

// Runs against a real server when S3_TEST_ENDPOINT names one, as in TestLinksOnARealServer.
func TestDeletingATenantOnARealServer(t *testing.T) {
	endpoint := os.Getenv("S3_TEST_ENDPOINT")
	if endpoint == "" {
		t.Skip("S3_TEST_ENDPOINT is not set")
	}
	ctx, gone, other := context.Background(), uuid.New(), uuid.New()
	store := storeAt(t, endpoint, os.Getenv("S3_TEST_ACCESS_KEY"), os.Getenv("S3_TEST_SECRET_KEY"))
	store.bucket = "test-" + uuid.NewString()
	require.NoError(t, store.EnsureBucket(ctx))

	const many = 1005 // more than one page
	var puts errgroup.Group
	puts.SetLimit(16)
	for i := range many {
		puts.Go(func() error {
			return store.Put(
				ctx,
				gone,
				fmt.Sprintf("folder %d/a+b&%d.txt", i%3, i),
				[]byte("x"),
				"",
			)
		})
	}
	require.NoError(t, puts.Wait())
	require.NoError(t, store.Put(ctx, other, "folder/a", []byte("x"), ""))
	upload, err := store.StartParts(ctx, gone, "half", "image/png")
	require.NoError(t, err)

	found, err := store.StoredTenants(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []uuid.UUID{gone, other}, found)

	removed, err := store.DeleteTenant(ctx, gone)
	require.NoError(t, err)
	require.Equal(t, many, removed)
	require.ErrorIs(t, store.FinishParts(ctx, gone, "half", upload, 1), storage.ErrNoUpload)

	removed, err = store.DeleteTenant(ctx, gone)
	require.NoError(t, err)
	require.Zero(t, removed)
	stays, err := store.Exists(ctx, other, "folder/a")
	require.NoError(t, err)
	require.True(t, stays)
}
