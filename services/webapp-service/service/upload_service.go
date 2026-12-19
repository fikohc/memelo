package service

import (
	"context"
	"fmt"
	"time"

	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/webapp/conf"
	"github.com/golang-jwt/jwt/v5"
)

type GetUploadUrlResult struct {
	UploadUrl  string            `json:"upload_url"`
	FormFields map[string]string `json:"form_fields"`
	Token      string            `json:"token"`
}

// UploadService gives the browser a presigned upload into the temp bucket and
// a signed token naming it; a job created from the token owns the upload.
type UploadService interface {
	GetUploadUrl(ctx context.Context, mime string, size int64) (*GetUploadUrlResult, error)
	DecodeUploadToken(tokenStr string) (s3path, mime string, err error)
}

type uploadService struct {
	tmp       commonservice.TmpDataService
	jwtSecret []byte
}

func NewUploadService(tmp commonservice.TmpDataService, cfg *conf.Config) (UploadService, error) {
	return &uploadService{
		tmp:       tmp,
		jwtSecret: []byte(cfg.Jwt.Secret),
	}, nil
}

func (s *uploadService) GetUploadUrl(ctx context.Context, mime string, size int64) (*GetUploadUrlResult, error) {
	result, err := s.tmp.GetUploadUrl(ctx, mime, size)
	if err != nil {
		return nil, fmt.Errorf("get upload url: %w", err)
	}

	claims := jwt.MapClaims{
		"s3path": result.S3Path,
		"mime":   mime,
		"exp":    time.Now().Add(6 * time.Hour).Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(s.jwtSecret)
	if err != nil {
		return nil, fmt.Errorf("sign token: %w", err)
	}

	return &GetUploadUrlResult{
		UploadUrl:  result.URL,
		FormFields: result.FormFields,
		Token:      signed,
	}, nil
}

func (s *uploadService) DecodeUploadToken(tokenStr string) (string, string, error) {
	token, err := jwt.Parse(tokenStr,
		func(t *jwt.Token) (interface{}, error) {
			if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
			}
			return s.jwtSecret, nil
		})
	if err != nil || !token.Valid {
		return "", "", fmt.Errorf("invalid token: %w", err)
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return "", "", fmt.Errorf("invalid token claims")
	}

	s3path, ok := claims["s3path"].(string)
	if !ok || s3path == "" {
		return "", "", fmt.Errorf("missing s3path claim")
	}
	mime, ok := claims["mime"].(string)
	if !ok || mime == "" {
		return "", "", fmt.Errorf("missing mime claim")
	}

	return s3path, mime, nil
}
