package functional_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
)

func TestWebappBasicAuthorize_CorrectCredentials_ReturnsOkWithPermissions(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()

	userId := seedUser(t, "PUBLISH")
	linkWebappBasic(t, userId, "alice", "correct-horse-battery-staple")

	resp, err := c.AuthorizeWebappBasic(ctx, "alice", "correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("authorize webapp basic: %v", err)
	}

	result := resp.GetResult()
	if result.GetStatus() != v1.AuthStatus_AUTH_STATUS_OK {
		t.Fatalf("expected status OK, got %v", result.GetStatus())
	}
	if result.GetUserId() != userId {
		t.Fatalf("expected user id %q, got %q", userId, result.GetUserId())
	}
	assertContainsAll(t, result.GetPermissions(), "PUBLISH")
}

func TestWebappBasicAuthorize_WrongPassword_ReturnsNotFound(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()

	userId := seedUser(t, "PUBLISH")
	linkWebappBasic(t, userId, "bob", "correct-password")

	resp, err := c.AuthorizeWebappBasic(ctx, "bob", "wrong-password")
	if err != nil {
		t.Fatalf("authorize webapp basic: %v", err)
	}

	result := resp.GetResult()
	if result.GetStatus() != v1.AuthStatus_AUTH_STATUS_NOT_FOUND {
		t.Fatalf("expected status NOT_FOUND for a wrong password, got %v", result.GetStatus())
	}
	if len(result.GetPermissions()) != 0 {
		t.Fatalf("expected no permissions for a rejected login, got %v", result.GetPermissions())
	}
}

func TestWebappBasicAuthorize_UnknownUsername_ReturnsNotFound(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()

	resp, err := c.AuthorizeWebappBasic(ctx, "nobody", "irrelevant")
	if err != nil {
		t.Fatalf("authorize webapp basic: %v", err)
	}

	result := resp.GetResult()
	if result.GetStatus() != v1.AuthStatus_AUTH_STATUS_NOT_FOUND {
		t.Fatalf("expected status NOT_FOUND for an unknown username, got %v", result.GetStatus())
	}
}

func TestWebappBasicRegister_CreatesUserWithOwnAccountAndNoPermissions(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()

	first, err := c.RegisterWebappBasic(ctx, "  Carol ", "long-enough-password")
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	r := first.GetResult()
	if r.GetStatus() != v1.AuthStatus_AUTH_STATUS_OK || r.GetUserId() == "" || r.GetAccountId() == "" {
		t.Fatalf("expected an OK result with user and account ids, got %v", r)
	}
	if len(r.GetPermissions()) != 0 {
		t.Fatalf("expected no permissions, got %v", r.GetPermissions())
	}

	second, err := c.RegisterWebappBasic(ctx, "dave", "another-password")
	if err != nil {
		t.Fatalf("register second: %v", err)
	}
	if second.GetResult().GetAccountId() == r.GetAccountId() {
		t.Fatalf("expected distinct accounts, both got %q", r.GetAccountId())
	}

	// The username is stored lowercase and logs in in any case.
	login, err := c.AuthorizeWebappBasic(ctx, "CAROL", "long-enough-password")
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if login.GetResult().GetStatus() != v1.AuthStatus_AUTH_STATUS_OK || login.GetResult().GetUserId() != r.GetUserId() {
		t.Fatalf("expected login as the registered user, got %v", login.GetResult())
	}
}

func TestWebappBasicRegister_TakenUsername_ReturnsAlreadyExists(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()

	if _, err := c.RegisterWebappBasic(ctx, "erin", "long-enough-password"); err != nil {
		t.Fatalf("register: %v", err)
	}
	_, err := c.RegisterWebappBasic(ctx, "Erin", "other-password")
	if connect.CodeOf(err) != connect.CodeAlreadyExists {
		t.Fatalf("expected AlreadyExists for a taken username in another case, got %v", err)
	}

	// A hand-made login with a mixed-case username is taken too.
	linkWebappBasic(t, seedUser(t), "Frank", "long-enough-password")
	_, err = c.RegisterWebappBasic(ctx, "frank", "long-enough-password")
	if connect.CodeOf(err) != connect.CodeAlreadyExists {
		t.Fatalf("expected AlreadyExists for a mixed-case existing login, got %v", err)
	}

	var users int
	if err := testSqlDb.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&users); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if users != 2 {
		t.Fatalf("expected the failed registrations to create no user, got %d users", users)
	}
}

func TestWebappBasicRegister_BadCredentials_ReturnsInvalidArgument(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()

	cases := map[string][2]string{
		"short username":    {"ab", "long-enough-password"},
		"bad characters":    {"bad name", "long-enough-password"},
		"long username":     {strings.Repeat("a", 33), "long-enough-password"},
		"short password":    {"grace", "short"},
		"too long password": {"heidi", strings.Repeat("p", 73)},
	}
	for name, cred := range cases {
		_, err := c.RegisterWebappBasic(ctx, cred[0], cred[1])
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: expected InvalidArgument, got %v", name, err)
			continue
		}
		// The message is the bare reason, to be shown to the user.
		var ce *connect.Error
		if !errors.As(err, &ce) || strings.Contains(ce.Message(), "invalid credentials") || ce.Message() == "" {
			t.Errorf("%s: message = %q, want the bare reason", name, ce.Message())
		}
	}
}
