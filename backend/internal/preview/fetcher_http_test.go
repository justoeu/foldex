package preview

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"foldex/internal/pkg/outboundhttp"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests exercise the real HTTP path of the Fetcher (not just parseHead),
// using a local httptest server and the SSRF escape hatch.

func TestFetcher_Fetch_Success(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<html><head>
            <title>OK</title>
            <meta property="og:image" content="/cover.png">
            <link rel="icon" href="/fav.ico">
        </head></html>`)
	}))
	defer srv.Close()

	f := NewFetcher(2 * time.Second)
	got, err := f.Fetch(context.Background(), srv.URL)
	require.NoError(t, err)
	assert.Equal(t, "OK", got.Title)
	assert.Contains(t, got.FaviconURL, "fav.ico")
	assert.Contains(t, got.OGImageURL, "cover.png")
}

func TestFetcher_Fetch_SendsBrowserCompatibleUserAgent(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<html><head><title>UA</title></head></html>`)
	}))
	defer srv.Close()
	f := NewFetcher(2 * time.Second)
	_, err := f.Fetch(context.Background(), srv.URL)
	require.NoError(t, err)
	assert.Equal(t, previewUserAgent, gotUA)
	assert.Contains(t, gotUA, "Foldex/")
	assert.NotContains(t, gotUA, "Bot")
}

func TestFetcher_Fetch_HTTPError(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()
	f := NewFetcher(time.Second)
	_, err := f.Fetch(context.Background(), srv.URL)
	require.Error(t, err)
}

func TestFetcher_GetImage_RejectsNonHTTPAndOversizedBodies(t *testing.T) {
	f := NewFetcher(time.Second)
	_, err := f.GetImage(context.Background(), "file:///etc/passwd")
	require.Error(t, err)

	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(bytes.Repeat([]byte("x"), maxPreviewImageBytes+1))
	}))
	t.Cleanup(srv.Close)
	f = NewFetcher(5 * time.Second)
	_, err = f.GetImage(context.Background(), srv.URL)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "size cap")

	denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusTooManyRequests)
	}))
	t.Cleanup(denied.Close)
	_, err = f.GetImage(context.Background(), denied.URL)
	require.Error(t, err)

	denied.Close()
	_, err = f.GetImage(context.Background(), denied.URL)
	require.Error(t, err)
}

func TestFetcher_Fetch_RejectsNonHTTP(t *testing.T) {
	f := NewFetcher(time.Second)
	_, err := f.Fetch(context.Background(), "ftp://example.com")
	require.Error(t, err)
}

func TestFetcher_Fetch_BlocksLoopbackByDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	for _, value := range []string{"", "invalid", "1"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("PREVIEW_STRICT_SSRF", value)
			f := NewFetcher(time.Second)
			_, err := f.Fetch(context.Background(), srv.URL)
			require.ErrorIs(t, err, outboundhttp.ErrSSRF)
		})
	}
}

func TestFetcher_Fetch_BlocksIMDSEvenWhenPermissive(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	f := NewFetcher(500 * time.Millisecond)
	for _, target := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://169.254.170.2/credentials",
		"http://169.254.0.23/metadata/",
	} {
		_, err := f.Fetch(context.Background(), target)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "IMDS")
	}
}

func TestFetcher_Fetch_BlocksRFC6598EvenWhenPermissive(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	f := NewFetcher(500 * time.Millisecond)
	for _, target := range []string{"http://100.64.0.1/", "http://100.127.255.255/"} {
		_, err := f.Fetch(context.Background(), target)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ssrf", "shared address space must be rejected before dial")
	}
}

func TestFetcher_Fetch_TooManyRedirects(t *testing.T) {
	t.Setenv("PREVIEW_STRICT_SSRF", "0")
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	f := NewFetcher(time.Second)
	_, err := f.Fetch(context.Background(), srv.URL)
	require.Error(t, err)
}

func TestParseHead_StopsAtBody(t *testing.T) {
	body := `<head><title>T</title></head><body><title>ignored</title></body>`
	got := parseHead(strings.NewReader(body))
	assert.Equal(t, "T", got.Title)
}

func TestParseHead_NoHeadStillExtractsTitle(t *testing.T) {
	got := parseHead(strings.NewReader(`<title>Loose</title>`))
	assert.Equal(t, "Loose", got.Title)
}
