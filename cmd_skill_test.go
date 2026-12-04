package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// skillDocFiles are the files read by agents: the skill files and the guide
// for humans which describes the same commands
func skillDocFiles(t *testing.T) []string {
	t.Helper()
	names, err := skillFileNames()
	require.NoError(t, err)
	files := make([]string, 0, len(names)+1)
	for _, name := range names {
		files = append(files, filepath.Join(filepath.FromSlash(skillDir), filepath.FromSlash(name)))
	}
	return append(files, filepath.Join("docs", "ai-agents.md"))
}

// executeRoot runs the root command with args and returns what it wrote to
// its output
func executeRoot(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd()
	out := &bytes.Buffer{}
	root.SetOut(out)
	root.SetErr(&bytes.Buffer{})
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func TestSkillPrints(t *testing.T) {
	out, err := executeRoot(t, "skill")
	require.NoError(t, err)

	onDisk, err := os.ReadFile(filepath.Join(filepath.FromSlash(skillDir), "SKILL.md"))
	require.NoError(t, err)
	assert.Equal(t, string(onDisk), out)
}

func TestSkillOutputDir(t *testing.T) {
	// The embedded skill holds every file of the skill folder
	names, err := skillFileNames()
	require.NoError(t, err)
	var onDisk []string
	require.NoError(t, filepath.WalkDir(filepath.FromSlash(skillDir), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(filepath.FromSlash(skillDir), p)
		onDisk = append(onDisk, filepath.ToSlash(rel))
		return err
	}))
	sort.Strings(onDisk)
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	assert.Equal(t, onDisk, sorted)
	assert.Contains(t, names, "SKILL.md")
	assert.Contains(t, names, "reference.md")
	assert.Contains(t, names, "patterns.md")

	dir := t.TempDir()
	want := filepath.Join(dir, skillName)

	out, err := executeRoot(t, "skill", "--output-dir", dir)
	require.NoError(t, err)
	assert.Equal(t, want+"\n", out)
	for _, name := range names {
		written, err := os.ReadFile(filepath.Join(want, filepath.FromSlash(name)))
		require.NoError(t, err)
		expected, err := os.ReadFile(filepath.Join(filepath.FromSlash(skillDir), filepath.FromSlash(name)))
		require.NoError(t, err)
		assert.Equal(t, string(expected), string(written), name)
	}

	// A second call does not overwrite the files without --force
	require.NoError(t, os.WriteFile(filepath.Join(want, "SKILL.md"), []byte("changed"), 0o644))
	_, err = executeRoot(t, "skill", "--output-dir", dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exist")
	assert.Contains(t, err.Error(), "--force")
	content, err := os.ReadFile(filepath.Join(want, "SKILL.md"))
	require.NoError(t, err)
	assert.Equal(t, "changed", string(content))

	out, err = executeRoot(t, "skill", "--output-dir", dir, "--force")
	require.NoError(t, err)
	assert.Equal(t, want+"\n", out)
	content, err = os.ReadFile(filepath.Join(want, "SKILL.md"))
	require.NoError(t, err)
	assert.NotEqual(t, "changed", string(content))
}

func TestSkillRejectsArgs(t *testing.T) {
	_, err := executeRoot(t, "skill", "extra")
	require.Error(t, err)
}

// splitFrontMatter returns the YAML front matter of a Markdown file and the
// rest of the file
func splitFrontMatter(content string) (frontMatter, body string) {
	if !strings.HasPrefix(content, "---\n") {
		return "", content
	}
	end := strings.Index(content[4:], "\n---\n")
	if end < 0 {
		return "", content
	}
	return content[4 : 4+end], content[4+end+5:]
}

func TestSkillFrontMatter(t *testing.T) {
	content, err := os.ReadFile(filepath.Join(filepath.FromSlash(skillDir), "SKILL.md"))
	require.NoError(t, err)
	frontMatter, body := splitFrontMatter(string(content))
	require.NotEmpty(t, frontMatter, "SKILL.md has no front matter")
	require.NotEmpty(t, strings.TrimSpace(body))

	var meta struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(frontMatter), &meta))
	assert.Equal(t, path.Base(skillDir), meta.Name)
	assert.Equal(t, skillName, meta.Name)
	assert.NotEmpty(t, meta.Description)
	assert.Less(t, len(meta.Description), 1024)

	// Keep SKILL.md short; the details are in reference.md and patterns.md
	assert.Less(t, strings.Count(body, "\n"), 160, "SKILL.md is getting long")
}

var markdownLinkRegexp = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// repoBlobPrefix is the start of an absolute link to a file of the
// repository
const repoBlobPrefix = "https://github.com/reubenmiller/c8y-tenant-sync/blob/main/"

func TestSkillLinks(t *testing.T) {
	names, err := skillFileNames()
	require.NoError(t, err)
	for _, name := range names {
		content, err := skillFiles.ReadFile(skillDir + "/" + name)
		require.NoError(t, err)
		for _, match := range markdownLinkRegexp.FindAllStringSubmatch(string(content), -1) {
			target := match[1]
			switch {
			case strings.HasPrefix(target, "#"):
				continue
			case strings.HasPrefix(target, repoBlobPrefix):
				// A link to the rest of the repository names an existing file
				file := strings.TrimPrefix(target, repoBlobPrefix)
				file, _, _ = strings.Cut(file, "#")
				_, err := os.Stat(filepath.FromSlash(file))
				assert.NoError(t, err, "%s links to a missing file: %s", name, target)
			case strings.HasPrefix(target, "https://"), strings.HasPrefix(target, "http://"):
				continue
			default:
				// A relative link stays inside the skill folder, which is all
				// the plugin and skill --output-dir install
				file, _, _ := strings.Cut(target, "#")
				resolved := path.Join(path.Dir(skillDir+"/"+name), file)
				assert.True(t, strings.HasPrefix(resolved, skillDir+"/"), "%s links outside the skill folder: %s (use %s...)", name, target, repoBlobPrefix)
				_, err := skillFiles.ReadFile(resolved)
				assert.NoError(t, err, "%s links to a missing file: %s", name, target)
			}
		}
	}
}

func TestPluginManifests(t *testing.T) {
	var marketplace struct {
		Name  string `json:"name"`
		Owner struct {
			Name string `json:"name"`
		} `json:"owner"`
		Plugins []struct {
			Name        string `json:"name"`
			Source      string `json:"source"`
			Description string `json:"description"`
		} `json:"plugins"`
	}
	content, err := os.ReadFile(filepath.Join(".claude-plugin", "marketplace.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(content, &marketplace))
	assert.NotEmpty(t, marketplace.Name)
	assert.NotEmpty(t, marketplace.Owner.Name)
	require.Len(t, marketplace.Plugins, 1)
	entry := marketplace.Plugins[0]
	assert.NotEmpty(t, entry.Description)
	require.True(t, strings.HasPrefix(entry.Source, "./"), "the plugin source is a relative path: %s", entry.Source)

	var plugin struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		License     string `json:"license"`
		Version     string `json:"version"`
	}
	pluginDir := filepath.FromSlash(strings.TrimPrefix(entry.Source, "./"))
	content, err = os.ReadFile(filepath.Join(pluginDir, ".claude-plugin", "plugin.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(content, &plugin))
	assert.Equal(t, entry.Name, plugin.Name)
	assert.NotEmpty(t, plugin.Description)
	assert.Empty(t, plugin.Version, "without a version, plugin updates follow the repository commit")

	license, err := os.ReadFile("LICENSE")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(license), plugin.License+" License"), "plugin.json license %q does not match LICENSE", plugin.License)

	// The skill of the plugin is the skill the binary embeds
	assert.Equal(t, filepath.Join(pluginDir, "skills", skillName), filepath.FromSlash(skillDir))
	_, err = os.Stat(filepath.Join(pluginDir, "skills", skillName, "SKILL.md"))
	require.NoError(t, err)
}

var (
	fencedBlockRegexp = regexp.MustCompile("(?ms)^\\s*```([a-z]*)\\n(.*?)^\\s*```")
	codeSpanRegexp    = regexp.MustCompile("`([^`\\n]+)`")
)

// codeTexts returns the lines of the fenced code blocks and the inline code
// spans of a Markdown document
func codeTexts(content string) []string {
	var texts []string
	for _, block := range fencedBlockRegexp.FindAllStringSubmatch(content, -1) {
		texts = append(texts, strings.Split(block[2], "\n")...)
	}
	prose := fencedBlockRegexp.ReplaceAllString(content, "")
	for _, span := range codeSpanRegexp.FindAllStringSubmatch(prose, -1) {
		texts = append(texts, span[1])
	}
	return texts
}

// shellOperators end the tenant-sync part of a command line
var shellOperators = map[string]bool{
	">": true, ">>": true, "2>": true, "2>&1": true, "|": true, "||": true,
	";": true, "&&": true, "$?": true, "<": true, "&": true,
}

// tenantSyncArgs returns the arguments after "c8y tenant-sync" (or
// "c8y --session <name> tenant-sync") of a command line, up to the first
// shell operator. ok is false when the line is not a tenant-sync command
func tenantSyncArgs(line string) (args []string, ok bool) {
	words := strings.Fields(strings.TrimSpace(line))
	if len(words) >= 4 && words[0] == "c8y" && words[1] == "--session" && words[3] == "tenant-sync" {
		words = words[4:]
	} else if len(words) >= 2 && words[0] == "c8y" && words[1] == "tenant-sync" {
		words = words[2:]
	} else {
		return nil, false
	}
	for _, word := range words {
		if shellOperators[word] || strings.HasPrefix(word, ">") || strings.HasPrefix(word, "2>") || strings.HasPrefix(word, "|") {
			break
		}
		if trimmed, found := strings.CutSuffix(word, ";"); found {
			args = append(args, trimmed)
			break
		}
		args = append(args, word)
	}
	return args, true
}

// lookupFlag finds a long (--name) or short (-n) flag of cmd, including the
// inherited flags
func lookupFlag(cmd *cobra.Command, arg string) *pflag.Flag {
	if name, found := strings.CutPrefix(arg, "--"); found {
		name, _, _ = strings.Cut(name, "=")
		return cmd.Flag(name)
	}
	short := strings.TrimPrefix(arg, "-")[:1]
	if flag := cmd.Flags().ShorthandLookup(short); flag != nil {
		return flag
	}
	return cmd.InheritedFlags().ShorthandLookup(short)
}

func TestTenantSyncArgs(t *testing.T) {
	for _, tc := range []struct {
		line string
		args []string
		ok   bool
	}{
		{"c8y tenant-sync run tenant.yaml --dry > dry.json", []string{"run", "tenant.yaml", "--dry"}, true},
		{"c8y --session prod tenant-sync validate - -o json < tenant.yaml", []string{"validate", "-", "-o", "json"}, true},
		{"c8y tenant-sync validate x.yaml -o json | jq .", []string{"validate", "x.yaml", "-o", "json"}, true},
		{"c8y tenant-sync run t.yaml; echo $?", []string{"run", "t.yaml"}, true},
		{"c8y currenttenant get", nil, false},
		{"jq . dry.json", nil, false},
	} {
		args, ok := tenantSyncArgs(tc.line)
		assert.Equal(t, tc.ok, ok, tc.line)
		assert.Equal(t, tc.args, args, tc.line)
	}
}

// TestSkillCommandsExist keeps the commands and flags which the skill and the
// agent guide use in sync with the binary
func TestSkillCommandsExist(t *testing.T) {
	root := newRootCmd()
	root.InitDefaultHelpFlag()
	root.InitDefaultVersionFlag()
	var initHelp func(cmd *cobra.Command)
	initHelp = func(cmd *cobra.Command) {
		cmd.InitDefaultHelpFlag()
		for _, sub := range cmd.Commands() {
			initHelp(sub)
		}
	}
	initHelp(root)

	checked := 0
	for _, file := range skillDocFiles(t) {
		content, err := os.ReadFile(file)
		require.NoError(t, err)
		for _, text := range codeTexts(string(content)) {
			args, ok := tenantSyncArgs(text)
			if !ok {
				continue
			}
			checked++

			// The leading words which name subcommands select the command
			cmd := root
			i := 0
			for ; i < len(args); i++ {
				sub := findSubcommand(cmd, args[i])
				if sub == nil {
					break
				}
				cmd = sub
			}
			for _, arg := range args[i:] {
				if !strings.HasPrefix(arg, "-") || arg == "-" || arg == "--" {
					continue
				}
				assert.NotNil(t, lookupFlag(cmd, arg), "%s: %q uses %s, which %s does not have", file, text, arg, cmd.CommandPath())
			}
		}
	}
	assert.Greater(t, checked, 20, "found too few tenant-sync commands in the skill files")
}

// findSubcommand returns the subcommand of cmd named name (or an alias), or
// nil
func findSubcommand(cmd *cobra.Command, name string) *cobra.Command {
	for _, sub := range cmd.Commands() {
		if sub.Name() == name || sub.HasAlias(name) {
			return sub
		}
	}
	return nil
}

func TestSkillYAMLSnippetsValidate(t *testing.T) {
	schema := compileSchema(t)

	generated, err := GenerateSchema()
	require.NoError(t, err)
	var full struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(generated, &full))

	validated := 0
	for _, file := range skillDocFiles(t) {
		content, err := os.ReadFile(file)
		require.NoError(t, err)
		for _, block := range fencedBlockRegexp.FindAllStringSubmatch(string(content), -1) {
			if block[1] != "yaml" {
				continue
			}
			var doc yaml.Node
			require.NoError(t, yaml.Unmarshal([]byte(block[2]), &doc), "%s: invalid YAML:\n%s", file, block[2])
			if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode || len(doc.Content[0].Content) == 0 {
				continue
			}
			if _, isSection := full.Properties[doc.Content[0].Content[0].Value]; !isSection {
				continue
			}
			validated++
			assert.NoError(t, validateYAML(t, schema, []byte(block[2])), "%s: snippet does not match the schema:\n%s", file, block[2])
		}
	}
	assert.Greater(t, validated, 10, "found too few manifest snippets in the skill files")
}

var (
	// allowedC8yTokens may contain c8y in prose
	allowedC8yTokens = []string{"go-c8y-cli", "c8y-tenant-sync", "c8y tenant-sync", "c8y MCP server"}
	urlRegexp        = regexp.MustCompile(`https?://\S+`)
	c8yWordRegexp    = regexp.MustCompile(`\bc8y\b`)
)

// TestSkillProse checks the writing rules of the skill files and the agent
// guide: no em-dashes, and Cumulocity (not C8Y or c8y) as the product name
// outside code
func TestSkillProse(t *testing.T) {
	for _, file := range skillDocFiles(t) {
		content, err := os.ReadFile(file)
		require.NoError(t, err)
		for i, line := range strings.Split(string(content), "\n") {
			assert.False(t, strings.ContainsRune(line, '—'), "%s:%d contains an em-dash: %s", file, i+1, line)
		}

		_, body := splitFrontMatter(string(content))
		prose := fencedBlockRegexp.ReplaceAllString(body, "")
		prose = codeSpanRegexp.ReplaceAllString(prose, "")
		prose = urlRegexp.ReplaceAllString(prose, "")
		for _, token := range allowedC8yTokens {
			prose = strings.ReplaceAll(prose, token, "")
		}
		for i, line := range strings.Split(prose, "\n") {
			assert.NotContains(t, line, "C8Y", "%s: C8Y in prose (line %d of the prose): %s", file, i+1, line)
			assert.False(t, c8yWordRegexp.MatchString(line), "%s: c8y as a word in prose (line %d of the prose): %s", file, i+1, line)
		}
	}
}
