package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/actindo/actindo-cli/internal/auth"
	"github.com/actindo/actindo-cli/internal/errs"
)

func TestAuthStatusFromServer(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "auth", "status", "--json")
	mustCode(t, r, 0)
	var s authStatus
	if err := json.Unmarshal([]byte(r.out), &s); err != nil {
		t.Fatal(err)
	}
	if !s.SignedIn || s.Source != "server" || s.User.Username != "casey@example.com" || s.Tenant != "shop.example.com" ||
		s.LoginID != "login-1" || s.LoginExpiresAt == nil || s.LoginExpiresAt.Year() != 2027 || s.SignedInAt == nil ||
		s.Granted == nil || !s.Granted.ReadOnly || s.Granted.AllRights || len(s.Granted.Scopes) != 1 || s.Restriction != nil {
		t.Fatalf("status %s", r.out)
	}
	if got := e.fake.last(); got.Path != currentLoginPath || got.Header.Get("Authorization") != "Bearer access-1" {
		t.Fatalf("asked %s with %q", got.Path, got.Header.Get("Authorization"))
	}

	e.tty = true
	r = e.run("", "auth", "status")
	mustCode(t, r, 0)
	for _, want := range []string{"User:         Casey Lee (casey@example.com)", "Tenant:       shop.example.com",
		"Restriction:  read-only; scopes: widgets.items.read (granted)", "Login ends:"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("status lacks %q:\n%s", want, r.out)
		}
	}
	if strings.Contains(r.out, "Requested:") {
		t.Errorf("status shows the requested restriction next to the granted one:\n%s", r.out)
	}
}

func TestAuthStatusAllRights(t *testing.T) {
	e := newEnv(t)
	e.fake.loginBody = `{"user":{"username":"casey@example.com","displayName":"casey@example.com"},"tenant":{"host":"x"},"client":null,
		  "loginId":"l","restriction":{"readOnly":false,"scopes":null},"authorizedAt":"2026-12-13T09:00:00Z",
		  "tokenExpiresAt":"2026-12-13T10:00:00Z","loginExpiresAt":"2027-03-13T09:00:00Z"}`
	r := e.run("", "auth", "status", "--json")
	mustCode(t, r, 0)
	var s authStatus
	_ = json.Unmarshal([]byte(r.out), &s)
	if s.Granted == nil || !s.Granted.AllRights || s.Granted.ReadOnly || s.Granted.Scopes == nil || len(s.Granted.Scopes) != 0 {
		t.Fatalf("status %s", r.out)
	}
	e.tty = true
	r = e.run("", "auth", "status")
	if !strings.Contains(r.out, "Restriction:  all your rights (granted)") || !strings.Contains(r.out, "User:         casey@example.com\n") {
		t.Fatalf("%s", r.out)
	}
}

func TestAuthStatusOnLegacyInstance(t *testing.T) {
	e := newEnv(t)
	e.fake.legacy = true
	r := e.run("", "auth", "status", "--json")
	mustCode(t, r, 0)
	var s authStatus
	_ = json.Unmarshal([]byte(r.out), &s)
	if !s.SignedIn || s.Source != "local" || s.Granted != nil || s.Restriction == nil || !s.Restriction.ReadOnly ||
		len(s.Restriction.Scopes) != 1 || s.TokenExpiresAt == nil {
		t.Fatalf("status %s", r.out)
	}
	e.tty = true
	r = e.run("", "auth", "status")
	if !strings.Contains(r.out, "Requested:    read-only; scopes: widgets.items.read (as preselected") {
		t.Fatalf("%s", r.out)
	}
}

func TestAuthStatusLoginEnded(t *testing.T) {
	e := newEnv(t)
	e.fake.loginEnded = true
	r := e.run("", "auth", "status", "--json")
	mustCode(t, r, errs.ExitAuth)
	var s authStatus
	_ = json.Unmarshal([]byte(r.out), &s)
	if s.SignedIn || s.Problem != "CORE.AUTH.EXPIRED_TOKEN" {
		t.Fatalf("status %s", r.out)
	}
	// The login's refresh token no longer works either.
	e.fake.loginEnded = false
	e.fake.mu.Lock()
	e.fake.refresh = "ended"
	e.fake.access = "ended"
	e.fake.mu.Unlock()
	r = e.run("", "auth", "status", "--json")
	mustCode(t, r, errs.ExitAuth)
	if problemCode(t, r.err) != "CLI.AUTH.LOGIN_EXPIRED" {
		t.Fatal(r.err)
	}
	_ = e.store.Delete("default")
	mustCode(t, e.run("", "auth", "status", "--json"), errs.ExitAuth)
}

func TestLogoutRevokesTheLogin(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "logout")
	mustCode(t, r, 0)
	f := e.fake.revocations
	if f.Get("token") != "refresh-1" || f.Get("token_type_hint") != "refresh_token" || f.Get("client_id") != auth.ClientID {
		t.Fatalf("revocation %v", f)
	}
	if !strings.Contains(r.err, "ended the login") {
		t.Fatalf("stderr %q", r.err)
	}
	if _, err := e.store.Get("default"); !errors.Is(err, auth.ErrNoTokens) {
		t.Fatal("tokens kept after logout")
	}
	if e.fake.refresh != "revoked" {
		t.Fatal("login not ended on the server")
	}
	r = e.run("", "logout")
	mustCode(t, r, 0)
	if !strings.Contains(r.err, "holds no tokens") {
		t.Fatalf("stderr %q", r.err)
	}
}

func TestLogoutWithoutRevocation(t *testing.T) {
	e := newEnv(t)
	e.fake.legacy = true
	r := e.run("", "logout")
	mustCode(t, r, 0)
	if e.fake.revocations != nil || !strings.Contains(r.err, "offers no revocation") || !strings.Contains(r.err, "Connected apps") {
		t.Fatalf("revocations %v, stderr %q", e.fake.revocations, r.err)
	}
	if _, err := e.store.Get("default"); !errors.Is(err, auth.ErrNoTokens) {
		t.Fatal("tokens kept after logout")
	}
}

func TestLogoutWhenRevocationFails(t *testing.T) {
	e := newEnv(t)
	e.fake.revokeStatus = http.StatusServiceUnavailable
	r := e.run("", "logout")
	mustCode(t, r, 0)
	if !strings.Contains(r.err, "could not be ended") || !strings.Contains(r.err, "Connected apps") {
		t.Fatalf("stderr %q", r.err)
	}
	if _, err := e.store.Get("default"); !errors.Is(err, auth.ErrNoTokens) {
		t.Fatal("tokens kept after logout")
	}

	// An unreachable instance: the tokens still go.
	e = newEnv(t)
	e.fake.srv.Close()
	r = e.run("", "logout")
	mustCode(t, r, 0)
	if !strings.Contains(r.err, "could not be ended") {
		t.Fatalf("stderr %q", r.err)
	}
	if _, err := e.store.Get("default"); !errors.Is(err, auth.ErrNoTokens) {
		t.Fatal("tokens kept after logout")
	}
}
