package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newImportCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Create a manifest from the configuration of another deployment tool",
		Long: `Create a manifest from the configuration of another deployment tool.

Supported tools:
- msd: the microservice-deployer (its environment variables or env file)`,
		Example: formatExamples(
			example{"import msd --env-file credentials.env --output-file tenant.yaml", "Create a manifest from a microservice-deployer env file"},
		),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(newImportMSDCmd())
	return cmd
}

// importMSDOptions holds the flags of the import msd command
type importMSDOptions struct {
	envFiles []string
	output   string
	force    bool
}

func newImportMSDCmd() *cobra.Command {
	opts := &importMSDOptions{}
	cmd := &cobra.Command{
		Use:   "msd",
		Short: "Create a manifest from a microservice-deployer configuration",
		Long: `Create a manifest from the configuration of the microservice-deployer (MSD).

The variables are read from the --env-file files (as for docker run --env-file), or from
the environment when no file is given:

- MICROSERVICE_URLS_STRING, APP_URLS_STRING and UI_PLUGINS_URLS_STRING: the microservices,
  web applications and extensions, each with a source relative to RESOURCE_BASE_URL. http(s)
  files use the named source "resources" (with the credentials of RESOURCE_USER and
  RESOURCE_PASSWORD, which stay in the environment), GitHub releases/latest URLs a github
  source and file:///localfs/ files a local path
- UI_PLUGINS_TAGS, UI_PLUGINS_ROLLING_TAGS, UI_PLUGINS_AVAILABILITY and
  UI_PLUGINS_NO_WEBSDK_STABLE_TAG: the tags and availability of the extensions
- UI_PLUGINS_INSTALLS: the extensions installed into web applications
- MANIFEST_OVERRIDES: manifest overrides, names, keys and context paths
- SKIP_SUBSCRIPTION: has no equivalent (microservices are subscribed), so it is reported

Names come from the filenames, like MSD's microservice names. Everything which needs a
review is printed as a warning and listed at the top of the manifest. The tenant
credentials (HOST_NAME, USERNAME, PASSWORD) are not imported: run with a go-c8y-cli session.`,
		Example: formatExamples(
			example{"import msd --env-file credentials.env", "Print a manifest for the configuration of an env file"},
			example{"import msd --env-file credentials.env --output-file tenant.yaml", "Write the manifest to a file"},
			example{"import msd --output-file tenant.yaml", "Read the MSD variables from the environment"},
		),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runImportMSD(opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	flags := cmd.Flags()
	flags.StringArrayVar(&opts.envFiles, "env-file", nil, "Read the variables from an env file (KEY=VALUE lines) instead of the environment; repeat it for several files (later files win)")
	flags.StringVar(&opts.output, "output-file", "", "Write the manifest to a file instead of stdout")
	flags.BoolVar(&opts.force, "force", false, "Overwrite the --output-file file if it already exists")
	_ = cmd.RegisterFlagCompletionFunc("env-file", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return nil, cobra.ShellCompDirectiveDefault
	})
	_ = cmd.RegisterFlagCompletionFunc("output-file", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return []string{"yaml", "yml"}, cobra.ShellCompDirectiveFilterFileExt
	})
	return cmd
}

func runImportMSD(opts *importMSDOptions, stdout, stderr io.Writer) error {
	if opts.output != "" && !opts.force {
		if _, err := os.Stat(opts.output); err == nil {
			return fmt.Errorf("%s already exists (use --force to overwrite)", opts.output)
		}
	}

	vars := msdVariablesFromEnv()
	origin := "the environment"
	if len(opts.envFiles) > 0 {
		vars = map[string]string{}
		var names []string
		for _, file := range opts.envFiles {
			data, err := os.ReadFile(file)
			if err != nil {
				return fmt.Errorf("failed to read env file: %w", err)
			}
			fileVars, err := ParseEnvFile(data)
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			for name, value := range fileVars {
				vars[name] = value
			}
			names = append(names, filepath.Base(file))
		}
		origin = strings.Join(names, ", ")
	}

	manifest, warnings, err := ImportMSD(vars)
	if err != nil {
		return err
	}
	if len(manifest.Microservices)+len(manifest.Applications)+len(manifest.Extensions) == 0 {
		return fmt.Errorf("nothing to import: %s sets none of %s, %s, %s", origin, msdMicroserviceURLs, msdAppURLs, msdPluginURLs)
	}
	if err := manifest.Validate(); err != nil {
		return fmt.Errorf("the imported manifest is invalid: %w", err)
	}

	header := []string{fmt.Sprintf("Imported from the microservice-deployer configuration of %s on %s", origin, time.Now().UTC().Format(time.RFC3339))}
	if manifest.Sources[msdResourceSourceName].HTTP.HasCredentials() {
		header = append(header, fmt.Sprintf("Set %s and %s in the environment of the run.", msdResourceUser, msdResourcePassword))
	}
	if len(warnings) > 0 {
		header = append(header, "", "To review:")
		for _, warning := range warnings {
			header = append(header, "- "+warning)
		}
	}
	content, err := marshalManifest(manifest, strings.Join(header, "\n"), "${"+msdResourceUser+"}")
	if err != nil {
		return err
	}

	for _, warning := range warnings {
		fmt.Fprintf(stderr, "⚠ %s\n", warning)
	}
	if opts.output == "" {
		_, err := stdout.Write(content)
		return err
	}
	if err := os.WriteFile(opts.output, content, 0o644); err != nil {
		return fmt.Errorf("failed to write manifest: %w", err)
	}
	fmt.Fprintf(stderr, "✓ Wrote %s\n", opts.output)
	return nil
}
