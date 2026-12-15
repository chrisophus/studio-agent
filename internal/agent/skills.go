package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/chrisophus/studio-agent/internal/config"
)

// maxSkills caps the skills in the index; maxSkillDescription caps one
// description in the prompt, in bytes.
const (
	maxSkills           = 100
	maxSkillDescription = 200
)

// Skill is one entry of a session's skill index: a folder with a SKILL.md.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Path is the SKILL.md file.
	Path string `json:"path"`
	// Manual is set for a skill with disable-model-invocation: true. It is
	// listed by `about` but left out of the system prompt.
	Manual bool `json:"manual,omitempty"`
}

// Skills is the session's skill index, by name: all skills found when the
// session was created, the manual-only ones flagged.
func (s *Session) Skills() []Skill { return s.Meta.Skills }

// skillDirs are the directories scanned for skills, later ones winning.
func skillDirs(cfg *config.Config, cwd string) []string {
	if cfg != nil && len(cfg.SkillDirs) > 0 {
		home, _ := os.UserHomeDir()
		var out []string
		for _, d := range cfg.SkillDirs {
			if d == "~" || strings.HasPrefix(d, "~/") {
				d = filepath.Join(home, strings.TrimPrefix(d, "~"))
			} else if !filepath.IsAbs(d) {
				d = filepath.Join(cwd, d)
			}
			out = append(out, d)
		}
		return out
	}
	var out []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		out = append(out, filepath.Join(home, ".claude", "skills"))
	}
	return append(out, filepath.Join(cwd, ".cursor", "skills"), filepath.Join(cwd, ".claude", "skills"))
}

// scanSkills reads every skill in dirs. It returns the first maxSkills by
// name, how many were found, and the directories that exist.
func scanSkills(dirs []string) (skills []Skill, total int, existing []string) {
	byName := map[string]Skill{}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		existing = append(existing, dir)
		for _, e := range entries {
			p := filepath.Join(dir, e.Name(), "SKILL.md")
			// Folders and links to folders; the file itself must be regular.
			if fi, err := os.Stat(filepath.Join(dir, e.Name())); err != nil || !fi.IsDir() {
				continue
			}
			if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
				continue
			}
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			fm := frontmatter(string(b))
			name := fm["name"]
			if name == "" {
				continue
			}
			byName[name] = Skill{Name: name, Description: skillLine(fm["description"]), Path: p,
				Manual: strings.EqualFold(fm["disable-model-invocation"], "true")}
		}
	}
	for _, sk := range byName {
		skills = append(skills, sk)
	}
	sort.Slice(skills, func(i, j int) bool { return skills[i].Name < skills[j].Name })
	total = len(skills)
	if len(skills) > maxSkills {
		skills = skills[:maxSkills]
	}
	return skills, total, existing
}

// frontmatter reads the key: value lines between the leading --- lines.
// Block scalars (> or |) are joined into one line.
func frontmatter(text string) map[string]string {
	out := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return out
	}
	for i := 1; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "---" {
			break
		}
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if v != "" && strings.Trim(v, ">|-+") == "" {
			var parts []string
			for i+1 < len(lines) && (lines[i+1] == "" || lines[i+1][0] == ' ' || lines[i+1][0] == '\t') {
				i++
				parts = append(parts, strings.TrimSpace(lines[i]))
			}
			v = strings.Join(parts, " ")
		}
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[k] = v
	}
	return out
}

func skillLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// cutBytes cuts s to at most n bytes at a character boundary.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// skillsPrompt is the system prompt section for the index: one line for each
// skill the model may use.
func skillsPrompt(skills []Skill, total int) string {
	var lines []string
	for _, sk := range skills {
		if sk.Manual {
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s: %s (%s)", sk.Name, cutBytes(sk.Description, maxSkillDescription), sk.Path))
	}
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Skills available. When a task matches a skill, read its SKILL.md before starting, and say in your reply which skill you are following.\n")
	b.WriteString(strings.Join(lines, "\n"))
	if total > len(skills) {
		fmt.Fprintf(&b, "\nThere are %d skills; only the first %d by name are listed.", total, len(skills))
	}
	return b.String()
}
