package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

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

func (a *App) newLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Remove the profile's tokens from this machine",
		Long: `Remove the profile's tokens from the OS keychain.

The login itself stays listed under Connected apps in coreAI until it
expires; end it there to revoke it at once.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			name, p, _, err := a.profile()
			if err != nil {
				return err
			}
			st, err := a.store()
			if err != nil {
				return err
			}
			if err := st.Delete(name); err != nil {
				return err
			}
			host := "(no host)"
			if p != nil {
				host = p.Host
			}
			a.infof("Signed out of %s (profile %q). The login stays under Connected apps in coreAI until it expires; end it there to revoke it now.", host, name)
			return nil
		},
	}
}

type authStatus struct {
	Profile        string     `json:"profile"`
	Host           string     `json:"host,omitempty"`
	SignedIn       bool       `json:"signedIn"`
	SignedInAt     *time.Time `json:"signedInAt,omitempty"`
	TokenExpiresAt *time.Time `json:"accessTokenExpiresAt,omitempty"`
	Restriction    *struct {
		ReadOnly bool     `json:"readOnly"`
		Scopes   []string `json:"scopes"`
	} `json:"requestedRestriction,omitempty"`
	Problem  string   `json:"problem,omitempty"`
	Profiles []string `json:"profiles"`
}

func (a *App) newAuthCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Show and manage sign-in",
		Args:  groupArgs,
		RunE:  showHelp,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show the profile's instance, login restriction and token expiry",
		Long: `Show the profile's instance, the restriction requested at sign-in and the
token expiry. An expired access token is refreshed, so the status also tells
whether the login is still valid. Exits with the auth exit code (3) when the
profile is not signed in.`,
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
				if !p.SignedInAt.IsZero() {
					t := p.SignedInAt
					s.SignedInAt = &t
				}
				s.Restriction = &struct {
					ReadOnly bool     `json:"readOnly"`
					Scopes   []string `json:"scopes"`
				}{p.ReadOnly, p.Scopes}
				if s.Restriction.Scopes == nil {
					s.Restriction.Scopes = []string{}
				}
				sess, _, err := a.session()
				if err != nil {
					return err
				}
				if _, err := sess.AccessToken(cmd.Context()); err != nil {
					statusErr = err
				} else if t, err := sess.Tokens(); err == nil {
					s.SignedIn = true
					exp := t.ExpiresAt.UTC().Truncate(time.Second)
					s.TokenExpiresAt = &exp
				}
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
			if statusErr != nil {
				return statusErr
			}
			return nil
		},
	})
	return cmd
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
	_, _ = fmt.Fprintf(w, "Profile:      %s\n", s.Profile)
	if s.Host == "" {
		_, _ = fmt.Fprintln(w, "Host:         (none) — run: actindo login https://<prefix>.actindo.com")
		return nil
	}
	_, _ = fmt.Fprintf(w, "Host:         %s\n", s.Host)
	state := "signed in"
	if !s.SignedIn {
		state = "not signed in (" + s.Problem + ")"
	}
	_, _ = fmt.Fprintf(w, "Status:       %s\n", state)
	if s.SignedInAt != nil {
		_, _ = fmt.Fprintf(w, "Signed in at: %s\n", s.SignedInAt.Local().Format(time.RFC1123))
	}
	if s.TokenExpiresAt != nil {
		_, _ = fmt.Fprintf(w, "Token until:  %s (refreshed automatically)\n", s.TokenExpiresAt.Local().Format(time.RFC1123))
	}
	if s.Restriction != nil {
		r := "all your rights"
		var parts []string
		if s.Restriction.ReadOnly {
			parts = append(parts, "read-only")
		}
		if len(s.Restriction.Scopes) > 0 {
			parts = append(parts, "scopes: "+strings.Join(s.Restriction.Scopes, ", "))
		}
		if len(parts) > 0 {
			r = strings.Join(parts, "; ")
		}
		_, _ = fmt.Fprintf(w, "Requested:    %s (as preselected at sign-in; the consent screen may have narrowed it)\n", r)
	}
	if len(s.Profiles) > 1 {
		_, _ = fmt.Fprintf(w, "Profiles:     %s\n", strings.Join(s.Profiles, ", "))
	}
	return nil
}
