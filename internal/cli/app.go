// Package cli wires the actindo commands.
package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/actindo/actindo-cli/internal/api"
	"github.com/actindo/actindo-cli/internal/auth"
	"github.com/actindo/actindo-cli/internal/config"
	"github.com/actindo/actindo-cli/internal/errs"
	"github.com/actindo/actindo-cli/internal/output"
	"github.com/actindo/actindo-cli/internal/spec"
	"github.com/actindo/actindo-cli/internal/version"
)

// specMaxAge is how long a cached OpenAPI view is used before it is
// revalidated with its ETag.
const specMaxAge = 60 * time.Second

// App holds the process environment and the global flags.
type App struct {
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	StdinTTY  bool
	StdoutTTY bool
	HTTP      *http.Client
	Store     auth.Store
	// OpenBrowser opens a URL; nil uses the platform's opener.
	OpenBrowser func(url string) error

	profileFlag string
	jsonFlag    bool
	fieldsFlag  string
	jqFlag      string
	verbose     bool

	sources map[string]*spec.Source
}

// NewApp returns an app bound to the process's standard streams.
func NewApp() *App {
	return &App{
		Stdin:     os.Stdin,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
		StdinTTY:  term.IsTerminal(int(os.Stdin.Fd())),
		StdoutTTY: term.IsTerminal(int(os.Stdout.Fd())),
		HTTP:      &http.Client{Timeout: 5 * time.Minute},
	}
}

func userAgent() string {
	return fmt.Sprintf("actindo-cli/%s (%s; %s)", version.Version, runtime.GOOS, runtime.GOARCH)
}

// profileName returns the active profile name.
func (a *App) profileName() (string, error) {
	name := config.ActiveProfile(a.profileFlag)
	if err := config.ValidateProfileName(name); err != nil {
		return "", errs.Usage("%v", err)
	}
	return name, nil
}

// profile returns the active profile; nil when it does not exist.
func (a *App) profile() (string, *config.Profile, *config.File, error) {
	name, err := a.profileName()
	if err != nil {
		return "", nil, nil, err
	}
	f, err := config.Load()
	if err != nil {
		return "", nil, nil, err
	}
	return name, f.Profiles[name], f, nil
}

func (a *App) store() (auth.Store, error) {
	if a.Store != nil {
		return a.Store, nil
	}
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	return auth.DefaultStore(dir), nil
}

func (a *App) oauthClient(origin string) *auth.Client {
	return &auth.Client{Origin: origin, HTTP: a.HTTP, UserAgent: userAgent()}
}

// session returns the token session of the active profile.
func (a *App) session() (*auth.Session, *config.Profile, error) {
	name, p, _, err := a.profile()
	if err != nil {
		return nil, nil, err
	}
	if p == nil || p.Host == "" {
		return nil, nil, errs.Auth("CLI.AUTH.NOT_SIGNED_IN",
			"profile %q is not signed in; run: actindo login https://<prefix>.actindo.com", name)
	}
	st, err := a.store()
	if err != nil {
		return nil, nil, err
	}
	dir, err := config.Dir()
	if err != nil {
		return nil, nil, err
	}
	return &auth.Session{Profile: name, Client: a.oauthClient(p.Host), Store: st, LockDir: dir}, p, nil
}

// apiClient returns an authenticated API client for the active profile.
func (a *App) apiClient() (*api.Client, error) {
	s, p, err := a.session()
	if err != nil {
		return nil, err
	}
	c := &api.Client{Origin: p.Host, HTTP: a.HTTP, Tokens: s, UserAgent: userAgent()}
	if a.verbose {
		c.Verbose = a.Stderr
	}
	return c, nil
}

// source returns the spec source for an origin. It is one per origin, so the
// view ETags of the module list serve the module views read after it.
func (a *App) source(origin string) *spec.Source {
	if src, ok := a.sources[origin]; ok {
		return src
	}
	src := &spec.Source{Origin: origin, HTTP: a.HTTP, MaxAge: specMaxAge, UserAgent: userAgent()}
	if dir, err := config.CacheDir(); err == nil {
		src.CacheDir = spec.HostCacheDir(dir, origin)
	}
	if a.sources == nil {
		a.sources = map[string]*spec.Source{}
	}
	a.sources[origin] = src
	return src
}

func (a *App) printer() (*output.Printer, error) {
	return output.New(output.Options{
		JSON:   a.jsonFlag,
		Fields: output.ParseFields(a.fieldsFlag),
		JQ:     a.jqFlag,
		Out:    a.Stdout,
		Err:    a.Stderr,
		TTY:    a.StdoutTTY,
	})
}

func (a *App) machine() bool { return a.jsonFlag || !a.StdoutTTY }

// confirm asks a yes/no question on the terminal. Without a terminal it never
// prompts and returns an error that names the flag to pass instead.
func (a *App) confirm(question string) error {
	if !a.StdinTTY || !a.StdoutTTY {
		return &errs.Error{Exit: errs.ExitUsage, Problem: errs.Problem{
			Code:   "CLI.CONFIRMATION_REQUIRED",
			Detail: question + " Pass --yes to confirm: there is no terminal to ask.",
		}}
	}
	_, _ = fmt.Fprintf(a.Stderr, "%s [y/N] ", question)
	line, err := bufio.NewReader(a.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	}
	return &errs.Error{Exit: errs.ExitUsage, Problem: errs.Problem{Code: "CLI.CANCELLED", Detail: "cancelled"}}
}

func (a *App) openBrowser(url string) error {
	if a.OpenBrowser != nil {
		return a.OpenBrowser(url)
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		if b := os.Getenv("BROWSER"); b != "" {
			cmd = exec.Command(b, url) //nolint:gosec // G702: $BROWSER is the user's own choice of opener
		} else {
			cmd = exec.Command("xdg-open", url)
		}
	}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (a *App) infof(format string, args ...any) {
	_, _ = fmt.Fprintf(a.Stderr, format+"\n", args...)
}

func contextWithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, d)
}
