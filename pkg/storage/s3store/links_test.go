package s3store

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/storage"
)

func upload(size int64) storage.Upload {
	return storage.Upload{
		Size:        size,
		ContentType: "image/png",
		Lifetime:    time.Minute,
	}
}

func TestALinkNamesTheTenantAndTheLimits(t *testing.T) {
	store, err := NewS3ObjectStore(context.Background(), S3ObjectStoreConfig{
		EndpointURL:       "http://inside:8333",
		PublicEndpointURL: "https://files.example.com",
		Region:            "us-east-1",
		AccessKey:         "k",
		SecretKey:         "s",
		Bucket:            "b",
		ForcePathStyle:    true,
	})
	require.NoError(t, err)
	ctx, tenant := context.Background(), uuid.New()

	link, err := store.UploadURL(ctx, tenant, "a/b.png", upload(5))
	require.NoError(t, err)
	u, err := url.Parse(link)
	require.NoError(t, err)
	require.Equal(t, "files.example.com", u.Host)
	require.Equal(t, "/b/"+tenant.String()+"/a/b.png", u.Path)
	require.Equal(t, "60", u.Query().Get("X-Amz-Expires"))
	require.Equal(t, "content-length;content-type;host", u.Query().Get("X-Amz-SignedHeaders"))
	require.NotContains(t, strings.ToLower(link), "checksum")

	link, err = store.DownloadURL(ctx, tenant, "a/b.png", "Áo \"1\".png", time.Minute)
	require.NoError(t, err)
	u, err = url.Parse(link)
	require.NoError(t, err)
	require.Contains(t, u.Query().Get("response-content-disposition"), "attachment")

	_, err = store.UploadURL(ctx, tenant, "../x", upload(5))
	require.Error(t, err)
	_, err = store.DownloadURL(ctx, tenant, "../x", "", time.Minute)
	require.Error(t, err)
	_, err = store.UploadURL(ctx, tenant, "x", upload(0))
	require.Error(t, err)
}

// Runs against a real server when S3_TEST_ENDPOINT names one, e.g. SeaweedFS. The keys are those of
// S3_TEST_ACCESS_KEY and S3_TEST_SECRET_KEY.
func TestLinksOnARealServer(t *testing.T) {
	endpoint := os.Getenv("S3_TEST_ENDPOINT")
	if endpoint == "" {
		t.Skip("S3_TEST_ENDPOINT is not set")
	}
	ctx, tenant := context.Background(), uuid.New()
	store, err := NewS3ObjectStore(ctx, S3ObjectStoreConfig{
		EndpointURL:    endpoint,
		Region:         "us-east-1",
		AccessKey:      os.Getenv("S3_TEST_ACCESS_KEY"),
		SecretKey:      os.Getenv("S3_TEST_SECRET_KEY"),
		Bucket:         "test-" + uuid.NewString(),
		ForcePathStyle: true,
	})
	require.NoError(t, err)
	require.NoError(t, store.EnsureBucket(ctx))
	require.NoError(t, store.EnsureBucket(ctx))
	put := func(link, contentType, body string) int {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, link, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", contentType)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		return res.StatusCode
	}
	link, err := store.UploadURL(ctx, tenant, "a.png", upload(5))
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, put(link, "image/png", "too long"))
	require.Equal(t, http.StatusForbidden, put(link, "text/html", "hello"))
	require.Equal(
		t,
		http.StatusForbidden,
		put(strings.Replace(link, "a.png", "b.png", 1), "image/png", "hello"),
	)
	require.Equal(t, http.StatusOK, put(link, "image/png", "hello"))
	data, found, err := store.Get(ctx, tenant, "a.png")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "hello", string(data))

	link, err = store.DownloadURL(ctx, tenant, "a.png", "tee.png", time.Minute)
	require.NoError(t, err)
	res, err := http.Get(link)
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Contains(t, res.Header.Get("Content-Disposition"), "tee.png")
}

func TestWithoutAKeyTheEnvironmentSaysWho(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "from-the-environment")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s")
	for want, key := range map[string]string{"from-the-environment": "", "fixed": "fixed"} {
		store, err := NewS3ObjectStore(context.Background(), S3ObjectStoreConfig{
			Region:    "us-east-1",
			AccessKey: key,
			SecretKey: key,
			Bucket:    "b",
		})
		require.NoError(t, err)
		link, err := store.DownloadURL(context.Background(), uuid.New(), "a.png", "", time.Minute)
		require.NoError(t, err)
		u, err := url.Parse(link)
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(u.Query().Get("X-Amz-Credential"), want+"/"), link)
	}
}
