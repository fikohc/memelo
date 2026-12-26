package service

import (
	"errors"
	"testing"
	"time"

	"github.com/fikohc/memelo/webapp/conf"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func testSessions(secret string, ttlHours int) *sessionService {
	cfg := &conf.Config{Jwt: &conf.JwtConfig{Secret: secret, SessionTtlHours: ttlHours}}
	return NewSessionService(cfg).(*sessionService)
}

var bob = Principal{UserId: uuid.New(), AccountId: uuid.New(), Username: "bob"}

func TestSession_RoundTrip(t *testing.T) {
	s := testSessions("secret", 2)
	token, expires, err := s.Issue(bob)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(expires); d < time.Hour+59*time.Minute || d > 2*time.Hour {
		t.Errorf("expires in %s, want 2h", d)
	}
	got, err := s.Parse(token)
	if err != nil {
		t.Fatal(err)
	}
	if *got != bob {
		t.Errorf("principal = %+v, want %+v", *got, bob)
	}
}

func TestSession_DefaultTtl(t *testing.T) {
	_, expires, err := testSessions("secret", 0).Issue(bob)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(expires); d < (conf.DefaultSessionTtlHours-1)*time.Hour {
		t.Errorf("expires in %s, want %dh", d, conf.DefaultSessionTtlHours)
	}
}

func TestSession_Expired(t *testing.T) {
	s := testSessions("secret", 1)
	token, _, err := s.Issue(bob)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := s.Parse(token); !errors.Is(err, ErrInvalidSession) {
		t.Errorf("err = %v, want ErrInvalidSession", err)
	}
}

func TestSession_OtherSecret(t *testing.T) {
	token, _, err := testSessions("secret", 1).Issue(bob)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testSessions("other", 1).Parse(token); !errors.Is(err, ErrInvalidSession) {
		t.Errorf("err = %v, want ErrInvalidSession", err)
	}
}

// An upload token is signed with the same secret but is no session.
func TestSession_UploadTokenIsNoSession(t *testing.T) {
	upload, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"s3path": "uploads/x.jpg",
		"mime":   "image/jpeg",
		"sub":    bob.UserId.String(),
		"acc":    bob.AccountId.String(),
		"exp":    time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testSessions("secret", 1).Parse(upload); !errors.Is(err, ErrInvalidSession) {
		t.Errorf("err = %v, want ErrInvalidSession", err)
	}
}

// A session token is no upload token either.
func TestSession_SessionTokenIsNoUploadToken(t *testing.T) {
	token, _, err := testSessions("secret", 1).Issue(bob)
	if err != nil {
		t.Fatal(err)
	}
	upload := &uploadService{jwtSecret: []byte("secret")}
	if _, _, err := upload.DecodeUploadToken(token); err == nil {
		t.Error("a session token decoded as an upload token")
	}
}

func TestAccounts(t *testing.T) {
	public := "00000000-0000-0000-0000-000000000000"
	a, err := NewAccounts(&conf.Config{Account: &conf.AccountConfig{Id: public}})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Read(nil); len(got) != 1 || got[0] != public {
		t.Errorf("anonymous read = %v", got)
	}
	if got := a.Read(&bob); len(got) != 2 || got[0] != bob.AccountId.String() || got[1] != public {
		t.Errorf("user read = %v", got)
	}
	if got := a.Write(bob); len(got) != 1 || got[0] != bob.AccountId.String() {
		t.Errorf("write = %v", got)
	}
	if !a.Owns(&bob, bob.AccountId.String()) || a.Owns(&bob, public) || a.Owns(nil, public) {
		t.Error("owns is wrong")
	}
}
