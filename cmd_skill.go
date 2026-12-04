package main

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// skillName is the name of the agent skill and of the folder it is written to
const skillName = "c8y-tenant-sync"

// skillDir is the folder of the agent skill in the repository (the skill of
// the Claude Code plugin in plugins/c8y-tenant-sync)
const skillDir = "plugins/c8y-tenant-sync/skills/c8y-tenant-sync"

// skillFiles holds the agent skill, so the skill always matches the flags of
// the binary
//
//go:embed plugins/c8y-tenant-sync/skills/c8y-tenant-sync
var skillFiles embed.FS

func init() {
	registerCommand(newSkillCmd)
}

func newSkillCmd() *cobra.Command {
	var outputDir string
	var force bool
	cmd := &cobra.Command{
		Use:   "skill",
		Short: "Print or install the agent skill for AI coding agents",
		Long: `Print the agent skill (SKILL.md) which teaches AI coding agents, such as Claude Code,
how to configure and apply tenant-sync manifests safely: export or init, edit,
validate, dry run, show the changes to the user, then apply.

With --output-dir, every file of the skill is written to DIR/` + skillName + `/, for
example --output-dir .claude/skills (this project) or --output-dir ~/.claude/skills
(every project). Existing files are only overwritten with --force.

The skill is also available as a Claude Code plugin from the repository. Use either
the plugin or --output-dir, not both.`,
		Example: formatExamples(
			example{"skill", "Print the agent skill"},
			example{"skill --output-dir .claude/skills", "Install the skill for Claude Code in the current project"},
			example{"skill --output-dir ~/.claude/skills --force", "Install or update the skill for Claude Code in every project"},
		),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if outputDir == "" {
				return printSkill(cmd)
			}
			dir, err := writeSkill(outputDir, force)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), dir)
			return nil
		},
	}
	cmd.Flags().StringVar(&outputDir, "output-dir", "", "Write every file of the skill to DIR/"+skillName+"/ (e.g. .claude/skills) and print the folder")
	cmd.Flags().BoolVar(&force, "force", false, "Overwrite the files of the skill if they already exist")
	_ = cmd.MarkFlagDirname("output-dir")
	return cmd
}

// printSkill writes the embedded SKILL.md to the output of the command
func printSkill(cmd *cobra.Command) error {
	content, err := skillFiles.ReadFile(skillDir + "/SKILL.md")
	if err != nil {
		return err
	}
	_, err = cmd.OutOrStdout().Write(content)
	return err
}

// skillFileNames returns the files of the embedded skill, relative to the
// skill folder
func skillFileNames() ([]string, error) {
	root, err := fs.Sub(skillFiles, skillDir)
	if err != nil {
		return nil, err
	}
	var names []string
	err = fs.WalkDir(root, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			names = append(names, path)
		}
		return nil
	})
	return names, err
}

// writeSkill writes every file of the embedded skill to outputDir/<skillName>
// and returns that folder. Without force, nothing is written when any of the
// files exists
func writeSkill(outputDir string, force bool) (string, error) {
	dir := filepath.Join(expandHome(outputDir), skillName)
	names, err := skillFileNames()
	if err != nil {
		return "", err
	}

	if !force {
		var existing []string
		for _, name := range names {
			target := filepath.Join(dir, filepath.FromSlash(name))
			if _, err := os.Stat(target); err == nil {
				existing = append(existing, target)
			}
		}
		switch len(existing) {
		case 0:
		case 1:
			return "", fmt.Errorf("%s already exists (use --force to overwrite)", existing[0])
		default:
			return "", fmt.Errorf("%s already exist (use --force to overwrite)", strings.Join(existing, ", "))
		}
	}

	for _, name := range names {
		content, err := skillFiles.ReadFile(skillDir + "/" + name)
		if err != nil {
			return "", err
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(target, content, 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// expandHome replaces a leading ~ with the home directory, for a quoted
// --output-dir "~/.claude/skills" which the shell did not expand
func expandHome(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~"))
}
