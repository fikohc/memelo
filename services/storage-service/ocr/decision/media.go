package decision

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"

	"github.com/fikohc/memelo/common/temp"
)

// Media is the image of a tagging request: a URL the provider fetches, or,
// when there is none, the bytes base64-encoded.
type Media struct {
	Url      string
	Base64   string
	MimeType string
}

// DataURL is the media as one URL: Url, or a base64 data URL.
func (m Media) DataURL() string {
	if m.Url != "" {
		return m.Url
	}
	return "data:" + m.MimeType + ";base64," + m.Base64
}

// URLPolicy returns the presigned URL of S3-backed data when the provider
// can fetch it, else "" and why not, so the data is sent instead.
type URLPolicy func(ctx context.Context, data temp.S3BackedData) (url string, fallback string)

// GcsOnly is for the Gemini API, which fetches Google Cloud Storage objects
// only. Data elsewhere (e.g. a local MinIO) gets no URL; it is checked
// before one is made.
func GcsOnly(ctx context.Context, data temp.S3BackedData) (string, string) {
	if !data.IsGsSupported() {
		return "", "not in Google Cloud Storage"
	}
	return presigned(ctx, data)
}

// PublicHTTPS is for providers that fetch URLs themselves (OpenRouter): the
// URL must be https and its host public, never a local or internal address.
func PublicHTTPS(ctx context.Context, data temp.S3BackedData) (string, string) {
	u, reason := presigned(ctx, data)
	if u == "" {
		return "", reason
	}
	if reason := notPublicHTTPS(u); reason != "" {
		return "", reason
	}
	return u, ""
}

func presigned(ctx context.Context, data temp.S3BackedData) (string, string) {
	u, err := data.GetPresignedUrl(ctx)
	if err != nil {
		return "", "no presigned url: " + err.Error()
	}
	if u == "" {
		return "", "no presigned url"
	}
	return u, ""
}

// internalSuffixes are host suffixes that never resolve on the internet.
var internalSuffixes = []string{".local", ".localhost", ".internal", ".lan", ".home.arpa", ".svc", ".cluster.local"}

// notPublicHTTPS is why rawUrl can't be fetched by an outside service, ""
// when it can. It needs no DNS lookup: hosts are judged by their name.
func notPublicHTTPS(rawUrl string) string {
	u, err := url.Parse(rawUrl)
	if err != nil {
		return "unparsable url"
	}
	if u.Scheme != "https" {
		return "not https (" + u.Scheme + ")"
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return "no host"
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			return "host " + host + " is not a public address"
		}
		return ""
	}
	if host == "localhost" || !strings.Contains(host, ".") {
		return "host " + host + " is not a public name"
	}
	for _, s := range internalSuffixes {
		if strings.HasSuffix(host, s) {
			return "host " + host + " is internal"
		}
	}
	return ""
}

// MediaOf is a presigned URL of S3-backed data the provider can fetch
// (policy), so the image does not go through the request; other data is read
// and base64-encoded. Every fallback of S3 data is logged with its reason.
func MediaOf(ctx context.Context, data temp.Data, mimeType string, policy URLPolicy, log *slog.Logger) (Media, error) {
	if s3data, ok := data.(temp.S3BackedData); ok {
		u, fallback := policy(ctx, s3data)
		if u != "" {
			log.InfoContext(ctx, "tagging image by presigned url")
			return Media{Url: u, MimeType: mimeType}, nil
		}
		log.WarnContext(ctx, "tagging image: presigned url not usable, sending it inline", "reason", fallback)
	}
	raw, err := data.ReadAll()
	if err != nil {
		return Media{}, fmt.Errorf("tagging: read image: %w", err)
	}
	return Media{Base64: base64.StdEncoding.EncodeToString(raw), MimeType: mimeType}, nil
}
