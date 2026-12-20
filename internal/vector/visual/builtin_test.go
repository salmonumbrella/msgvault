package visual

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document/media/mediatest"
	"go.kenn.io/msgvault/internal/vector"
)

func respondBuiltinDiscovery(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	if r.Method != http.MethodGet || r.URL.Path != "/v1/models/nomic-embed-multimodal-v1.5" {
		return false
	}
	assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"model": vector.BuiltinVisualModel}))
	return true
}

func TestBuiltinProvider(t *testing.T) {
	var requests []struct {
		Inputs []struct {
			Role      string `json:"role"`
			Text      string `json:"text"`
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
		} `json:"inputs"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if respondBuiltinDiscovery(t, w, r) {
			return
		}
		var request struct {
			Inputs []struct {
				Role      string `json:"role"`
				Text      string `json:"text"`
				MediaType string `json:"media_type"`
				Data      string `json:"data"`
			} `json:"inputs"`
		}
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&request)) {
			return
		}
		requests = append(requests, request)
		values := make([]float32, 768)
		values[0] = 1
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"model": vector.BuiltinVisualModel, "data": []any{map[string]any{"index": 0, "embedding": values}}}))
	}))
	t.Cleanup(server.Close)
	p := NewBuiltinProvider(func(_ context.Context) (string, error) { return server.URL + "/v1", nil }, server.Client(), "test")
	media := &MediaInput{Bytes: mediatest.PNG(1200, 2000, color.White), MIMEType: "image/png"}
	inputDocuments := []DocumentInput{{Parts: []InputPart{{Media: media}}}}
	prepared, err := prepareBuiltinDocuments(t.Context(), inputDocuments)
	require.NoError(t, err)
	docs, err := p.EmbedDocuments(t.Context(), inputDocuments)
	require.NoError(t, err)
	require.Len(t, docs[0].Vector, 1024)
	query, _, err := p.EmbedQuery(t.Context(), QueryInput{Text: "a beach"})
	require.NoError(t, err)
	require.Len(t, query, 1024)
	require.Len(t, requests, 2)
	assert.Equal(t, "search_query: a beach", requests[1].Inputs[0].Text)
	input := requests[0].Inputs[0]
	assert.Equal(t, "document", input.Role)
	assert.Equal(t, "image/jpeg", input.MediaType)
	raw, err := base64.StdEncoding.DecodeString(input.Data)
	require.NoError(t, err)
	assert.Equal(t, prepared[0].Data, raw)
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	require.NoError(t, err)
	assert.Equal(t, "jpeg", format)
	assert.LessOrEqual(t, max(cfg.Width, cfg.Height), 1024)
}

func TestBuiltinProviderReconnects(t *testing.T) {
	media := &MediaInput{Bytes: mediatest.PNG(2, 2, color.White), MIMEType: "image/png"}
	for _, tc := range []struct {
		name  string
		embed func(context.Context, *BuiltinProvider) error
	}{
		{"documents", func(ctx context.Context, p *BuiltinProvider) error {
			_, err := p.EmbedDocuments(ctx, []DocumentInput{{Parts: []InputPart{{Media: media}}}})
			return err
		}},
		{"text query", func(ctx context.Context, p *BuiltinProvider) error {
			_, _, err := p.EmbedQuery(ctx, QueryInput{Text: "beach"})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if respondBuiltinDiscovery(t, w, r) {
					return
				}
				values := make([]float32, 768)
				values[0] = 1
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"model": vector.BuiltinVisualModel, "data": []any{map[string]any{"index": 0, "embedding": values}}}))
			})
			first := httptest.NewServer(handler)
			t.Cleanup(first.Close)
			endpoint := first.URL + "/v1"
			p := NewBuiltinProvider(func(context.Context) (string, error) { return endpoint, nil }, first.Client(), "test")
			require.NoError(t, tc.embed(t.Context(), p))
			second := httptest.NewServer(handler)
			t.Cleanup(second.Close)
			first.Close()
			require.NotEqual(t, first.URL, second.URL)
			endpoint = second.URL + "/v1"
			require.ErrorIs(t, tc.embed(t.Context(), p), ErrProviderRetryable)
			require.NoError(t, tc.embed(t.Context(), p))
		})
	}
}

func TestBuiltinProviderRejectsChangedResponseIdentity(t *testing.T) {
	model := vector.BuiltinVisualModel
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if respondBuiltinDiscovery(t, w, r) {
			return
		}
		values := make([]float32, 768)
		values[0] = 1
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"model": model, "data": []any{map[string]any{"index": 0, "embedding": values}},
		}))
	}))
	t.Cleanup(server.Close)
	p := NewBuiltinProvider(func(context.Context) (string, error) { return server.URL + "/v1", nil }, server.Client(), "test")
	_, _, err := p.EmbedQuery(t.Context(), QueryInput{Text: "first"})
	require.NoError(t, err)
	for _, changed := range []string{"", "different-pair"} {
		model = changed
		result, _, err := p.EmbedQuery(t.Context(), QueryInput{Text: "second"})
		require.ErrorIs(t, err, ErrProviderConfiguration)
		assert.Empty(t, result)
	}
}

func TestBuiltinConnectRejectsMismatchedDiscovery(t *testing.T) {
	var uploads int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"model":"different-pair"}`)
			return
		}
		uploads++
	}))
	t.Cleanup(server.Close)
	p := NewBuiltinProvider(func(context.Context) (string, error) { return server.URL + "/v1", nil }, server.Client(), "test")
	_, _, err := p.EmbedQuery(t.Context(), QueryInput{Text: "query"})
	require.ErrorIs(t, err, errBuiltinModelMismatch)
	assert.Zero(t, uploads)
}

func TestBuiltinDocumentConnectPreservesCancellation(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			p := NewBuiltinProvider(func(context.Context) (string, error) { return "", cause }, nil, "test")
			_, err := p.EmbedDocuments(t.Context(), nil)
			require.ErrorIs(t, err, cause)
			require.ErrorIs(t, err, ErrProviderConfiguration)
		})
	}
}

func TestBuiltinJPEGOrientationAndTransparency(t *testing.T) {
	jpeg := mediatest.JPEG(4, 2, color.White)
	// EXIF orientation 6 rotates the stored landscape image 90 degrees clockwise.
	exif := []byte{0xff, 0xe1, 0, 34, 'E', 'x', 'i', 'f', 0, 0, 'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0, 0x12, 1, 3, 0, 1, 0, 0, 0, 6, 0, 0, 0, 0, 0, 0, 0}
	oriented := append(append(append([]byte{}, jpeg[:2]...), exif...), jpeg[2:]...)
	output, err := builtinJPEG(t.Context(), &MediaInput{Bytes: oriented})
	require.NoError(t, err)
	img, _, err := image.Decode(bytes.NewReader(output.Bytes))
	require.NoError(t, err)
	assert.Equal(t, image.Rect(0, 0, 2, 4), img.Bounds())

	output, err = builtinJPEG(t.Context(), &MediaInput{Bytes: mediatest.PNG(2, 2, color.Transparent)})
	require.NoError(t, err)
	img, _, err = image.Decode(bytes.NewReader(output.Bytes))
	require.NoError(t, err)
	r, g, b, _ := img.At(0, 0).RGBA()
	assert.Greater(t, r, uint32(64000))
	assert.Greater(t, g, uint32(64000))
	assert.Greater(t, b, uint32(64000))
}

func TestBuiltinConnectWaitHonorsCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		done := make(chan error, 1)
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"model":"` + vector.BuiltinVisualModel + `"}`)), Header: make(http.Header)}, nil
		})}
		p := NewBuiltinProvider(func(context.Context) (string, error) { close(started); <-release; return "http://example.test/v1", nil }, client, "test")
		go func() { done <- p.Connect(t.Context()) }()
		<-started
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		result := make(chan error, 1)
		go func() { result <- p.Connect(ctx) }()
		synctest.Wait()
		var err error
		select {
		case err = <-result:
		default:
			assert.Fail(t, "waiting connect ignored cancellation")
		}
		close(release)
		require.NoError(t, <-done)
		require.ErrorIs(t, err, context.Canceled)
	})
}
