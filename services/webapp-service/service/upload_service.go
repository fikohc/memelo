package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/fikohc/memelo/common/helper"
	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/webapp/conf"
	"github.com/golang-jwt/jwt/v5"
)

type GetUploadUrlResult struct {
	UploadUrl  string            `json:"upload_url"`
	FormFields map[string]string `json:"form_fields"`
	Token      string            `json:"token"`
}

type UploadService interface {
	GetUploadUrl(ctx context.Context, mime string, size int64) (*GetUploadUrlResult, error)
	ParseByToken(ctx context.Context, accountId, token string) (*MemeResult, error)
	UpdateMediaByS3Path(ctx context.Context, accountId, id string, params UpdateParams) (*MemeResult, error)
	DecodeUploadToken(tokenStr string) (s3path, mime string, err error)
}

type uploadService struct {
	tmp       commonservice.TmpDataService
	proxy     StorageProxy
	jwtSecret []byte
	log       *slog.Logger
}

func NewUploadService(tmp commonservice.TmpDataService, proxy StorageProxy, cfg *conf.Config) (UploadService, error) {
	return &uploadService{
		tmp:       tmp,
		proxy:     proxy,
		jwtSecret: []byte(cfg.Jwt.Secret),
		log:       slog.With("service", "upload_service"),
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

func (s *uploadService) ParseByToken(ctx context.Context, accountId, tokenStr string) (*MemeResult, error) {
	s3path, mime, err := s.DecodeUploadToken(tokenStr)
	if err != nil {
		return nil, err
	}

	upload, err := s.tmp.WrapInternalS3Path(ctx, s3path)
	if err != nil {
		return nil, fmt.Errorf("wrap upload: %w", err)
	}
	// storage-service copies the media and does not take ownership of the upload.
	defer helper.QuietClose(upload, s.log)

	return s.proxy.UploadByS3Path(ctx, accountId, s3path, mime)
}

// UpdateMediaByS3Path updates the meme with the uploaded media set in params,
// then deletes the uploads: storage-service copies the media and does not take ownership.
func (s *uploadService) UpdateMediaByS3Path(ctx context.Context, accountId, id string, params UpdateParams) (*MemeResult, error) {
	for _, s3path := range []*string{params.OriginalS3Path, params.ThumbnailS3Path} {
		if s3path == nil {
			continue
		}
		upload, err := s.tmp.WrapInternalS3Path(ctx, *s3path)
		if err != nil {
			return nil, fmt.Errorf("wrap upload: %w", err)
		}
		defer helper.QuietClose(upload, s.log)
	}

	return s.proxy.UpdateMeme(ctx, accountId, id, params)
}
