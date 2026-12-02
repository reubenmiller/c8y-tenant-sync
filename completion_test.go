package main

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// complete runs cobra's hidden __complete command and returns the completions
// and the directive
func complete(t *testing.T, args ...string) ([]string, cobra.ShellCompDirective) {
	t.Helper()
	cmd := newRootCmd()
	out := &bytes.Buffer{}
	cmd.SetOut(out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(append([]string{cobra.ShellCompRequestCmd}, args...))
	require.NoError(t, cmd.Execute())

	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	require.NotEmpty(t, lines)
	last := lines[len(lines)-1]
	require.True(t, strings.HasPrefix(last, ":"), "directive line: %q", last)
	directive, err := strconv.Atoi(last[1:])
	require.NoError(t, err)
	return lines[:len(lines)-1], cobra.ShellCompDirective(directive)
}

// With FilterFileExt or FilterDirs, every shell script treats the completions
// as file extensions or a directory. A flag or a description among them breaks
// the completion (zsh: "number expected", "command not found: _").
func TestFileFilterCompletionsHoldOnlyExtensions(t *testing.T) {
	var walk func(cmd *cobra.Command, path []string)
	walk = func(cmd *cobra.Command, path []string) {
		if cmd.HasParent() && !cmd.IsAvailableCommand() {
			return
		}
		t.Run(strings.Join(append([]string{"root"}, path...), "_"), func(t *testing.T) {
			completions, directive := complete(t, append(path, "")...)
			if directive&(cobra.ShellCompDirectiveFilterFileExt|cobra.ShellCompDirectiveFilterDirs) == 0 {
				return
			}
			for _, c := range completions {
				assert.NotContains(t, c, "\t", "completion has a description")
				assert.False(t, strings.HasPrefix(c, "-"), "completion %q is a flag", c)
			}
		})
		for _, sub := range cmd.Commands() {
			walk(sub, append(append([]string{}, path...), sub.Name()))
		}
	}
	walk(newRootCmd(), nil)
}

func TestBundleCompletesManifestFiles(t *testing.T) {
	completions, directive := complete(t, "bundle", "")
	assert.Equal(t, []string{"yaml", "yml"}, completions)
	assert.Equal(t, cobra.ShellCompDirectiveFilterFileExt, directive)
}

func TestBundleRequiresOutput(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"bundle", "tenant.yaml"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"output-file"`)
}
