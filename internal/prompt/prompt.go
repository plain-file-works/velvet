// Package prompt renders the system prompt for the terminal chat.
package prompt

import (
	_ "embed"
	"strings"
	"time"
)

//go:embed system_prompt_template.txt
var systemPromptTemplate string

// Build substitutes runtime values into the embedded system prompt template.
func Build(workingDir, platform string, date time.Time, rules string) string {
	substitutions := strings.NewReplacer("{{PLATFORM_NAME}}", platform, "{{CWD}}", workingDir, "{{CURRENT_DATE}}", date.Format("1/2/2006"), "{{IDE_NAME}}", "Terminal Shell", "{{RULES}}", rules, "{{METADATA}}", "")
	return strings.TrimSpace(substitutions.Replace(systemPromptTemplate))
}
