// Package prompts
package prompts

import (
	"bytes"
	"embed"
	"fmt"
	"text/template"
)

type Agent string

const (
	AgentNutrition   Agent = "nutrition"
	AgentTraining    Agent = "training"
	AgentCoordinator Agent = "coordinator"
	AgentMealMatcher Agent = "meal_matcher"
)

//go:embed shared/*.tmpl agents/*/*.tmpl
var templatesFS embed.FS

//go:embed plans/initial_plan.md
var InitialPlan string

// Render parses the shared partials and the given agent's system/user templates
// and executes both against data.
func Render(agent Agent, data any) (systemPrompt, userPrompt string, err error) {
	tmpl, err := template.ParseFS(
		templatesFS,
		"shared/*.tmpl",
		fmt.Sprintf("agents/%s/*.tmpl", agent),
	)
	if err != nil {
		return "", "", err
	}

	var sysBuf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&sysBuf, "system", data); err != nil {
		return "", "", err
	}

	var userBuf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&userBuf, "user", data); err != nil {
		return "", "", err
	}

	return sysBuf.String(), userBuf.String(), nil
}
