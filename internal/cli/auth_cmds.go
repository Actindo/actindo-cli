package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/actindo/actindo-cli/internal/api"
	"github.com/actindo/actindo-cli/internal/auth"
	"github.com/actindo/actindo-cli/internal/config"
	"github.com/actindo/actindo-cli/internal/errs"
)

// loginTimeout bounds how long the CLI waits for the browser sign-in.
const loginTimeout = 10 * time.Minute

func (a *App) newLoginCmd() *cobra.Command {
	var noBrowser, readOnly bool
	var scopes []string
	cmd := &cobra.Command{
		Use:   "login [https://<prefix>.actindo.com]",
		Short: "Sign in to a coreAI instance",
		Long: `Sign in to a coreAI instance with authorization code + PKCE.

The browser opens the instance's sign-in; the code comes back to this machine
on http://127.0.0.1:<random port>/callback. With --no-browser the CLI prints
the sign-in URL instead: open it anywhere, sign in, and paste the code the
page shows (or the page's whole URL) into the CLI.

--read-only and --scopes preselect a restricted login. You confirm the
restriction on the consent screen and can narrow it there further. For
agents, use a read-only or restricted login.

Tokens are stored in the OS keychain under the profile (--profile or
$ACTINDO_PROFILE, default "default") and refreshed automatically. Without a
host the profile's host is used again.`,
		Example: `  actindo login https://shop.actindo.com
  actindo login https://shop.actindo.com --read-only
  actindo login https://shop.actindo.com --scopes material.materials.read,orders.orders.read
  actindo --profile staging login https://shop-staging.actindo.com --no-browser`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, p, f, err := a.profile()
			if err != nil {
				return err
			}
			raw := ""
			if len(args) == 1 {
				raw = args[0]
			} else if p != nil {
				raw = p.Host
			}
			if raw == "" {
				return errs.Usage("which instance? run: actindo login https://<prefix>.actindo.com")
			}
			origin, err := auth.NormalizeOrigin(raw)
			if err != nil {
				return err
			}
			for _, s := range scopes {
				if strings.ContainsAny(s, " \t") || s == "" {
					return errs.Usage("invalid scope %q", s)
				}
			}
			ctx, cancel := contextWithTimeout(cmd.Context(), loginTimeout)
			defer cancel()
			oc := a.oauthClient(origin)
			meta, err := oc.Discover(ctx)
			if err != nil {
				return err
			}
			req := auth.AuthorizeRequest{State: auth.NewState(), PKCE: auth.NewPKCE(), ReadOnly: readOnly, Scopes: scopes}
			var code string
			if noBrowser {
				req.RedirectURI = origin + auth.PasteCodePath
				u := auth.AuthorizeURL(meta, req)
				a.infof("Open this URL in a browser, sign in, and paste the code shown at the end:\n\n  %s\n", u)
				if a.StdinTTY {
					_, _ = fmt.Fprint(a.Stderr, "Code: ")
				}
				line, rerr := bufio.NewReader(a.Stdin).ReadString('\n')
				if rerr != nil && !errors.Is(rerr, io.EOF) {
					return rerr
				}
				code, err = auth.ParsePasted(line, req.State, meta.Issuer)
				if err != nil {
					return err
				}
			} else {
				lb, err := auth.StartLoopback(req.State, meta.Issuer)
				if err != nil {
					return err
				}
				req.RedirectURI = lb.RedirectURI
				u := auth.AuthorizeURL(meta, req)
				if berr := a.openBrowser(u); berr != nil {
					a.infof("Open this URL in a browser to sign in:\n\n  %s\n", u)
				} else {
					a.infof("Opened the browser to sign in. If it did not open, visit:\n\n  %s\n", u)
				}
				a.infof("Waiting for the sign-in to finish…")
				code, err = lb.Wait(ctx)
				if err != nil {
					return err
				}
			}
			tokens, err := oc.Exchange(ctx, meta, code, req.PKCE.Verifier, req.RedirectURI)
			if err != nil {
				return err
			}
			st, err := a.store()
			if err != nil {
				return err
			}
			if err := st.Set(name, tokens); err != nil {
				return err
			}
			f.Profiles[name] = &config.Profile{Host: origin, ReadOnly: readOnly, Scopes: scopes, SignedInAt: time.Now().UTC().Truncate(time.Second)}
			if err := f.Save(); err != nil {
				return err
			}
			a.infof("Signed in to %s (profile %q). %s", origin, name, restrictionText(f.Profiles[name]))
			return nil
		},
	}
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the sign-in URL and read the code from the paste-code page")
	cmd.Flags().BoolVar(&readOnly, "read-only", false, "preselect a read-only login (no state-changing request)")
	cmd.Flags().StringSliceVar(&scopes, "scopes", nil, "preselect a scope limit, e.g. material.materials.read,orders.orders.read")
	return cmd
}

func restrictionText(p *config.Profile) string {
	var parts []string
	if p.ReadOnly {
		parts = append(parts, "read-only")
	}
	if len(p.Scopes) > 0 {
		parts = append(parts, "scopes "+strings.Join(p.Scopes, ", "))
	}
	if len(parts) == 0 {
		return "Requested: all your rights (narrowed on the consent screen if you chose so)."
	}
	return "Requested restriction: " + strings.Join(parts, "; ") + " (the consent screen may have narrowed it further)."
}

// logoutTimeout bounds how long logout waits for the instance to end the login.
const logoutTimeout = 30 * time.Second

func (a *App) newLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "End the login and remove the profile's tokens from this machine",
		Long: `End the login on the instance and remove the profile's tokens from the OS
keychain.

The CLI sends the refresh token to the instance's revocation endpoint, which
ends the whole login: it disappears from Connected apps in coreAI. If the
instance cannot be reached, or does not offer revocation, the tokens are
still removed here, and the login stays under Connected apps until it
expires; end it there to revoke it at once.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			name, p, _, err := a.profile()
			if err != nil {
				return err
			}
			st, err := a.store()
			if err != nil {
				return err
			}
			host := "(no host)"
			if p != nil && p.Host != "" {
				host = p.Host
			}
			tokens, terr := st.Get(name)
			if errors.Is(terr, auth.ErrNoTokens) {
				a.infof("Profile %q holds no tokens on this machine; nothing to sign out of.", name)
				return nil
			}
			attempted := terr == nil && p != nil && p.Host != ""
			var revokeErr error
			offered := true
			if attempted {
				offered, revokeErr = a.revoke(cmd.Context(), p.Host, tokens)
			}
			if err := st.Delete(name); err != nil {
				return err
			}
			switch {
			case attempted && offered && revokeErr == nil:
				a.infof("Signed out of %s (profile %q) and ended the login.", host, name)
			case attempted && !offered:
				a.infof("Signed out of %s (profile %q). The instance offers no revocation, so the login stays under Connected apps in coreAI until it expires; end it there to revoke it now.", host, name)
			default:
				reason := "no host or token to end it with"
				if revokeErr != nil {
					reason = problemText(revokeErr)
				}
				a.infof("Removed the tokens of profile %q from this machine, but the login could not be ended on %s (%s). It stays active until it expires; end it under Connected apps in coreAI to revoke it now.", name, host, reason)
			}
			return nil
		},
	}
}

// revoke ends the login behind the tokens. It reports whether the instance
// offers revocation, and why ending the login failed.
func (a *App) revoke(parent context.Context, origin string, t *auth.Tokens) (bool, error) {
	ctx, cancel := contextWithTimeout(parent, logoutTimeout)
	defer cancel()
	oc := a.oauthClient(origin)
	meta, err := oc.Discover(ctx)
	if err != nil {
		return true, err
	}
	if meta.RevocationEndpoint == "" {
		return false, nil
	}
	token, hint := t.RefreshToken, "refresh_token"
	if token == "" {
		token, hint = t.AccessToken, "access_token"
	}
	return true, oc.Revoke(ctx, meta, token, hint)
}

func problemText(err error) string {
	var e *errs.Error
	if errors.As(err, &e) {
		return strings.TrimSpace(e.Problem.Code + ": " + e.Problem.Detail)
	}
	return err.Error()
}

type restriction struct {
	ReadOnly bool     `json:"readOnly"`
	Scopes   []string `json:"scopes"`
}

// grantedRestriction is the restriction the instance reports for the login.
type grantedRestriction struct {
	ReadOnly bool `json:"readOnly"`
	// Scopes the login may use; empty with AllRights.
	Scopes []string `json:"scopes"`
	// AllRights means no scope limit: the login has all of the user's rights.
	AllRights bool `json:"allRights"`
}

type loginUser struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName,omitempty"`
	IdentityID  string `json:"identityId,omitempty"`
}

type authStatus struct {
	Profile        string              `json:"profile"`
	Host           string              `json:"host,omitempty"`
	SignedIn       bool                `json:"signedIn"`
	Source         string              `json:"source,omitempty"` // "server" or "local"
	User           *loginUser          `json:"user,omitempty"`
	Tenant         string              `json:"tenant,omitempty"`
	LoginID        string              `json:"loginId,omitempty"`
	SignedInAt     *time.Time          `json:"signedInAt,omitempty"`
	TokenExpiresAt *time.Time          `json:"accessTokenExpiresAt,omitempty"`
	LoginExpiresAt *time.Time          `json:"loginExpiresAt,omitempty"`
	Granted        *grantedRestriction `json:"grantedRestriction,omitempty"`
	Restriction    *restriction        `json:"requestedRestriction,omitempty"`
	Problem        string              `json:"problem,omitempty"`
	Profiles       []string            `json:"profiles"`
}

// currentLogin is GET /api/v1/identity/login.
type currentLogin struct {
	User   loginUser `json:"user"`
	Tenant struct {
		Host string `json:"host"`
	} `json:"tenant"`
	LoginID     string `json:"loginId"`
	Restriction struct {
		ReadOnly bool     `json:"readOnly"`
		Scopes   []string `json:"scopes"` // null: all of the user's rights
	} `json:"restriction"`
	AuthorizedAt   time.Time `json:"authorizedAt"`
	TokenExpiresAt time.Time `json:"tokenExpiresAt"`
	LoginExpiresAt time.Time `json:"loginExpiresAt"`
}

const currentLoginPath = "/api/v1/identity/login"

func (a *App) newAuthCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Show and manage sign-in",
		Args:  groupArgs,
		RunE:  showHelp,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show who is signed in, the login's restriction and when it ends",
		Long: `Show the profile's instance and what the instance reports for the login: the
user, the tenant, the restriction granted at consent (read-only, scopes or
all your rights), when the access token expires and when the login ends.

The status asks the instance, so it also tells whether the login is still
valid; an expired access token is refreshed first. Exits with the auth exit
code (3) when the profile is not signed in or the login has ended.

An instance that does not report the login yet gets the restriction requested
at sign-in instead ("requestedRestriction"; the consent screen may have
narrowed it).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			name, p, f, err := a.profile()
			if err != nil {
				return err
			}
			s := authStatus{Profile: name, Profiles: f.Names()}
			if s.Profiles == nil {
				s.Profiles = []string{}
			}
			var statusErr error
			if p == nil || p.Host == "" {
				statusErr = errs.Auth("CLI.AUTH.NOT_SIGNED_IN", "profile %q is not signed in", name)
			} else {
				s.Host = p.Host
				statusErr = a.loginStatus(cmd.Context(), p, &s)
			}
			if statusErr != nil {
				var e *errs.Error
				if errors.As(statusErr, &e) {
					s.Problem = e.Problem.Code
				} else {
					s.Problem = statusErr.Error()
				}
			}
			if err := a.printStatus(s); err != nil {
				return err
			}
			return statusErr
		},
	})
	return cmd
}

// loginStatus fills the status from the instance's report of the login, or
// from local data on an instance that does not report it.
func (a *App) loginStatus(ctx context.Context, p *config.Profile, s *authStatus) error {
	client, err := a.apiClient()
	if err != nil {
		return err
	}
	resp, err := client.Do(ctx, &api.Request{Method: http.MethodGet, Path: currentLoginPath})
	var e *errs.Error
	switch {
	case err == nil:
		var l currentLogin
		if jerr := json.Unmarshal(resp.Body, &l); jerr != nil {
			return errs.New(errs.ExitGeneral, "CLI.AUTH.LOGIN_RESPONSE", "unexpected answer from %s: %v", currentLoginPath, jerr)
		}
		s.SignedIn, s.Source = true, "server"
		u := l.User
		s.User = &u
		s.Tenant = l.Tenant.Host
		s.LoginID = l.LoginID
		s.SignedInAt = utcTime(l.AuthorizedAt)
		s.TokenExpiresAt = utcTime(l.TokenExpiresAt)
		s.LoginExpiresAt = utcTime(l.LoginExpiresAt)
		g := &grantedRestriction{ReadOnly: l.Restriction.ReadOnly, Scopes: l.Restriction.Scopes, AllRights: l.Restriction.Scopes == nil}
		if g.Scopes == nil {
			g.Scopes = []string{}
		}
		s.Granted = g
		return nil
	case errors.As(err, &e) && e.Exit == errs.ExitNotFound:
		// An instance without the login report: show what this machine knows.
		s.SignedIn, s.Source = true, "local"
		if !p.SignedInAt.IsZero() {
			s.SignedInAt = utcTime(p.SignedInAt)
		}
		r := &restriction{ReadOnly: p.ReadOnly, Scopes: p.Scopes}
		if r.Scopes == nil {
			r.Scopes = []string{}
		}
		s.Restriction = r
		sess, _, serr := a.session()
		if serr != nil {
			return serr
		}
		if t, terr := sess.Tokens(); terr == nil {
			s.TokenExpiresAt = utcTime(t.ExpiresAt)
		}
		return nil
	default:
		return err
	}
}

func utcTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC().Truncate(time.Second)
	return &u
}

func describeRestriction(readOnly bool, scopes []string) string {
	var parts []string
	if readOnly {
		parts = append(parts, "read-only")
	}
	if len(scopes) > 0 {
		parts = append(parts, "scopes: "+strings.Join(scopes, ", "))
	}
	if len(parts) == 0 {
		return "all your rights"
	}
	return strings.Join(parts, "; ")
}

func (a *App) printStatus(s authStatus) error {
	if a.machine() || a.jqFlag != "" || a.fieldsFlag != "" {
		b, _ := json.Marshal(s)
		p, err := a.printer()
		if err != nil {
			return err
		}
		return p.Print("application/json", b)
	}
	w := a.Stdout
	line := func(label, format string, args ...any) {
		_, _ = fmt.Fprintf(w, "%-14s%s\n", label+":", fmt.Sprintf(format, args...))
	}
	line("Profile", "%s", s.Profile)
	if s.Host == "" {
		line("Host", "(none) — run: actindo login https://<prefix>.actindo.com")
		return nil
	}
	line("Host", "%s", s.Host)
	state := "signed in"
	if !s.SignedIn {
		state = "not signed in (" + s.Problem + ")"
	}
	line("Status", "%s", state)
	if s.User != nil {
		who := s.User.Username
		if s.User.DisplayName != "" && s.User.DisplayName != s.User.Username {
			who = s.User.DisplayName + " (" + s.User.Username + ")"
		}
		line("User", "%s", who)
	}
	if s.Tenant != "" && "https://"+s.Tenant != s.Host {
		line("Tenant", "%s", s.Tenant)
	}
	if s.Granted != nil {
		scopes := s.Granted.Scopes
		if s.Granted.AllRights {
			scopes = nil
		}
		line("Restriction", "%s (granted)", describeRestriction(s.Granted.ReadOnly, scopes))
	}
	if s.Restriction != nil {
		line("Requested", "%s (as preselected at sign-in; the consent screen may have narrowed it)",
			describeRestriction(s.Restriction.ReadOnly, s.Restriction.Scopes))
	}
	if s.SignedInAt != nil {
		line("Signed in at", "%s", s.SignedInAt.Local().Format(time.RFC1123))
	}
	if s.TokenExpiresAt != nil {
		line("Token until", "%s (refreshed automatically)", s.TokenExpiresAt.Local().Format(time.RFC1123))
	}
	if s.LoginExpiresAt != nil {
		line("Login ends", "%s (sign in again then)", s.LoginExpiresAt.Local().Format(time.RFC1123))
	}
	if len(s.Profiles) > 1 {
		line("Profiles", "%s", strings.Join(s.Profiles, ", "))
	}
	return nil
}
