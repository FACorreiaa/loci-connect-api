package storage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNewS3_DisabledWithoutKeys(t *testing.T) {
	s, err := NewS3(Config{Endpoint: "https://media.example", Bucket: "b"})
	require.NoError(t, err)
	require.Nil(t, s)
}

// The PUT signature must cover length and type, so the bucket refuses a
// bigger body or another type; and the client must be told to send both.
func TestPutURL_SignsLengthAndType(t *testing.T) {
	s, err := NewS3(Config{Endpoint: "https://media.example", Bucket: "loci-media", AccessKey: "k", SecretKey: "s", UsePathStyle: true})
	require.NoError(t, err)

	raw, headers, err := s.PutURL(context.Background(), "trips/t/p.jpg", "image/jpeg", 1234, 10*time.Minute)
	require.NoError(t, err)

	u, err := url.Parse(raw)
	require.NoError(t, err)
	require.Equal(t, "media.example", u.Host)
	require.Equal(t, "/loci-media/trips/t/p.jpg", u.Path)
	signed := strings.Split(u.Query().Get("X-Amz-SignedHeaders"), ";")
	require.Contains(t, signed, "content-length")
	require.Contains(t, signed, "content-type")
	require.Equal(t, "600", u.Query().Get("X-Amz-Expires"))
	require.Equal(t, "image/jpeg", headers["Content-Type"])
	require.Equal(t, "1234", headers["Content-Length"])
	require.NotContains(t, headers, "Host")
}

func TestGetURL_PathStyle(t *testing.T) {
	s, err := NewS3(Config{Endpoint: "https://media.example/", Bucket: "loci-media", AccessKey: "k", SecretKey: "s", UsePathStyle: true})
	require.NoError(t, err)
	raw, err := s.GetURL(context.Background(), "trips/t/p.jpg", time.Hour)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(raw, "https://media.example/loci-media/trips/t/p.jpg?"), raw)
}

// Put is for objects the server made itself (the city photo batch), which are
// served anonymously and forever, so the cache header and type must arrive
// exactly as given.
func TestPut_SendsCacheControlAndType(t *testing.T) {
	const cacheControl = "public, max-age=31536000, immutable"
	var gotMethod, gotPath, gotType, gotCache string
	var gotBody []byte
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotType, gotCache = r.Header.Get("Content-Type"), r.Header.Get("Cache-Control")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
	}))
	defer srv.Close()

	s, err := NewS3(Config{Endpoint: srv.URL, Bucket: "loci-media", AccessKey: "k", SecretKey: "s", UsePathStyle: true})
	require.NoError(t, err)

	require.NoError(t, s.Put(context.Background(), "public/city-hero/abc.jpg", "image/jpeg", cacheControl, []byte{1, 2, 3}))
	require.Equal(t, http.MethodPut, gotMethod)
	require.Equal(t, "/loci-media/public/city-hero/abc.jpg", gotPath)
	require.Equal(t, "image/jpeg", gotType)
	require.Equal(t, cacheControl, gotCache)
	require.Equal(t, []byte{1, 2, 3}, gotBody)

	status = http.StatusInternalServerError
	require.Error(t, s.Put(context.Background(), "public/city-hero/abc.jpg", "image/jpeg", cacheControl, []byte{1}))
}
