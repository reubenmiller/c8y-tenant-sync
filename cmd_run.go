package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/authentication"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/tenants/currenttenant"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// runOptions holds the flags of the run command
type runOptions struct {
	manifests []string
	only      []string
	dryRun    bool
	replace   bool
	// force skips the confirmation, confirm always asks for it
	force       bool
	confirm     bool
	concurrency int
	// workers is nil unless --workers was given (C8Y_SETTINGS_DEFAULTS_WORKERS
	// or the manifest's targets.workers applies otherwise)
	workers *int
	verbose bool
	debug   bool
	// progress and noProgress force the live view or plain output
	progress          bool
	noProgress        bool
	targets           []string
	allChildren       bool
	targetSelector    string
	ignoreTargets     bool
	credentialsMode   string
	secretsFile       string
	secretsEncryption string
	reports           []string
	reportFormat      string
	failOnChange      bool
	githubSummary     bool
	wait              string
	// retries and timeout are nil unless the flags were given (the
	// manifest's requests section applies otherwise)
	retries *int
	timeout *time.Duration
	// retryFailed is how often the failed parts of the run are applied
	// again, and retryFailedDelay the wait before the first retry
	retryFailed      int
	retryFailedDelay time.Duration
	// onError is what to do after a target stops with an error
	onError string

	allowRemoteCommands bool
}

func newRunCmd() *cobra.Command {
	opts := &runOptions{}
	cmd := &cobra.Command{
		Use:     "run [manifest.yaml...]",
		Aliases: []string{"apply"},
		Short:   "Apply a manifest to the tenant",
		Long: `Apply a manifest to the tenant of the active go-c8y-cli session.

Every operation is idempotent, so the same manifest can be applied repeatedly. Use
--dry (or "c8y --dry tenant-sync run") to preview the changes.

Several manifests (several arguments or repeated --manifest flags) are merged in order,
like files included in that order: later files win.

A manifest can also be an http(s) URL. Hooks and commands of remote manifests
only run with --allow-remote-commands.

Use - to read a manifest from stdin. Its relative paths are based on the
current directory.

Use --report - to write the JSON report to stdout (Markdown with --report-format
markdown). The output for humans then goes to stderr, so stdout holds only the
report, also when the run stops before it syncs anything.

Exit codes:
  0  success (with --fail-on-change: no item was created, updated, deleted or planned)
  1  error: invalid manifest, failed item, aborted run, report not written, bad flags
  2  changes detected: --fail-on-change only, when the run finished without errors
     and at least one item was created, updated, deleted or planned (in a dry run,
     at least one item would be written or checked)`,
		Example: formatExamples(
			example{"run tenant.yaml --dry", "Preview the changes without applying them"},
			example{"run tenant.yaml", "Apply the manifest to the tenant of the active session"},
			example{"run base.yaml prod.yaml --dry", "Merge two manifests (prod.yaml wins) and preview the changes"},
			example{"run base.yaml customer-a.yaml", "Apply the merge of two manifests given as arguments"},
			example{"run https://example.com/tenant.yaml --dry", "Preview a manifest fetched from a URL"},
			example{"run - --dry < tenant.yaml", "Preview a manifest read from stdin"},
			example{"run tenant.yaml --only firmware,deviceProfiles", "Apply only the firmware and device profile sections"},
			example{"run tenant.yaml --replace", "Replace existing version binaries and configuration files"},
			example{"run tenant.yaml --all-children --force", "Apply to all child tenants without asking for confirmation"},
			example{"run tenant.yaml --all-children", "Apply the manifest to all child tenants of the current tenant"},
			example{"run tenant.yaml --all-children --workers 4", "Apply the manifest to all child tenants, four tenants at a time"},
			example{"run tenant.yaml --all-children --workers 4 --noProgress", "Apply to all child tenants four at a time, with plain output instead of the live progress view"},
			example{"run tenant.yaml --all-children --on-error continue", "Apply to all child tenants, also when one of them stops with an error"},
			example{"run tenant.yaml --target-selector \"domain=*.example.com\"", "Apply the manifest to the tenants with a matching domain"},
			example{"run tenant.yaml --ignore-targets", "Apply the manifest to the current tenant only, ignoring its targets section"},
			example{"run tenant.yaml --report report.json --report report.md", "Write a JSON and a Markdown report of the run"},
			example{"run tenant.yaml --github-summary=false", "Do not append the report to the GitHub Actions step summary"},
			example{"run tenant.yaml --dry --fail-on-change", "Exit with code 2 when the run would write or check at least one item (drift check)"},
			example{"run tenant.yaml --dry --report -", "Preview the changes and write the JSON report to stdout (other output goes to stderr)"},
			example{"run tenant.yaml --dry --fail-on-change --report - --noProgress", "Drift check with the JSON report on stdout: exit 0 without changes, 2 with changes, 1 on errors"},
			example{"run tenant.yaml --retries 5 --timeout 10m", "Retry failed requests up to 5 times and give each request 10 minutes"},
			example{"run tenant.yaml --retry-failed 2", "Apply the sections with failed items again, up to 2 more times"},
			example{"run tenant.yaml --wait deferred", "Wait until the uploaded microservices are ready, after the last section"},
		),
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: completeManifestFileList,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("retries") {
				opts.retries = nil
			}
			if !cmd.Flags().Changed("timeout") {
				opts.timeout = nil
			}
			if !cmd.Flags().Changed("workers") {
				opts.workers = nil
			}
			return runSync(opts, args)
		},
	}

	flags := cmd.Flags()
	opts.retries = flags.Int("retries", DefaultRequestRetries, fmt.Sprintf("How often a failed request is retried (0-%d): downloads and idempotent platform requests on connection errors, 408, 429 and 5xx (overrides requests.retries)", MaxRequestRetries))
	opts.timeout = flags.Duration("timeout", 0, "Time limit of a single request, e.g. 10m (default: no limit for platform requests, 30m for downloads; overrides requests.timeout)")
	flags.IntVar(&opts.retryFailed, "retry-failed", 0, fmt.Sprintf("After the run, apply the sections with failed items again, up to this many times (0-%d), for the tenants they failed in. Items which succeeded are not changed again", MaxRetryFailed))
	flags.StringVar(&opts.onError, "on-error", OnErrorStop, "What to do after a target tenant stops with an error (such as a failing pre hook, or credentials which can't be obtained): "+OnErrorStop+" starts no further tenants, "+OnErrorContinue+" applies the other tenants too and reports all errors at the end. A failed item is not such an error: it never stops the run")
	flags.DurationVar(&opts.retryFailedDelay, "retry-failed-delay", defaultRetryDelay, "Wait before the first --retry-failed retry, doubled for each further one (at most "+shortDuration(maxRetryDelay)+")")
	flags.StringArrayVar(&opts.manifests, "manifest", nil, "Path or URL of the tenant manifest file, or - to read it from stdin (default: tenant.yaml); repeat to merge several manifests in order (later files win)")
	flags.StringSliceVar(&opts.only, "only", nil, "Comma-separated list of sections to apply (default: all). Sections: "+strings.Join(SectionOrder, ", "))
	flags.BoolVar(&opts.dryRun, "dry", false, "Preview the changes without applying them")
	flags.BoolVar(&opts.replace, "replace", false, "Replace existing version binaries, configuration files and application binaries, also when the version is unchanged")
	flags.BoolVarP(&opts.force, "force", "f", false, "Do not prompt for confirmation (also "+EnvForce+"=true). Ignored when using --confirm")
	flags.BoolVar(&opts.confirm, "confirm", false, "Prompt for confirmation, also when the run changes only the current tenant (also "+EnvConfirm+"=true)")
	flags.IntVar(&opts.concurrency, "concurrency", 5, "Number of concurrent software version uploads per target tenant (1-20). With --workers, the worst case of concurrent uploads is the product of both")
	opts.workers = flags.Int("workers", 1, fmt.Sprintf("Number of target tenants applied at the same time (1-%d; overrides C8Y_SETTINGS_DEFAULTS_WORKERS and targets.workers). Hooks of different targets may run at the same time, and the worst case of concurrent software uploads is this value times --concurrency", MaxWorkers))
	flags.BoolVar(&opts.verbose, "verbose", false, "Enable detailed logging")
	flags.BoolVar(&opts.debug, "debug", false, "Enable debug mode (verbose logging + HTTP debug)")
	flags.BoolVar(&opts.progress, "progress", false, "Show the live progress view on stderr, also when it would be off (not a terminal, CI, --verbose)")
	flags.BoolVar(&opts.noProgress, "noProgress", false, "Print plain output without the live progress view (default in CI, when stderr is not a terminal, and with "+EnvNoProgress+"=true)")
	flags.BoolVar(&opts.allChildren, "all-children", false, "Apply to all child tenants of the current tenant (overrides the manifest targets section)")
	flags.StringVar(&opts.targetSelector, "target-selector", "", "Apply to tenants matching criteria, e.g. domain=*.example.com,company=ACME (overrides the manifest targets section)")
	flags.BoolVar(&opts.ignoreTargets, "ignore-targets", false, "Ignore the manifest targets section and apply the manifest to the current tenant only (e.g. when running from inside a target tenant)")
	flags.StringVar(&opts.credentialsMode, "credentials-mode", "", "How credentials for other tenants are obtained: "+CredentialsModeServiceUser+", "+CredentialsModeSessions+", "+CredentialsModeTenantAdmin+" or "+CredentialsModeAuto+" (overrides the manifest)")
	flags.StringVar(&opts.secretsFile, "secrets-file", "", "File which stores the values of ${generate:NAME} references (default: <manifest>.secrets.yaml)")
	flags.StringVar(&opts.secretsEncryption, "secrets-encryption", string(SecretsEncryptionAuto), "Encrypt the secrets file with sops: auto (when sops and a .sops.yaml are found), sops (required) or none")
	flags.StringArrayVar(&opts.reports, "report", nil, "Write a report of the run to a file (.json or .md); repeatable. \""+ReportGitHub+"\" appends Markdown to $"+EnvGitHubStepSummary+"; \""+ReportStdout+"\" writes JSON to stdout (other output then goes to stderr)")
	flags.StringVar(&opts.reportFormat, "report-format", "", "Format of the --report files: "+strings.Join(ReportFormats, " or ")+" (default: from the file extension)")
	flags.BoolVar(&opts.githubSummary, "github-summary", true, "Inside GitHub Actions, append the Markdown report to $"+EnvGitHubStepSummary+" (no effect elsewhere)")
	flags.BoolVar(&opts.failOnChange, "fail-on-change", false, "Exit with code 2 when any item was created, updated, deleted or planned and nothing failed (drift check; errors exit 1)")
	flags.BoolVar(&opts.allowRemoteCommands, "allow-remote-commands", false, "Run the hooks and commands of manifests fetched from a URL")
	flags.StringVar(&opts.wait, "wait", "", "Wait until the microservices uploaded in the run are ready: "+strings.Join(WaitModes, ", ")+" (default for entries without wait.mode; default: none)")
	flags.StringArrayVar(&opts.targets, "target", nil, "Apply to a tenant referenced by ID or domain; repeatable or comma-separated (overrides the manifest targets section)")

	_ = cmd.RegisterFlagCompletionFunc("manifest", completeManifestFileList)
	_ = cmd.RegisterFlagCompletionFunc("only", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return SectionOrder, cobra.ShellCompDirectiveNoFileComp
	})
	_ = cmd.RegisterFlagCompletionFunc("secrets-encryption", cobra.FixedCompletions(SecretsEncryptionModes, cobra.ShellCompDirectiveNoFileComp))
	_ = cmd.RegisterFlagCompletionFunc("secrets-file", completeManifestFiles)
	_ = cmd.RegisterFlagCompletionFunc("wait", cobra.FixedCompletions(WaitModes, cobra.ShellCompDirectiveNoFileComp))
	_ = cmd.RegisterFlagCompletionFunc("on-error", cobra.FixedCompletions(OnErrorModes, cobra.ShellCompDirectiveNoFileComp))
	_ = cmd.RegisterFlagCompletionFunc("report-format", cobra.FixedCompletions(ReportFormats, cobra.ShellCompDirectiveNoFileComp))
	_ = cmd.RegisterFlagCompletionFunc("credentials-mode", cobra.FixedCompletions(
		[]string{CredentialsModeServiceUser, CredentialsModeSessions, CredentialsModeTenantAdmin, CredentialsModeAuto}, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

func runSync(opts *runOptions, args []string) (err error) {
	runtime := RuntimeFromEnv()
	dryRun := opts.dryRun || runtime.DryRun
	startTime := time.Now()

	// With --report -, stdout holds only the report: the output for humans
	// goes to stderr, and a run which stops before it syncs still writes a
	// report. The real stdout is restored last (after the masked output,
	// which restores os.Stdout to stderr), and the report is written to it
	// directly.
	var redactor *Redactor
	stdoutReport := slices.ContainsFunc(opts.reports, func(path string) bool { return strings.TrimSpace(path) == ReportStdout })
	stdoutReportWritten := false
	realStdout := os.Stdout
	if stdoutReport {
		defer func() {
			if err == nil || stdoutReportWritten {
				return
			}
			format := ReportFormatJSON
			if f := strings.ToLower(strings.TrimSpace(opts.reportFormat)); f == ReportFormatMarkdown || f == "md" {
				format = ReportFormatMarkdown
			}
			manifest := ""
			if paths, pathErr := manifestPathsFromArgs(opts.manifests, args); pathErr == nil {
				manifest = manifestDisplayName(paths[0])
			}
			if reportErr := writeEarlyFailureReport(realStdout, format, redactor, manifest, startTime, dryRun, err); reportErr != nil {
				fmt.Fprintf(os.Stderr, "\n⚠ %v\n", reportErr)
			}
		}()
		defer func() { os.Stdout = realStdout }()
		os.Stdout = os.Stderr
	}

	stderrTTY := term.IsTerminal(int(os.Stderr.Fd()))
	if runtime.ForceStderrTTY != nil {
		stderrTTY = *runtime.ForceStderrTTY
	}
	confirm, err := detectConfirmMode(confirmInput{
		Force:     opts.force || runtime.Force,
		Confirm:   opts.confirm || runtime.Confirm,
		DryRun:    dryRun,
		StdinTTY:  term.IsTerminal(int(os.Stdin.Fd())),
		StderrTTY: stderrTTY,
		CI:        runtime.CI != "" || runtime.CIMode,
	})
	if err != nil {
		return err
	}
	// The prompt goes to the terminal itself: the masked output passes on
	// complete lines only
	prompt := &prompter{
		in:      os.Stdin,
		out:     os.Stderr,
		mode:    confirm,
		color:   stderrTTY && os.Getenv("NO_COLOR") == "",
		verbose: opts.verbose || opts.debug,
	}

	// Mask secrets (generated values, passwords, tokens) in all output,
	// including the HTTP debug output. It is set up before logging, which
	// keeps a reference to os.Stderr
	mode, err := detectProgressMode(progressInput{
		StderrTTY:  term.IsTerminal(int(os.Stderr.Fd())),
		Runtime:    runtime,
		Progress:   opts.progress,
		NoProgress: opts.noProgress,
		Verbose:    opts.verbose || opts.debug,
	})
	if err != nil {
		return err
	}
	live := newTerminalLiveView(mode, os.Stdout, os.Stderr)

	redactor = &Redactor{}
	restoreStdio, err := RedactStdioWith(redactor, live.terminalWriter)
	if err != nil {
		return fmt.Errorf("failed to set up output masking: %w", err)
	}
	defer restoreStdio()
	defer func() {
		// The error is printed after the output is restored
		if err != nil && !errors.Is(err, errExitFailures) {
			// Keep the error (and its chain) unless a secret was masked
			if masked := redactor.Redact(err.Error()); masked != err.Error() {
				err = newMaskedError(masked, err)
			}
		}
	}()
	configureLogging(opts.verbose, opts.debug)

	manifestPaths, err := manifestPathsFromArgs(opts.manifests, args)
	if err != nil {
		return err
	}
	// Relative paths and the default secrets file are based on the first
	// manifest (the current directory for a URL)
	manifestPath := manifestPaths[0]

	reportOutputs, err := parseReportOutputs(opts.reports, opts.reportFormat)
	if err != nil {
		return err
	}
	reportOutputs = withGitHubSummary(reportOutputs, opts.githubSummary)
	for i := range reportOutputs {
		if reportOutputs[i].Stdout {
			reportOutputs[i].Writer = realStdout
		}
	}

	waitMode := strings.ToLower(strings.TrimSpace(opts.wait))
	if waitMode != "" && !slices.Contains(WaitModes, waitMode) {
		return fmt.Errorf("invalid --wait %q: use %s", opts.wait, strings.Join(WaitModes, ", "))
	}

	onError := strings.ToLower(strings.TrimSpace(opts.onError))
	if !slices.Contains(OnErrorModes, onError) {
		return fmt.Errorf("invalid --on-error %q: use %s", opts.onError, strings.Join(OnErrorModes, " or "))
	}

	encryption := SecretsEncryption(strings.ToLower(strings.TrimSpace(opts.secretsEncryption)))
	switch encryption {
	case SecretsEncryptionAuto, SecretsEncryptionSops, SecretsEncryptionNone:
	default:
		return fmt.Errorf("invalid --secrets-encryption %q: use %s", opts.secretsEncryption, strings.Join(SecretsEncryptionModes, ", "))
	}
	secretsPath := opts.secretsFile
	if secretsPath == "" {
		secretsPath = DefaultSecretsPath(manifestPath)
	}
	secrets, err := OpenSecretStore(secretsPath, encryption)
	if err != nil {
		return err
	}
	secrets.DryRun = dryRun
	secrets.Host = authentication.HostFromEnvironment()
	secrets.Tenant = authentication.FromEnvironment().Tenant

	manifest, err := LoadManifestsWith(manifestPaths, LoadOptions{Secrets: secrets, AllowRemoteCommands: opts.allowRemoteCommands})
	// Values generated while loading are saved even when the run fails later,
	// since they may already have been used (e.g. as a user's password)
	defer func() {
		if saveErr := saveSecrets(secrets); saveErr != nil && err == nil {
			err = saveErr
		}
	}()
	if err != nil {
		return err
	}
	// Extracted bundles are used until the run ends
	defer manifest.Cleanup()
	// env and generate references (valueFrom, passwordFrom, tokenFrom)
	refValues, err := manifest.ResolveSecretRefs(secrets)
	if err != nil {
		return err
	}
	redactor.Add(refValues...)
	redactor.Add(secrets.Values()...)
	redactor.Add(manifestSecretValues(manifest)...)

	targets, err := targetsFromFlags(opts.targets, opts.allChildren, opts.targetSelector)
	if err != nil {
		return err
	}
	if opts.ignoreTargets {
		if err := ignoreTargets(manifest, targets); err != nil {
			return err
		}
	}
	workers, err := resolveWorkers(opts.workers, runtime.Workers)
	if err != nil {
		return err
	}
	targets = mergeTargetOverrides(manifest.Targets, targets, opts.credentialsMode, workers)
	if err := targets.Validate(); err != nil {
		return fmt.Errorf("invalid targets: %w", err)
	}

	var onlySections []string
	for _, section := range opts.only {
		if !isKnownSection(section) {
			return fmt.Errorf("unknown section %q. Valid sections: %s", strings.TrimSpace(section), strings.Join(SectionOrder, ", "))
		}
		onlySections = append(onlySections, section)
	}

	if opts.retryFailed < 0 || opts.retryFailed > MaxRetryFailed {
		return fmt.Errorf("--retry-failed must be between 0 and %d, got %d", MaxRetryFailed, opts.retryFailed)
	}
	if opts.retryFailedDelay < 0 {
		return fmt.Errorf("--retry-failed-delay must not be negative, got %s", opts.retryFailedDelay)
	}

	if opts.concurrency < 1 || opts.concurrency > 20 {
		return fmt.Errorf("--concurrency must be between 1 and 20, got %d", opts.concurrency)
	}

	requests, err := resolveRequestSettings(manifest.Requests, opts.retries, opts.timeout)
	if err != nil {
		return err
	}

	fmt.Println("╔══════════════════════════════════════════╗")
	fmt.Println("║        Tenant Sync for Cumulocity        ║")
	fmt.Println("╚══════════════════════════════════════════╝")
	fmt.Println()
	for _, path := range manifestPaths {
		fmt.Printf("📄 Manifest: %s\n", manifestDisplayName(path))
	}
	for _, file := range manifest.IncludedFiles {
		fmt.Printf("   includes %s\n", file)
	}
	if dryRun {
		fmt.Println("🔎 Mode: dry-run (no changes will be made)")
	}
	fmt.Println()

	// Ctrl+C or SIGTERM cancels the run, so the credentials provisioned for
	// other tenants are still dropped. A second signal exits immediately.
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	go func() {
		<-ctx.Done()
		stopSignals()
	}()

	var client *api.Client
	if !dryRun {
		client, err = runtime.NewClient(opts.debug)
		if err != nil {
			return err
		}
		requests.ApplyTo(client)
		if secrets.Tenant == "" && len(secrets.Generated()) > 0 {
			// The session has no tenant ID: look it up for the secrets file
			if tenant := client.Tenants.Current.Get(context.Background(), currenttenant.GetOptions{}); tenant.Err == nil {
				secrets.SetTenant(tenant.Data.Name())
			}
		}
	}

	// Work directory for downloaded artifacts
	workDir, err := os.MkdirTemp("", "tenant-sync-*")
	if err != nil {
		return fmt.Errorf("failed to create work directory: %w", err)
	}
	defer os.RemoveAll(workDir)

	// In dry-run mode the alarm mapping, smart groups, login options,
	// inventory roles, users and deployments are still read (never written), so the
	// preview shows what would change. Without a session the dry run lists
	// the desired settings only.
	var dryRunReader *api.Client
	if dryRun && dryRunReadsTenant(manifest, onlySections) {
		if reader, err := runtime.NewClient(opts.debug); err == nil {
			requests.ApplyTo(reader)
			dryRunReader = reader
		}
	}

	syncer := &Syncer{
		Client:       client,
		DryRunReader: dryRunReader,
		Resolver:     NewSourceResolver(manifestBaseDir(manifestPath), workDir, dryRun).withSources(manifest.Sources).withRequests(requests),
		DryRun:       dryRun,
		Replace:      opts.replace,
		Concurrency:  opts.concurrency,
		Verbose:      opts.verbose || opts.debug,
		WaitMode:     waitMode,
		Targets:      targets,
		Secrets:      secrets,
		Requests:     &requests,
		RetryFailed:  opts.retryFailed,
		RetryDelay:   opts.retryFailedDelay,

		GitHubActions: runtime.GitHubActions,

		ContinueOnError: onError == OnErrorContinue,
	}
	if live != nil {
		syncer.live = live.view
	}
	if confirm != confirmNever {
		names := make([]string, len(manifestPaths))
		for i, path := range manifestPaths {
			names[i] = manifestDisplayName(path)
		}
		syncer.Confirm = func(ctx context.Context, req confirmRequest) (confirmation, error) {
			req.Manifest = strings.Join(names, " + ")
			req.Host = secrets.Host
			req.Sections = onlySections
			return prompt.Confirm(ctx, req)
		}
	}

	startTime = time.Now()
	applyErr := syncer.ApplyWithRetries(ctx, manifest, onlySections)
	elapsed := time.Since(startTime)

	// The report is written for failed runs too, and a report which cannot
	// be written never hides the outcome of the sync
	defer func() {
		if len(reportOutputs) == 0 {
			return
		}
		report := BuildRunReport(syncer.Results, redactor, manifestDisplayName(manifestPath), secrets.Host, startTime, elapsed, dryRun, applyErr)
		report.AddTimings(syncer.Timings())
		stdoutReportWritten = true
		if reportErr := WriteReports(report, reportOutputs); reportErr != nil {
			// A report which cannot be written wins over changes detected
			// (exit 1, not 2), but never hides a failure
			if err == nil || errors.Is(err, errChangesDetected) {
				err = reportErr
			}
		}
	}()

	if applyErr != nil {
		if errors.As(applyErr, new(*targetErrors)) {
			// The run continued after the errors (--on-error continue), so the
			// failed items of the other targets are listed too
			syncer.PrintSummary(elapsed)
		}
		return applyErr
	}

	syncer.PrintSummary(elapsed)

	if _, failures := syncer.Summary(); len(failures) > 0 {
		return errExitFailures
	}

	if dryRun {
		fmt.Println("\n✓ Dry run complete - no changes made")
	}
	if opts.failOnChange {
		if changes := countChanges(syncer.Results); changes > 0 {
			return fmt.Errorf("%w: %d item(s) created, updated or planned", errChangesDetected, changes)
		}
	}
	return nil
}

// errChangesDetected is returned by --fail-on-change when the run changed (or
// would change) the tenant (exit code 2)
var errChangesDetected = errors.New("changes detected")

// maskedError is an error whose text had a secret masked. It unwraps to the
// sentinel the original error matched (errChangesDetected or
// errExitFailures), so masking keeps the exit code, but not to the original
// error, whose text holds the secret.
type maskedError struct {
	text     string
	sentinel error
}

func newMaskedError(text string, original error) error {
	masked := &maskedError{text: text}
	for _, sentinel := range []error{errChangesDetected, errExitFailures} {
		if errors.Is(original, sentinel) {
			masked.sentinel = sentinel
			break
		}
	}
	return masked
}

func (e *maskedError) Error() string { return e.text }

func (e *maskedError) Unwrap() error { return e.sentinel }

// saveSecrets writes the values generated in this run to the secrets file and
// reports their names (never the values)
func saveSecrets(secrets *SecretStore) error {
	generated := secrets.Generated()
	if secrets.DryRun || len(generated) == 0 {
		return nil
	}
	encrypted, err := secrets.Save()
	if err != nil {
		fmt.Fprintf(os.Stderr, "\n⚠ %v\n", err)
		return fmt.Errorf("failed to save the generated values: %w", err)
	}
	protection := "unencrypted, permissions 0600"
	if encrypted {
		protection = "encrypted with sops"
	}
	fmt.Printf("\n🔐 Generated %d value(s): %s\n   Saved to %s (%s)\n", len(generated), strings.Join(generated, ", "), secrets.Path, protection)
	return nil
}

// manifestSecretValues returns the secret values of a manifest which are
// masked in the output (user and tenant admin passwords and GitHub tokens)
func manifestSecretValues(manifest *Manifest) []string {
	var values []string
	for _, user := range manifest.Users {
		values = append(values, user.Password)
	}
	for _, tenant := range manifest.Tenants {
		values = append(values, tenant.AdminPass)
	}
	values = append(values, ssoSecretForms(manifest.ssoLogin())...)
	for _, source := range manifest.Sources {
		if source.HTTP != nil {
			values = append(values, source.HTTP.Password)
		}
	}
	for _, source := range manifest.allSources() {
		if source.GitHub != nil {
			values = append(values, source.GitHub.Token)
		}
	}
	return values
}

// ignoreTargets drops the targets section of the manifest (--ignore-targets),
// so the manifest is applied to the current tenant only with the base
// credentials, e.g. when it is run from inside one of its target tenants
func ignoreTargets(manifest *Manifest, fromFlags *TargetsSpec) error {
	if fromFlags != nil {
		return fmt.Errorf("--ignore-targets can't be combined with --target, --all-children or --target-selector")
	}
	if manifest.Targets.HasRemoteSelection() {
		fmt.Println("ℹ️  --ignore-targets: the targets section is ignored, applying to the current tenant only")
	}
	manifest.Targets = nil
	return nil
}

// targetsFromFlags builds a targets spec from the CLI flags. It returns nil
// when no target flag was given (the manifest targets section then applies).
func targetsFromFlags(targets []string, allChildren bool, selector string) (*TargetsSpec, error) {
	if len(targets) == 0 && !allChildren && selector == "" {
		return nil, nil
	}

	spec := &TargetsSpec{AllChildren: allChildren}
	for _, entry := range targets {
		for _, part := range strings.Split(entry, ",") {
			if part = strings.TrimSpace(part); part != "" {
				spec.Tenants = append(spec.Tenants, part)
			}
		}
	}
	if selector != "" {
		sel := &TenantSelector{}
		for _, pair := range strings.Split(selector, ",") {
			key, value, found := strings.Cut(pair, "=")
			if !found {
				return nil, fmt.Errorf("invalid --target-selector entry %q: expected key=value", pair)
			}
			switch strings.TrimSpace(key) {
			case "domain":
				sel.Domain = strings.TrimSpace(value)
			case "company":
				sel.Company = strings.TrimSpace(value)
			default:
				return nil, fmt.Errorf("unknown --target-selector key %q: supported keys are domain and company", strings.TrimSpace(key))
			}
		}
		spec.Selector = sel
	}
	return spec, nil
}

// resolveWorkers returns the number of targets applied at the same time
// which overrides the manifest's targets.workers: the --workers flag (nil:
// not given), else the go-c8y-cli workers setting (C8Y_SETTINGS_DEFAULTS_WORKERS,
// empty: not set), else nil. A flag outside 1-MaxWorkers is an error. The
// setting is shared with other c8y commands (which allow more workers), so
// a larger value is capped at MaxWorkers with a warning, like c8y caps its
// own workers.
func resolveWorkers(flag *int, setting string) (*int, error) {
	if flag != nil {
		if *flag < 1 || *flag > MaxWorkers {
			return nil, fmt.Errorf("--workers must be between 1 and %d, got %d", MaxWorkers, *flag)
		}
		return flag, nil
	}
	if setting == "" {
		return nil, nil
	}
	value, err := strconv.Atoi(setting)
	if err != nil || value < 1 {
		return nil, fmt.Errorf("invalid %s %q: expected a whole number of at least 1", EnvWorkers, setting)
	}
	if value > MaxWorkers {
		fmt.Fprintf(os.Stderr, "⚠️  %s=%d exceeds the maximum of %d workers for tenant-sync, using %d\n", EnvWorkers, value, MaxWorkers, MaxWorkers)
		value = MaxWorkers
	}
	return &value, nil
}

// mergeTargetOverrides combines the manifest targets section with the CLI
// overrides: any target selection flag replaces the manifest's selection
// entirely (but keeps its credentials config and workers),
// --credentials-mode overrides the credentials mode and
// --workers (nil: not given) the number of workers. Returns nil when
// nothing overrides the manifest.
func mergeTargetOverrides(fromManifest, fromFlags *TargetsSpec, credentialsMode string, workers *int) *TargetsSpec {
	spec := fromFlags
	if spec != nil && fromManifest != nil {
		spec.Credentials = fromManifest.Credentials
		spec.Workers = fromManifest.Workers
	}
	// ensure makes spec a spec of its own to change (a clone of the
	// manifest section, or a new one)
	ensure := func() {
		if spec != nil {
			return
		}
		if fromManifest != nil {
			clone := *fromManifest
			spec = &clone
		} else {
			spec = &TargetsSpec{}
		}
	}

	if workers != nil {
		ensure()
		value := *workers
		spec.Workers = &value
	}
	if credentialsMode != "" {
		ensure()
		if spec.Credentials != nil {
			creds := *spec.Credentials
			creds.Mode = credentialsMode
			spec.Credentials = &creds
		} else {
			spec.Credentials = &TargetCredentials{Mode: credentialsMode}
		}
	}
	return spec
}

func isKnownSection(name string) bool {
	for _, section := range SectionOrder {
		if strings.EqualFold(strings.TrimSpace(name), section) {
			return true
		}
	}
	return false
}

// dryRunReadsTenant reports whether a dry run of the manifest reads the
// tenant to compare it with the manifest: only the alarmMapping,
// smartGroups, dashboards, loginOptions, inventoryRoles, users,
// globalRoleAssignments and deploymentManager sections do, and microservices
// with subscribed: auto, which depends on the tenant of the session
func dryRunReadsTenant(manifest *Manifest, only []string) bool {
	return (slices.ContainsFunc(manifest.Microservices, MicroserviceSpec.AutoSubscribed) && sectionEnabled(only, SectionMicroservices)) ||
		(!manifest.AlarmMapping.IsZero() && sectionEnabled(only, SectionAlarmMapping)) ||
		(len(manifest.SmartGroups) > 0 && sectionEnabled(only, SectionSmartGroups)) ||
		(len(manifest.Dashboards) > 0 && sectionEnabled(only, SectionDashboards)) ||
		(manifest.LoginOptions != nil && sectionEnabled(only, SectionLoginOptions)) ||
		(len(manifest.InventoryRoles) > 0 && sectionEnabled(only, SectionInventoryRoles)) ||
		(len(manifest.Users) > 0 && sectionEnabled(only, SectionUsers)) ||
		(len(manifest.GlobalRoleAssignments) > 0 && sectionEnabled(only, SectionGlobalRoleAssignments)) ||
		(manifest.DeploymentManager.active() && sectionEnabled(only, SectionDeploymentManager))
}
