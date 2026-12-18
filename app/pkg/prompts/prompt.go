package prompts

import _ "embed"

//go:embed nutrition_coach_system.tmpl
var NutritionCoachSystemPromptTmpl string

//go:embed nutrition_coach_user.tmpl
var NutritionCoachUserPromptTmpl string

//go:embed training_coach_system.tmpl
var TrainingCoachSystemPromptTmpl string

//go:embed training_coach_user.tmpl
var TrainingCoachUserPromptTmpl string

//go:embed initial_plan.md
var InitialPlan string
