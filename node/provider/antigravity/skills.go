package antigravity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
)

const (
	maxSkillContentBytes = 16 * 1024
	maxTotalSkillsBytes  = 64 * 1024
)

// buildBoundSkillsPrompt loads Teamva-bound SKILL.md files staged under
// <configDir>/skills/<slug>/ and formats them as an authoritative instruction
// catalog appended to Antigravity's session systemPrompt.
func buildBoundSkillsPrompt(configDir string, skills []nodeprotocol.SkillPayload) string {
	if configDir == "" || len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<bound_skills>\n")
	b.WriteString("The following Teamva Skills are bound to this agent. Follow their instructions whenever applicable:\n")
	totalBytes := 0
	added := 0
	for _, skill := range skills {
		slug := strings.TrimSpace(skill.Slug)
		if slug == "" || strings.ContainsAny(slug, `/\`) || slug == "." || slug == ".." {
			continue
		}
		skillFile := filepath.Join(configDir, "skills", slug, "SKILL.md")
		raw, err := os.ReadFile(skillFile)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(skill.Name)
		if name == "" {
			name = slug
		}
		added++
		fmt.Fprintf(&b, "\n<skill slug=%q name=%q path=%q>\n", slug, name, skillFile)
		if desc := strings.TrimSpace(skill.Description); desc != "" {
			fmt.Fprintf(&b, "Description: %s\n\n", desc)
		}
		remaining := maxTotalSkillsBytes - totalBytes
		limit := maxSkillContentBytes
		if remaining < limit {
			limit = remaining
		}
		if limit <= 0 {
			fmt.Fprintf(&b, "(Content omitted due to size budget; read full instructions from %s)\n", skillFile)
		} else if len(raw) > limit {
			chunk := truncateUTF8Bytes(raw, limit)
			b.Write(chunk)
			fmt.Fprintf(&b, "\n... (truncated; read full instructions from %s)\n", skillFile)
			totalBytes += len(chunk)
		} else {
			b.Write(raw)
			if len(raw) > 0 && raw[len(raw)-1] != '\n' {
				b.WriteByte('\n')
			}
			totalBytes += len(raw)
		}
		b.WriteString("</skill>\n")
	}
	if added == 0 {
		return ""
	}
	b.WriteString("</bound_skills>")
	return b.String()
}

func truncateUTF8Bytes(raw []byte, limit int) []byte {
	if len(raw) <= limit {
		return raw
	}
	if limit <= 0 {
		return nil
	}
	for i := 0; i < utf8.UTFMax && limit > 0; i++ {
		r, width := utf8.DecodeLastRune(raw[:limit])
		if r != utf8.RuneError || width != 1 {
			break
		}
		b := raw[limit-1]
		if b < utf8.RuneSelf {
			break
		}
		limit--
		if utf8.RuneStart(b) {
			break
		}
	}
	return raw[:limit]
}
