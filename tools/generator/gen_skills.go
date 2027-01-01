package generator

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template"

	am "github.com/pancsta/asyncmachine-go"
)

// ///// ///// /////

// ///// CLI SKILL

// ///// ///// /////

type Subcommand struct {
	Name string
	Help string
}

type Command struct {
	Name        string
	Help        string
	Subcommands []Subcommand
}

type CliData struct {
	Commands map[string]Command
	List     []Command
}

func (d CliData) Cmd(name string) Command {
	return d.Commands[name]
}

func (c Command) Subcmd(name string) Subcommand {
	for _, sub := range c.Subcommands {
		if sub.Name == name {
			return sub
		}
	}
	return Subcommand{}
}

func genSkillCli(ctx context.Context, g *skillGen) error {
	root := goModuleRoot()
	if root == "" {
		fmt.Fprintln(os.Stderr,
			"warning: no asyncmachine-go module found, skipping am-cli")
		return nil
	}

	readmes, err := fs.Glob(am.Docs, "tools/cmd/*/README.md")
	if err != nil {
		return err
	}
	sort.Strings(readmes)

	var commands []Command
	cmdMap := make(map[string]Command)

	for _, readme := range readmes {
		cmdName := filepath.Base(filepath.Dir(readme))
		cmdPkg := fmt.Sprintf("./tools/cmd/%s", cmdName)

		rootHelp, err := runHelp(ctx, root, cmdPkg)
		if err != nil {
			return fmt.Errorf("failed to run help for %s: %w", cmdName, err)
		}
		rootHelp = strings.TrimSpace(rootHelp)

		subcmdNames := extractSubcommands(rootHelp)
		var subcommands []Subcommand
		for _, sub := range subcmdNames {
			if sub == "help" || sub == "completion" || sub == "states-file" {
				continue
			}
			subHelp, err := runHelp(ctx, root, cmdPkg, sub)
			if err != nil {
				// Some subcommands might not support help; continue
				continue
			}
			subcommands = append(subcommands, Subcommand{
				Name: sub,
				Help: strings.TrimSpace(subHelp),
			})
		}

		cmd := Command{
			Name:        cmdName,
			Help:        rootHelp,
			Subcommands: subcommands,
		}
		commands = append(commands, cmd)
		cmdMap[cmdName] = cmd
	}

	out, err := renderTemplate("skill_cli.tmpl", CliData{
		Commands: cmdMap,
		List:     commands,
	})
	if err != nil {
		return err
	}

	return g.write("am-cli", out)
}

func runHelp(ctx context.Context, root string, args ...string) (string, error) {
	cmdArgs := append([]string{"run"}, args...)
	cmdArgs = append(cmdArgs, "--help")

	cmd := exec.CommandContext(ctx, "go", cmdArgs...)
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	out := stdout.String()
	if out == "" {
		out = stderr.String()
	}
	return out, err
}

func extractSubcommands(helpText string) []string {
	var subcmds []string
	seen := make(map[string]bool)

	// 1. go-arg Commands: section
	inCommandsSection := false
	for _, line := range strings.Split(helpText, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(line, "Commands:") {
			inCommandsSection = true
			continue
		}
		if inCommandsSection {
			if trimmed == "" {
				inCommandsSection = false
				continue
			}
			if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") {
				fields := strings.Fields(trimmed)
				if len(fields) > 0 {
					name := fields[0]
					if !seen[name] {
						seen[name] = true
						subcmds = append(subcmds, name)
					}
				}
			} else {
				inCommandsSection = false
			}
		}
	}

	// 2. Cobra sections (eg Mutations, Waiting, Checking, REPL,
	// Additional Commands)
	cobraHeaderRe := regexp.MustCompile(
		`^(Mutations|Waiting|Checking|REPL|Available Commands|Commands):\s*$`)
	inCobraSection := false
	for _, line := range strings.Split(helpText, "\n") {
		trimmed := strings.TrimSpace(line)
		if cobraHeaderRe.MatchString(trimmed) {
			inCobraSection = true
			continue
		}
		if inCobraSection {
			if trimmed == "" {
				inCobraSection = false
				continue
			}
			if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") {
				fields := strings.Fields(trimmed)
				if len(fields) > 0 {
					name := fields[0]
					if !seen[name] && !strings.HasPrefix(name, "-") {
						seen[name] = true
						subcmds = append(subcmds, name)
					}
				}
			} else {
				inCobraSection = false
			}
		}
	}

	return subcmds
}

// ///// ///// /////

// ///// AM SKILLS (am, am-cook, am-full, am-mini, am-readme)

// ///// ///// /////

type AmData struct {
	Base         string
	Schema       string
	States       string
	Basic        string
	MachTemplate string
}

type CookData struct {
	Base     string
	Cookbook string
}

type ReadmeSection struct {
	Path     string
	Filename string
	Content  string
}

type FullData struct {
	Base    string
	Manual  string
	Wasm    string
	AI      string
	Editors string
}

type ReadmeData struct {
	Readmes []ReadmeSection
}

type MiniData struct {
	Base           string
	Mini           string
	GettingStarted string
}

// skillGen writes generated skills into dir.
type skillGen struct {
	dir   string
	force bool
}

func (g *skillGen) write(name, content string) error {
	path := filepath.Join(g.dir, name, "SKILL.md")
	if !g.force {
		if _, err := os.Stat(path); err == nil {
			fmt.Printf("Skipped %s (exists, use -f)\n", path)
			return nil
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("failed to create %s: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	fmt.Printf("Generated %s\n", path)

	return nil
}

// genSkillAm generates the base "am" skill out of the general guidelines,
// the example schema, the predefined states, and the basic/mach_template
// examples.
func genSkillAm(g *skillGen) (string, error) {
	base, err := readFile("docs/editors/SKILL.md")
	if err != nil {
		return "", err
	}
	schema, err := readFile("docs/editors/schema.go")
	if err != nil {
		return "", err
	}
	// states.md already wraps itself in a ```go fence
	states, err := readFile("docs/editors/states.md")
	if err != nil {
		return "", err
	}
	basic, err := readFile("examples/basic/basic.go")
	if err != nil {
		return "", err
	}
	machTemplate, err := readFile("examples/mach_template/mach_template.go")
	if err != nil {
		return "", err
	}

	out, err := renderTemplate("skill_am.tmpl", AmData{
		Base:         strings.TrimSpace(base),
		Schema:       strings.TrimSpace(schema),
		States:       strings.TrimSpace(states),
		Basic:        strings.TrimSpace(basic),
		MachTemplate: strings.TrimSpace(machTemplate),
	})
	if err != nil {
		return "", err
	}

	return out, g.write("am", out)
}

// genSkillCook extends the "am" skill with the cookbook.
func genSkillCook(g *skillGen, amSkill string) (string, error) {
	cookbook, err := readMarkdownSection("docs/cookbook.md")
	if err != nil {
		return "", err
	}

	out, err := renderTemplate("skill_cook.tmpl", CookData{
		Base:     renameSkill(amSkill, "am-cook", descCook),
		Cookbook: cookbook,
	})
	if err != nil {
		return "", err
	}

	return out, g.write("am-cook", out)
}

// genSkillFull extends the "am-cook" skill with the manual, WASM, AI, and
// editor docs.
func genSkillFull(g *skillGen, cookSkill string) error {
	manual, err := readMarkdownSection("docs/manual.md")
	if err != nil {
		return err
	}
	wasm, err := readMarkdownSection("docs/wasm.md")
	if err != nil {
		return err
	}
	ai, err := readMarkdownSection("docs/ai.md")
	if err != nil {
		return err
	}
	editors, err := readMarkdownSection("docs/editors/README.md")
	if err != nil {
		return err
	}

	out, err := renderTemplate("skill_full.tmpl", FullData{
		Base:    renameSkill(cookSkill, "am-full", descFull),
		Manual:  manual,
		Wasm:    wasm,
		AI:      ai,
		Editors: editors,
	})
	if err != nil {
		return err
	}

	return g.write("am-full", out)
}

// genSkillReadme generates the "am-readme" skill out of every package README,
// without the base "am" guidelines.
func genSkillReadme(g *skillGen) error {
	readmes, err := readPackageReadmes()
	if err != nil {
		return err
	}

	out, err := renderTemplate("skill_readme.tmpl", ReadmeData{
		Readmes: readmes,
	})
	if err != nil {
		return err
	}

	return g.write("am-readme", out)
}

// genSkillMini extends the general guidelines with the condensed cheatsheet
// and the getting-started tutorial, skipping the longer am-only reference
// material.
func genSkillMini(g *skillGen) error {
	base, err := readFile("docs/editors/SKILL.md")
	if err != nil {
		return err
	}
	mini, err := readFile("docs/editors/mini.md")
	if err != nil {
		return err
	}
	gettingStarted, err := readMarkdownSection("docs/getting-started.md")
	if err != nil {
		return err
	}

	out, err := renderTemplate("skill_mini.tmpl", MiniData{
		Base:           renameSkill(strings.TrimSpace(base), "am-mini", descMini),
		Mini:           strings.TrimSpace(mini),
		GettingStarted: gettingStarted,
	})
	if err != nil {
		return err
	}

	return g.write("am-mini", out)
}

// readPackageReadmes returns the README.md of every /pkg package, sorted by
// path, for inclusion in the am-readme skill.
func readPackageReadmes() ([]ReadmeSection, error) {
	readmes := make([]ReadmeSection, 0, 10)
	paths := []string{
		"pkg/*/README.md",
		"tools/cmd/*/README.md",
	}
	for _, pattern := range paths {
		matches, err := fs.Glob(am.Docs, pattern)
		if err != nil {
			return nil, fmt.Errorf("failed to glob %s: %w", pattern, err)
		}
		sort.Strings(matches)

		for _, path := range matches {
			content, err := readMarkdownSection(path)
			if err != nil {
				return nil, err
			}
			readmes = append(readmes, ReadmeSection{
				Path:     path,
				Filename: filepath.Base(path),
				Content:  content,
			})
		}
	}

	// pkg/x/pubsub is a separate Go module and can't be embedded. Add it when
	// running from the repo.
	if root := goModuleRoot(); root != "" {
		path := filepath.Join(root, "pkg", "x", "pubsub", "README.md")
		if content, err := os.ReadFile(path); err == nil {
			readmes = append(readmes, ReadmeSection{
				Path:     "pkg/x/pubsub/README.md",
				Filename: "README.md",
				Content:  stripLeadingH1(strings.TrimSpace(string(content))),
			})
		}
	}

	sort.Slice(readmes, func(i, j int) bool {
		return readmes[i].Path < readmes[j].Path
	})

	return readmes, nil
}

var (
	frontmatterNameRe = regexp.MustCompile(`(?m)^name: .*$`)
	// frontmatterDescriptionRe matches `description:` along with its folded
	// continuation lines.
	frontmatterDescriptionRe = regexp.MustCompile(
		`(?m)^description:[^\n]*(?:\n[ \t]+[^\n]*)*`)
)

// Descriptions of the generated skills, each stating the level of detail and
// the content unique to that skill.
const (
	descMini = "asyncmachine - minimal guide: condensed cheatsheet plus " +
		"getting-started tutorial for quick lookups."
	descCook = "asyncmachine - detailed guide: the full core guide plus " +
		"cookbook recipes and real-world patterns."
	descFull = "asyncmachine - complete guide: core guide, cookbook, and the " +
		"full manual (largest variant)."
)

// renameSkill rewrites the `name:` and `description:` fields of a skill's YAML
// frontmatter.
func renameSkill(content, newName, description string) string {
	parts := strings.SplitN(content, "---", 3)
	if len(parts) < 3 {
		return content
	}
	parts[1] = frontmatterNameRe.ReplaceAllString(parts[1], "name: "+newName)
	parts[1] = frontmatterDescriptionRe.ReplaceAllString(
		parts[1], "description: "+strconv.Quote(description))

	return parts[0] + "---" + parts[1] + "---" + parts[2]
}

// stripLeadingH1 removes a leading `# Title` line (and the blank line after
// it) from markdown that's being nested under its own generated heading, to
// avoid two titles stacked on top of each other.
func stripLeadingH1(content string) string {
	lines := strings.SplitN(content, "\n", 2)
	if !strings.HasPrefix(lines[0], "# ") {
		return content
	}
	if len(lines) == 1 {
		return ""
	}

	return strings.TrimLeft(lines[1], "\n")
}

func readMarkdownSection(path string) (string, error) {
	content, err := readFile(path)
	if err != nil {
		return "", err
	}

	return stripLeadingH1(strings.TrimSpace(content)), nil
}

// ///// ///// /////

// ///// SHARED

// ///// ///// /////

func readFile(path string) (string, error) {
	content, err := am.Docs.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("failed to read %s: %w", path, err)
	}

	return string(content), nil
}

// fileSep renders a visual separator for an embedded file.
func fileSep(filename, path string) string {
	const (
		indent = "               "
		sep    = "----- ----- ----- ----- -----"
	)
	lines := []string{
		sep, sep,
		filename,
		sep,
		path,
		sep, sep,
	}
	for i := range lines {
		lines[i] = indent + lines[i]
	}

	return strings.Join(lines, "\n")
}

func renderTemplate(name string, data any) (string, error) {
	tmplContent, err := skillTemplates.ReadFile("skills/" + name)
	if err != nil {
		return "", fmt.Errorf("failed to read template %s: %w", name, err)
	}

	tmpl, err := template.New(name).Funcs(template.FuncMap{
		"fileSep": fileSep,
	}).Parse(string(tmplContent))
	if err != nil {
		return "", fmt.Errorf("failed to parse template %s: %w", name, err)
	}

	var b bytes.Buffer
	if err := tmpl.Execute(&b, data); err != nil {
		return "", fmt.Errorf("failed to execute template %s: %w", name, err)
	}

	return rewriteAssetLinks(b.String()), nil
}

// assetsLinkRe matches markdown links/images and HTML src/srcset attributes
// pointing at a relative "assets/..." path (eg "assets/foo.svg",
// "../assets/foo.svg"), capturing the link opener and the path after
// "assets/".
var assetsLinkRe = regexp.MustCompile(
	`(\[[^\]]*\]\(|(?:src|srcset)=")(?:\.\./|\./)*assets/([^)"]+)`)

// rewriteAssetLinks rewrites relative "assets/..." links into absolute links
// to the publicly hosted assets. Generated skills are copied out of the repo
// (eg into ~/.claude/skills), where the local assets/ symlink doesn't exist,
// so relative links would break.
func rewriteAssetLinks(content string) string {
	return assetsLinkRe.ReplaceAllString(content,
		"${1}https://pancsta.github.io/assets/${2}")
}

// embed skill templates
//
//go:embed skills/*.tmpl
var skillTemplates embed.FS

// goModuleRoot returns the asyncmachine-go module root, if the current
// directory is inside it.
func goModuleRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if _, err := os.Stat(
				filepath.Join(dir, "tools", "cmd", "am-dbg")); err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// GenSkills generates AI agent skills into dir.
func GenSkills(ctx context.Context, dir string, force bool) error {
	g := &skillGen{dir: dir, force: force}

	amSkill, err := genSkillAm(g)
	if err != nil {
		return fmt.Errorf("gen skill am: %w", err)
	}

	cookSkill, err := genSkillCook(g, amSkill)
	if err != nil {
		return fmt.Errorf("gen skill am-cook: %w", err)
	}

	if err := genSkillFull(g, cookSkill); err != nil {
		return fmt.Errorf("gen skill am-full: %w", err)
	}
	if err := genSkillReadme(g); err != nil {
		return fmt.Errorf("gen skill am-readme: %w", err)
	}
	if err := genSkillMini(g); err != nil {
		return fmt.Errorf("gen skill am-mini: %w", err)
	}
	if err := genSkillCli(ctx, g); err != nil {
		return fmt.Errorf("gen skill am-cli: %w", err)
	}

	return nil
}
