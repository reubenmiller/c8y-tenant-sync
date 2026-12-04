package main

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/authentication"
)

// Runtime is the context which go-c8y-cli passes to extension commands in
// environment variables. See
// https://goc8ycli.netlify.app/docs/concepts/extensions/binary-commands/#runtime-context
type Runtime struct {
	// DryRun is set by "c8y --dry tenant-sync ..."
	DryRun bool
	// Insecure is set by "c8y --insecure tenant-sync ..."
	Insecure bool
	// AuthorizationHeader is the Authorization header of the active session.
	// c8y does not pass the session password to extensions, so it is used
	// when the session has no token
	AuthorizationHeader string
	// Workers is the go-c8y-cli workers setting (C8Y_SETTINGS_DEFAULTS_WORKERS),
	// as given (empty when not set)
	Workers string

	// ForceStderrTTY is the go-c8y-cli override of the terminal check of
	// stderr (C8Y_FORCE_STDERR_TTY; nil when not set or not a boolean)
	ForceStderrTTY *bool
	// NoProgress is the go-c8y-cli noProgress setting
	// (C8Y_SETTINGS_DEFAULTS_NOPROGRESS)
	NoProgress bool
	// Term is the TERM variable
	Term string
	// CI is the name of the first CI variable which marks a CI job (empty
	// outside CI, see ciVariables)
	CI string
	// GitHubActions is set inside GitHub Actions (GITHUB_ACTIONS=true)
	GitHubActions bool

	// Force and Confirm are the go-c8y-cli force and confirm settings
	// (EnvForce, EnvConfirm), and CIMode its CI mode (EnvCIMode)
	Force   bool
	Confirm bool
	CIMode  bool
}

// EnvWorkers is the go-c8y-cli workers setting, which sets the number of
// targets applied at the same time when --workers is not given
const EnvWorkers = "C8Y_SETTINGS_DEFAULTS_WORKERS"

// RuntimeFromEnv reads the go-c8y-cli runtime context from the environment
func RuntimeFromEnv() Runtime {
	return runtimeFromLookup(os.LookupEnv)
}

func runtimeFromLookup(lookup func(string) (string, bool)) Runtime {
	boolValue := func(key string) bool {
		v, _ := lookup(key)
		b, _ := strconv.ParseBool(strings.TrimSpace(v))
		return b
	}
	header, _ := lookup("C8Y_HEADER_AUTHORIZATION")
	workers, _ := lookup(EnvWorkers)
	runtime := Runtime{
		DryRun:              boolValue("C8Y_SETTINGS_DEFAULTS_DRY"),
		Insecure:            boolValue("C8Y_SETTINGS_DEFAULTS_INSECURE"),
		AuthorizationHeader: strings.TrimSpace(header),
		Workers:             strings.TrimSpace(workers),
		NoProgress:          boolValue(EnvNoProgress),
		Force:               boolValue(EnvForce),
		Confirm:             boolValue(EnvConfirm),
		CIMode:              boolValue(EnvCIMode),
	}
	if v, ok := lookup(EnvForceStderrTTY); ok {
		if forced, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			runtime.ForceStderrTTY = &forced
		}
	}
	runtime.Term, _ = lookup("TERM")
	for _, key := range ciVariables {
		if v, ok := lookup(key); ok && ciValue(v) {
			runtime.CI = key
			break
		}
	}
	if v, _ := lookup(EnvGitHubActions); strings.TrimSpace(v) == "true" {
		runtime.GitHubActions = true
	}
	return runtime
}

// NewClient creates a Cumulocity client for the active session. The C8Y_*
// session variables are used (token, then username/password); if neither a
// token nor a password is set, the Authorization header passed by c8y is used
func (r Runtime) NewClient(debug bool) (*api.Client, error) {
	host := authentication.HostFromEnvironment()
	if host == "" {
		return nil, fmt.Errorf("no active session: activate one with 'set-session' or 'c8y sessions login' (or set C8Y_HOST)")
	}

	opts := api.ClientOptions{
		BaseURL:            host,
		Auth:               authentication.FromEnvironment(),
		InsecureSkipVerify: r.Insecure,
		Debug:              debug,
	}
	if opts.Auth.Token == "" && opts.Auth.Password == "" && r.AuthorizationHeader != "" {
		opts.Middleware = append(opts.Middleware, authorizationHeaderMiddleware(r.AuthorizationHeader))
	}

	client, err := api.NewClient(opts)
	if err != nil {
		return nil, err
	}
	if debug {
		client.SetDebug(true)
	}
	return client, nil
}

// authorizationHeaderMiddleware sets a fixed Authorization header on requests
// which do not have one yet (requests with per-tenant credentials keep theirs)
func authorizationHeaderMiddleware(value string) api.Middleware {
	return func(next http.RoundTripper) http.RoundTripper {
		return api.RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("Authorization") != "" {
				return next.RoundTrip(req)
			}
			clone := req.Clone(req.Context())
			clone.Header.Set("Authorization", value)
			return next.RoundTrip(clone)
		})
	}
}
