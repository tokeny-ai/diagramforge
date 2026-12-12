package ai

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"
)

// Built-in agent skills: each directory under agentskills/ holds a SKILL.md (frontmatter name +
// description, then instructions) and optional references/ and scripts/. The system prompt lists
// only names and descriptions; the agent loads a skill's files on demand with read_skill and runs
// its scripts with run_script (progressive disclosure, as in pi and Tokeny).
//
//go:embed agentskills
var builtinSkillFS embed.FS

const skillRoot = "agentskills"

type agentSkill struct {
	Name        string
	Description string
	// Files lists every file of the skill relative to its directory, SKILL.md first.
	Files []string
}

var loadBuiltinSkills = sync.OnceValues(func() ([]agentSkill, error) {
	entries, err := fs.ReadDir(builtinSkillFS, skillRoot)
	if err != nil {
		return nil, err
	}
	var skills []agentSkill
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := path.Join(skillRoot, e.Name())
		raw, err := fs.ReadFile(builtinSkillFS, path.Join(dir, "SKILL.md"))
		if err != nil {
			return nil, fmt.Errorf("skill %s: %w", e.Name(), err)
		}
		meta := parseSkillFrontmatter(string(raw))
		if meta["name"] != e.Name() || meta["description"] == "" {
			return nil, fmt.Errorf("skill %s: frontmatter needs name %q and a description", e.Name(), e.Name())
		}
		sk := agentSkill{Name: e.Name(), Description: meta["description"], Files: []string{"SKILL.md"}}
		err = fs.WalkDir(builtinSkillFS, dir, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return werr
			}
			if rel := strings.TrimPrefix(p, dir+"/"); rel != "SKILL.md" {
				sk.Files = append(sk.Files, rel)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.Strings(sk.Files[1:])
		skills = append(skills, sk)
	}
	return skills, nil
})

// parseSkillFrontmatter reads the single-line `key: value` pairs of a leading --- block.
func parseSkillFrontmatter(doc string) map[string]string {
	out := map[string]string{}
	rest, ok := strings.CutPrefix(strings.TrimLeft(doc, "\ufeff"), "---")
	if !ok {
		return out
	}
	block, _, ok := strings.Cut(rest, "\n---")
	if !ok {
		return out
	}
	for _, line := range strings.Split(block, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok {
			out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return out
}

func findAgentSkill(name string) (agentSkill, error) {
	skills, err := loadBuiltinSkills()
	if err != nil {
		return agentSkill{}, err
	}
	names := make([]string, 0, len(skills))
	for _, sk := range skills {
		if sk.Name == name {
			return sk, nil
		}
		names = append(names, sk.Name)
	}
	return agentSkill{}, fmt.Errorf("unknown skill %q; available: %s", name, strings.Join(names, ", "))
}

// readAgentSkillFile returns one file of a skill; file defaults to SKILL.md and must be listed in
// the skill's Files (no path traversal into other skills).
func readAgentSkillFile(name, file string) (string, agentSkill, error) {
	sk, err := findAgentSkill(strings.TrimSpace(name))
	if err != nil {
		return "", sk, err
	}
	file = strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(strings.TrimSpace(file), "\\", "/")), "/")
	if file == "" || file == "." {
		file = "SKILL.md"
	}
	for _, f := range sk.Files {
		if f == file {
			raw, err := fs.ReadFile(builtinSkillFS, path.Join(skillRoot, sk.Name, f))
			return string(raw), sk, err
		}
	}
	return "", sk, fmt.Errorf("skill %s has no file %q; files: %s", sk.Name, file, strings.Join(sk.Files, ", "))
}

// formatSkillsForPrompt renders the skill index for the system prompt (pi's <available_skills> format).
func formatSkillsForPrompt(skills []agentSkill) string {
	var b strings.Builder
	b.WriteString("<available_skills>\n")
	for _, sk := range skills {
		fmt.Fprintf(&b, "  <skill>\n    <name>%s</name>\n    <description>%s</description>\n  </skill>\n",
			xmlEscape(sk.Name), xmlEscape(sk.Description))
	}
	b.WriteString("</available_skills>")
	return b.String()
}

var xmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func xmlEscape(s string) string { return xmlEscaper.Replace(s) }
