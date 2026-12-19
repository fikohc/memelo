package service

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestDecodeUploadToken(t *testing.T) {
	s := &uploadService{jwtSecret: []byte("secret")}
	sign := func(secret string, claims jwt.MapClaims) string {
		tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	exp := time.Now().Add(time.Hour).Unix()

	path, mime, err := s.DecodeUploadToken(sign("secret", jwt.MapClaims{"s3path": "uploads/a.jpg", "mime": "image/jpeg", "exp": exp}))
	if err != nil || path != "uploads/a.jpg" || mime != "image/jpeg" {
		t.Errorf("valid token: %q %q %v", path, mime, err)
	}
	for name, tok := range map[string]string{
		"wrong secret": sign("other", jwt.MapClaims{"s3path": "a", "mime": "image/jpeg", "exp": exp}),
		"expired":      sign("secret", jwt.MapClaims{"s3path": "a", "mime": "image/jpeg", "exp": time.Now().Add(-time.Hour).Unix()}),
		"garbage":      "not-a-token",
	} {
		if _, _, err := s.DecodeUploadToken(tok); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
