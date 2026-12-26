package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/fikohc/memelo/auth-service/entity"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// ErrUsernameTaken: a login with this username (in any case) exists.
var ErrUsernameTaken = errors.New("username taken")

// pgUniqueViolation is Postgres' unique_violation SQLSTATE.
const pgUniqueViolation = "23505"

type IntegrationWebappBasicStorage interface {
	// FindByUsername finds the login whose username equals username ignoring
	// case; username must be lowercase.
	FindByUsername(ctx context.Context, username string) (*entity.IntegrationWebappBasic, error)
	// CreateUserWithLogin creates a user (with its own account) and its
	// username/password login in one transaction, returning the user's id.
	CreateUserWithLogin(ctx context.Context, username string, passwordHash string) (string, error)
}

type IntegrationWebappBasicStorageImpl struct {
	db *gorm.DB
}

func NewIntegrationWebappBasicStorage(db *gorm.DB) IntegrationWebappBasicStorage {
	return &IntegrationWebappBasicStorageImpl{db: db}
}

func (s *IntegrationWebappBasicStorageImpl) FindByUsername(ctx context.Context, username string) (*entity.IntegrationWebappBasic, error) {
	var link entity.IntegrationWebappBasic
	err := s.db.WithContext(ctx).
		Raw("SELECT id, user_id, username, password_hash FROM integration_webapp_basic WHERE lower(username) = ? LIMIT 1", username).
		Scan(&link).Error
	if err != nil {
		return nil, fmt.Errorf("find by username failed: %w", err)
	}
	if link.Id == "" {
		return nil, ErrNotFound
	}
	return &link, nil
}

func (s *IntegrationWebappBasicStorageImpl) CreateUserWithLogin(ctx context.Context, username string, passwordHash string) (string, error) {
	var userId string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Raw("INSERT INTO users DEFAULT VALUES RETURNING id").Scan(&userId).Error; err != nil {
			return fmt.Errorf("insert user failed: %w", err)
		}
		if err := tx.Exec(
			"INSERT INTO integration_webapp_basic (user_id, username, password_hash) VALUES (?, ?, ?)",
			userId, username, passwordHash,
		).Error; err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
				return ErrUsernameTaken
			}
			return fmt.Errorf("insert webapp basic login failed: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return userId, nil
}
