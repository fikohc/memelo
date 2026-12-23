package storage

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/fikohc/memelo/common/config"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func TestPresigner_PublicEndpoint_SignsForIt(t *testing.T) {
	cfg := &config.MediaStorageConfig{Endpoint: "minio:9000", PublicEndpoint: "localhost:9000", AccessKey: "a", SecretKey: "b"}
	internal, err := minio.New(cfg.Endpoint, &minio.Options{Creds: credentials.NewStaticV4("a", "b", "")})
	if err != nil {
		t.Fatal(err)
	}
	p, err := newPresigner(cfg, internal)
	if err != nil {
		t.Fatal(err)
	}
	// No request is made: the region is fixed, so this works offline.
	u, err := p.PresignedGetObject(context.Background(), "bucket", "a/b.jpg", time.Hour, url.Values{})
	if err != nil {
		t.Fatalf("presign: %v", err)
	}
	if u.Host != "localhost:9000" || u.Path != "/bucket/a/b.jpg" {
		t.Fatalf("url = %s, want it on localhost:9000", u)
	}
}

func TestPresigner_NoPublicEndpoint_IsTheClient(t *testing.T) {
	cfg := &config.MediaStorageConfig{Endpoint: "minio:9000"}
	internal, err := minio.New(cfg.Endpoint, &minio.Options{Creds: credentials.NewStaticV4("a", "b", "")})
	if err != nil {
		t.Fatal(err)
	}
	if p, err := newPresigner(cfg, internal); err != nil || p != internal {
		t.Fatalf("presigner = %p (%v), want the client itself", p, err)
	}
}
