package service

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/fikohc/memelo/youtube-service/conf"
)

func TestDownload_RequestError_DoesNotLeakApiKey(t *testing.T) {
	const apiKey = "secret-key-123"
	cases := map[string]string{
		"connection refused": "127.0.0.1:1",
		"invalid url":        "bad%zz",
	}
	for name, host := range cases {
		t.Run(name, func(t *testing.T) {
			d := &youTubeDownloaderImpl[string]{
				cfg:    &conf.YouTubeConfig{ApiHost: host, ApiKey: apiKey, VideoFormat: "720", MaxDuration: 10},
				client: &http.Client{},
				log:    slog.Default(),
			}

			_, err := d.Download(context.Background(), "https://youtu.be/x", nil)
			if err == nil {
				t.Fatal("expected a request error")
			}
			if strings.Contains(err.Error(), apiKey) {
				t.Errorf("error leaks the API key: %v", err)
			}
			if !strings.Contains(err.Error(), "apikey=REDACTED") {
				t.Errorf("error lost the request URL: %v", err)
			}
		})
	}
}
