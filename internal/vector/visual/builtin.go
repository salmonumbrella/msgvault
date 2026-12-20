package visual

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	_ "image/png" // Register PNG decoding.
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/disintegration/imaging"
	"go.kenn.io/docbank/document/voyage"
	"go.kenn.io/kit/embedclient"
	"go.kenn.io/kit/embedconfig"
	"go.kenn.io/msgvault/internal/vector"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // Register WebP decoding.
)

// BuiltinProvider prepares still images for the local embedding server.
type BuiltinProvider struct {
	connect     func(context.Context) (string, error)
	client      *http.Client
	fingerprint string
	mu          sync.Mutex
	provider    *KitProvider
	connecting  chan struct{}
}

var errBuiltinModelMismatch = errors.New("builtin visual server returned an unexpected model identity")

func verifyBuiltinServer(ctx context.Context, client *http.Client, endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid builtin visual server endpoint")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/models/nomic-embed-multimodal-v1.5"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("create builtin model discovery request: %w", err)
	}
	// Discovery must remain on the endpoint selected by the local launcher.
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if copyClient.Timeout == 0 {
		copyClient.Timeout = 30 * time.Second
	}
	response, err := copyClient.Do(request)
	if err != nil {
		return fmt.Errorf("discover builtin visual model: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("discover builtin visual model: HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 16<<10+1))
	if err != nil {
		return fmt.Errorf("read builtin visual model discovery: %w", err)
	}
	var identity struct {
		Model string `json:"model"`
	}
	if len(data) > 16<<10 || json.Unmarshal(data, &identity) != nil || identity.Model != vector.BuiltinVisualModel {
		return errBuiltinModelMismatch
	}
	return nil
}

// builtinIdentityTransport validates each successful inference response before
// Kit can consume it. Kit's transport wraps this transport for every retry and
// split request. Use the same response bound as Kit and preserve error replies
// so its normal retry and classification behavior remains intact.
type builtinIdentityTransport struct{ base http.RoundTripper }

func (t builtinIdentityTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp, err
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, embedconfig.DefaultMaxResponseBytes+1))
	closeErr := resp.Body.Close()
	if readErr != nil {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if len(data) > embedconfig.DefaultMaxResponseBytes {
		return nil, embedclient.ErrResponseTooLarge
	}
	var identity struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(data, &identity); err != nil || identity.Model != vector.BuiltinVisualModel {
		return nil, errBuiltinModelMismatch
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, nil
}

func NewBuiltinProvider(connect func(context.Context) (string, error), client *http.Client, fingerprint string) *BuiltinProvider {
	return &BuiltinProvider{connect: connect, client: client, fingerprint: fingerprint}
}
func (p *BuiltinProvider) Connect(ctx context.Context) error {
	_, err := p.getProvider(ctx)
	return err
}
func (p *BuiltinProvider) getProvider(ctx context.Context) (*KitProvider, error) {
	for {
		p.mu.Lock()
		if p.provider != nil {
			provider := p.provider
			p.mu.Unlock()
			return provider, nil
		}
		if p.connecting != nil {
			connecting := p.connecting
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-connecting:
				continue
			}
		}
		p.connecting = make(chan struct{})
		p.mu.Unlock()
		endpoint, err := p.connect(ctx)
		var provider *KitProvider
		if err == nil {
			client := &http.Client{}
			if p.client != nil {
				*client = *p.client
			}
			err = verifyBuiltinServer(ctx, client, endpoint)
			if err != nil {
				if errors.Is(err, errBuiltinModelMismatch) {
					err = providerError(ErrProviderConfiguration, 0, err)
				} else {
					err = providerRetryError(0, 0, false, err)
				}
				p.mu.Lock()
				close(p.connecting)
				p.connecting = nil
				p.mu.Unlock()
				return nil, err
			}
			base := client.Transport
			if base == nil {
				base = http.DefaultTransport
			}
			client.Transport = builtinIdentityTransport{base: base}
			provider, err = newKitProvider("kit", endpoint, vector.BuiltinVisualModel, 768, "", client, p.fingerprint, 5*time.Minute)
		}
		p.mu.Lock()
		p.provider = provider
		close(p.connecting)
		p.connecting = nil
		p.mu.Unlock()
		return provider, err
	}
}
func (p *BuiltinProvider) invalidateOnConnectionError(ctx context.Context, provider *KitProvider, err error) {
	var providerErr *ProviderError
	if ctx.Err() != nil || !errors.As(err, &providerErr) || !errors.Is(providerErr.Kind, ErrProviderRetryable) || providerErr.StatusCode != 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.provider == provider {
		p.provider = nil
	}
}
func (p *BuiltinProvider) PolicyFingerprint() string { return p.fingerprint }
func (p *BuiltinProvider) AuthorizedCapabilities() []string {
	return []string{voyage.CapabilityImageJPEG, voyage.CapabilityImagePNG, voyage.CapabilityImageWebP}
}
func (p *BuiltinProvider) VisualPolicy() MediaPolicy {
	return MediaPolicy{MaxBytes: 20 << 20, MaxPixels: 64_000_000, IncludeImages: true, AuthorizedCapabilities: p.AuthorizedCapabilities()}
}

type builtinContextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r builtinContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

type builtinContextWriter struct {
	ctx context.Context
	w   io.Writer
}

func (w builtinContextWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.w.Write(p)
}

func builtinJPEG(ctx context.Context, input *MediaInput) (*MediaInput, error) {
	img, err := imaging.Decode(builtinContextReader{ctx: ctx, r: bytes.NewReader(input.Bytes)}, imaging.AutoOrientation(true))
	if err != nil {
		return nil, fmt.Errorf("decode image: %w", err)
	}
	bounds := img.Bounds()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w, h := bounds.Dx(), bounds.Dy()
	if max(w, h) > 1024 {
		scale := max(w, h)
		w = max(1, w*1024/scale)
		h = max(1, h*1024/scale)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, bounds, draw.Over, nil)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var data bytes.Buffer
	if err := jpeg.Encode(builtinContextWriter{ctx: ctx, w: &data}, dst, nil); err != nil {
		return nil, fmt.Errorf("encode JPEG preview: %w", err)
	}
	out := *input
	out.Bytes, out.MIMEType = data.Bytes(), "image/jpeg"
	return &out, nil
}

// prepareBuiltinDocuments converts media to the exact JPEG inputs sent to Kit.
func prepareBuiltinDocuments(ctx context.Context, docs []DocumentInput) ([]embedclient.Input, error) {
	copies := make([]DocumentInput, len(docs))
	for i, doc := range docs {
		if len(doc.Parts) != 1 || doc.Parts[0].Media == nil || doc.Parts[0].Text != "" {
			return nil, providerError(ErrProviderConfiguration, 0, errors.New("builtin visual document requires one media part"))
		}
		copies[i] = doc
		copies[i].Parts = append([]InputPart(nil), doc.Parts...)
		media, err := builtinJPEG(ctx, doc.Parts[0].Media)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, providerError(ErrProviderRejected, 0, err)
		}
		copies[i].Parts[0].Media = media
	}
	return prepareKitDocuments(copies)
}

func (p *BuiltinProvider) EmbedDocuments(ctx context.Context, docs []DocumentInput) ([]EmbeddingResult, error) {
	prepared, err := p.prepareDocuments(ctx, docs)
	if err != nil {
		return nil, err
	}
	return prepared.embed(ctx)
}

type preparedBuiltinDocuments struct {
	owner    *BuiltinProvider
	provider *KitProvider
	docs     []DocumentInput
	inputs   []embedclient.Input
}

func (p *BuiltinProvider) prepareDocuments(ctx context.Context, docs []DocumentInput) (preparedDocuments, error) {
	provider, err := p.getProvider(ctx)
	if err != nil {
		return nil, builtinConnectError(err)
	}
	inputs, err := prepareBuiltinDocuments(ctx, docs)
	if err != nil {
		return nil, err
	}
	return &preparedBuiltinDocuments{owner: p, provider: provider, docs: docs, inputs: inputs}, nil
}

func (p *preparedBuiltinDocuments) embed(ctx context.Context) ([]EmbeddingResult, error) {
	return p.owner.embedPreparedDocuments(ctx, p.provider, p.docs, p.inputs)
}

func builtinConnectError(err error) error {
	var providerErr *ProviderError
	if errors.As(err, &providerErr) {
		return err
	}
	return providerError(ErrProviderConfiguration, 0, err)
}

func (p *BuiltinProvider) embedPreparedDocuments(ctx context.Context, provider *KitProvider, docs []DocumentInput, inputs []embedclient.Input) ([]EmbeddingResult, error) {
	result, err := provider.embedPreparedDocuments(ctx, docs, inputs)
	if err != nil {
		p.invalidateOnConnectionError(ctx, provider, err)
		return nil, err
	}
	for i := range result {
		result[i].Vector = append(result[i].Vector, make([]float32, 256)...)
	}
	return result, nil
}
func (p *BuiltinProvider) EmbedQuery(ctx context.Context, query QueryInput) ([]float32, Usage, error) {
	provider, err := p.getProvider(ctx)
	if err != nil {
		return nil, Usage{}, err
	}
	query.Text = "search_query: " + query.Text
	result, usage, err := provider.EmbedQuery(ctx, query)
	if err != nil {
		p.invalidateOnConnectionError(ctx, provider, err)
		return nil, usage, err
	}
	return append(result, make([]float32, 256)...), usage, nil
}
