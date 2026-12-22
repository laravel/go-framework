package ai

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"go.laravel.com/web"
)

// ImageQuality selects output detail/resolution for image generation.
type ImageQuality string

const (
	ImageQualityLow    ImageQuality = "low"
	ImageQualityMedium ImageQuality = "medium"
	ImageQualityHigh   ImageQuality = "high"
)

// ImageSize specifies the aspect ratio or dimensions of a generated image.
type ImageSize string

const (
	ImageSizeSquare    ImageSize = "1:1"
	ImageSizePortrait  ImageSize = "2:3"
	ImageSizeLandscape ImageSize = "3:2"
)

// ImageUsage reports token counts for image generation, including optional
// per-modality image token counts.
type ImageUsage struct {
	Usage
	ImageInputTokens  uint64 `json:"image_input_tokens,omitzero"`
	ImageOutputTokens uint64 `json:"image_output_tokens,omitzero"`
}

// GeneratedImage holds one encoded generated or edited image.
type GeneratedImage struct {
	Bytes    []byte `json:"-"`
	MimeType string `json:"mime_type"`
}

// NewGeneratedImage constructs a [GeneratedImage], sniffing actual magic bytes
// when present so MimeType always matches the encoded bytes.
func NewGeneratedImage(data []byte, mimeType string) GeneratedImage {
	return GeneratedImage{
		Bytes:    data,
		MimeType: sniffImageMime(data, mimeType),
	}
}

// Base64 encodes the image bytes as standard base64.
func (g GeneratedImage) Base64() string {
	return base64.StdEncoding.EncodeToString(g.Bytes)
}

// DataURL encodes the image as a `data:<mime>;base64,...` URI.
func (g GeneratedImage) DataURL() string {
	return mediaDataURL(g.Bytes, g.MimeType)
}

// Extension returns the file extension (without a leading dot, such as "png" or
// "jpg") for the image's MIME type.
func (g GeneratedImage) Extension() string {
	return extensionForMime(g.MimeType)
}

// Store writes the image to directory on the default (or [Disk]-selected)
// storage disk with a generated filename.
func (g GeneratedImage) Store(ctx context.Context, directory string, opts ...StoreOption) (string, error) {
	return storeMedia(ctx, g.Bytes, g.MimeType, directory, "", opts...)
}

// StoreAs writes the image to directory/name on the default (or
// [Disk]-selected) storage disk.
func (g GeneratedImage) StoreAs(ctx context.Context, directory, name string, opts ...StoreOption) (string, error) {
	return storeMedia(ctx, g.Bytes, g.MimeType, directory, name, opts...)
}

// Response returns a [*web.Response] serving the image bytes with its Content-Type.
func (g GeneratedImage) Response() *web.Response {
	return &web.Response{
		Status: http.StatusOK,
		Header: http.Header{"Content-Type": {g.MimeType}},
		Body:   g.Bytes,
	}
}

// ImageResponse holds one or more generated images plus provider metadata.
type ImageResponse struct {
	Images   []GeneratedImage `json:"images"`
	Usage    ImageUsage       `json:"usage"`
	Provider string           `json:"provider"`
	Model    string           `json:"model"`
}

// First returns the first generated image, if any.
func (r *ImageResponse) First() (GeneratedImage, bool) {
	if len(r.Images) == 0 {
		return GeneratedImage{}, false
	}
	return r.Images[0], true
}

// Len returns the number of generated images.
func (r *ImageResponse) Len() int { return len(r.Images) }

// Bytes returns the raw bytes of the first generated image.
func (r *ImageResponse) Bytes() []byte {
	if len(r.Images) == 0 {
		return nil
	}
	return r.Images[0].Bytes
}

// MimeType returns the MIME type of the first generated image.
func (r *ImageResponse) MimeType() string {
	if len(r.Images) == 0 {
		return "image/png"
	}
	return r.Images[0].MimeType
}

// Base64 returns the base64-encoded bytes of the first generated image.
func (r *ImageResponse) Base64() string {
	if len(r.Images) == 0 {
		return ""
	}
	return r.Images[0].Base64()
}

// DataURL returns a `data:<mime>;base64,...` URI for the first generated image.
func (r *ImageResponse) DataURL() string {
	if len(r.Images) == 0 {
		return ""
	}
	return r.Images[0].DataURL()
}

// Extension returns the file extension (without a leading dot, such as "png" or
// "jpg") for the first generated image's MIME type.
func (r *ImageResponse) Extension() string {
	if len(r.Images) == 0 {
		return "png"
	}
	return r.Images[0].Extension()
}

// Store saves the first generated image to directory on the default (or
// [Disk]-selected) storage disk.
func (r *ImageResponse) Store(ctx context.Context, directory string, opts ...StoreOption) (string, error) {
	img, ok := r.First()
	if !ok {
		return "", fmt.Errorf("ai: image response contains no images")
	}
	return img.Store(ctx, directory, opts...)
}

// StoreAs saves the first generated image to directory/name.
func (r *ImageResponse) StoreAs(ctx context.Context, directory, name string, opts ...StoreOption) (string, error) {
	img, ok := r.First()
	if !ok {
		return "", fmt.Errorf("ai: image response contains no images")
	}
	return img.StoreAs(ctx, directory, name, opts...)
}

// Response returns a [*web.Response] serving the first image with its Content-Type.
func (r *ImageResponse) Response() *web.Response {
	return &web.Response{
		Status: http.StatusOK,
		Header: http.Header{"Content-Type": {r.MimeType()}},
		Body:   r.Bytes(),
	}
}

// ImageRequest is the normalized request passed to an [ImageProvider].
type ImageRequest struct {
	Model           string
	Prompt          string
	Size            ImageSize
	Quality         ImageQuality
	Attachments     []Attachment
	Mask            *Attachment
	ProviderOptions map[string]any
	Headers         map[string]string
	Timeout         time.Duration
}

// ImageProviderResponse is the raw response returned by an [ImageProvider].
type ImageProviderResponse struct {
	Images []GeneratedImage
	Usage  ImageUsage
	Model  string
}

// ImageProvider is implemented by providers that generate or edit images.
type ImageProvider interface {
	Name() string
	DefaultImageModel() string
	GenerateImage(ctx context.Context, req ImageRequest) (*ImageProviderResponse, error)
}

// ImageFakeHook is implemented by aitest to intercept image generation calls.
type ImageFakeHook interface {
	GenerateImage(ctx context.Context, providerName string, req ImageRequest) (*ImageProviderResponse, bool, error)
}

// PendingImage configures and runs an image generation or editing request.
type PendingImage struct {
	prompt          string
	size            ImageSize
	quality         ImageQuality
	attachments     []Attachment
	mask            *Attachment
	provider        ProviderTarget
	model           string
	timeout         time.Duration
	headers         map[string]string
	providerOptions map[string]map[string]any
}

// Image starts an image generation or editing request for prompt.
func Image(prompt string) *PendingImage {
	return &PendingImage{
		prompt:  prompt,
		timeout: 120 * time.Second,
	}
}

func (p *PendingImage) clone() *PendingImage {
	cp := *p
	cp.attachments = append([]Attachment(nil), p.attachments...)
	if p.mask != nil {
		m := *p.mask
		cp.mask = &m
	}
	cp.headers = maps.Clone(p.headers)
	if p.providerOptions != nil {
		cp.providerOptions = make(map[string]map[string]any, len(p.providerOptions))
		for k, v := range p.providerOptions {
			cp.providerOptions[k] = maps.Clone(v)
		}
	}
	return &cp
}

// Square selects a 1:1 square aspect ratio.
func (p *PendingImage) Square() *PendingImage { return p.Size(ImageSizeSquare) }

// Portrait selects a 2:3 portrait aspect ratio.
func (p *PendingImage) Portrait() *PendingImage { return p.Size(ImageSizePortrait) }

// Landscape selects a 3:2 landscape aspect ratio.
func (p *PendingImage) Landscape() *PendingImage { return p.Size(ImageSizeLandscape) }

// Size sets an explicit aspect ratio or pixel dimension (such as "16:9" or
// "1024x1024").
func (p *PendingImage) Size(size ImageSize) *PendingImage {
	cp := p.clone()
	cp.size = size
	return cp
}

// Quality sets the output quality ([ImageQualityLow], [ImageQualityMedium], or
// [ImageQualityHigh]).
func (p *PendingImage) Quality(q ImageQuality) *PendingImage {
	cp := p.clone()
	cp.quality = q
	return cp
}

// Attach appends one or more reference images for image editing or style guidance.
func (p *PendingImage) Attach(attachments ...Attachment) *PendingImage {
	cp := p.clone()
	cp.attachments = append(cp.attachments, attachments...)
	return cp
}

// Upload appends an uploaded image from an HTTP request for editing.
// Passing a nil upload records an invalid attachment so Run returns an error
// instead of silently falling back to an unattached image generation.
func (p *PendingImage) Upload(u *web.Upload) *PendingImage {
	return p.Attach(FromUpload(u))
}

// Mask attaches a transparency mask for inpainting edits (supported by OpenAI).
func (p *PendingImage) Mask(mask Attachment) *PendingImage {
	cp := p.clone()
	cp.mask = &mask
	return cp
}

// Provider selects the image provider or [Failover] chain.
func (p *PendingImage) Provider(target ProviderTarget) *PendingImage {
	cp := p.clone()
	cp.provider = target
	return cp
}

// Failover configures an ordered list of image providers to try on retryable errors.
func (p *PendingImage) Failover(targets ...ProviderTarget) *PendingImage {
	return p.Provider(Failover(targets...))
}

// Model overrides the image generation model ID.
func (p *PendingImage) Model(model string) *PendingImage {
	cp := p.clone()
	cp.model = model
	return cp
}

// Timeout sets the HTTP request timeout (defaults to 120 seconds).
func (p *PendingImage) Timeout(d time.Duration) *PendingImage {
	cp := p.clone()
	cp.timeout = d
	return cp
}

// Header attaches a custom HTTP header.
func (p *PendingImage) Header(key, value string) *PendingImage {
	cp := p.clone()
	if cp.headers == nil {
		cp.headers = map[string]string{}
	}
	cp.headers[key] = value
	return cp
}

// ProviderOption merges a provider-specific option into the request payload.
func (p *PendingImage) ProviderOption(provider, key string, value any) *PendingImage {
	cp := p.clone()
	if cp.providerOptions == nil {
		cp.providerOptions = map[string]map[string]any{}
	}
	if cp.providerOptions[provider] == nil {
		cp.providerOptions[provider] = map[string]any{}
	}
	cp.providerOptions[provider][key] = value
	return cp
}

// Run executes the image generation request.
func (p *PendingImage) Run(ctx context.Context) (*ImageResponse, error) {
	reg := From(ctx)
	candidates, err := reg.resolveImageProviders(p.provider)
	if err != nil {
		return nil, err
	}

	resolvedAtts := make([]Attachment, len(p.attachments))
	for i, att := range p.attachments {
		if err := att.resolve(ctx, reg.basePath); err != nil {
			return nil, err
		}
		resolvedAtts[i] = att
	}
	var resolvedMask *Attachment
	if p.mask != nil {
		m := *p.mask
		if err := m.resolve(ctx, reg.basePath); err != nil {
			return nil, err
		}
		resolvedMask = &m
	}

	var lastErr error
	for idx, cand := range candidates {
		model := p.model
		if cand.model.tier == modelTierNamed && cand.model.id != "" {
			model = cand.model.id
		}
		if model == "" {
			model = cand.provider.DefaultImageModel()
		}

		mergedHeaders := maps.Clone(cand.headers)
		if mergedHeaders == nil {
			mergedHeaders = map[string]string{}
		}
		maps.Copy(mergedHeaders, p.headers)

		req := ImageRequest{
			Model:           model,
			Prompt:          p.prompt,
			Size:            p.size,
			Quality:         p.quality,
			Attachments:     resolvedAtts,
			Mask:            resolvedMask,
			ProviderOptions: mergeProviderOptions(p.providerOptions, cand.provider.Name()),
			Headers:         mergedHeaders,
			Timeout:         p.timeout,
		}

		started := time.Now()
		spanCtx, span := startSpan(ctx, "laravel.ai.image",
			attribute.String("gen_ai.system", cand.provider.Name()),
			attribute.String("gen_ai.request.model", model),
		)
		dispatchEvent(spanCtx, GeneratingImage{
			Provider: cand.provider.Name(),
			Model:    model,
			Prompt:   p.prompt,
		})

		var resp *ImageProviderResponse
		var callErr error
		if fake := reg.ImageFakeHook(); fake != nil {
			if r, handled, err := fake.GenerateImage(spanCtx, cand.provider.Name(), req); handled {
				resp, callErr = r, err
			}
		}
		if resp == nil && callErr == nil {
			resp, callErr = cand.provider.GenerateImage(spanCtx, req)
		}

		if callErr != nil {
			endSpan(span, callErr)
			dispatchEvent(spanCtx, ImageFailed{
				Provider: cand.provider.Name(),
				Model:    model,
				Err:      callErr,
				Duration: time.Since(started),
			})
			lastErr = callErr
			if idx < len(candidates)-1 && isFailoverEligible(callErr) {
				continue
			}
			return nil, callErr
		}

		resolvedModel := resp.Model
		if resolvedModel == "" {
			resolvedModel = model
		}
		endSpan(span, nil)
		dispatchEvent(spanCtx, ImageGenerated{
			Provider:   cand.provider.Name(),
			Model:      resolvedModel,
			ImageCount: len(resp.Images),
			Usage:      resp.Usage,
			Duration:   time.Since(started),
		})

		return &ImageResponse{
			Images:   resp.Images,
			Usage:    resp.Usage,
			Provider: cand.provider.Name(),
			Model:    resolvedModel,
		}, nil
	}
	return nil, lastErr
}
