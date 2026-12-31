package coach

import (
	"fmt"
	"strings"

	"github.com/adriein/soma/app/internal/nutrition"
	"github.com/adriein/soma/app/pkg/helper"
	"github.com/adriein/soma/app/pkg/integrations"
)

func formatAgentReport(title string, report *integrations.AgentReport) string {
	var b strings.Builder

	fmt.Fprintf(&b, "*%s*\n", helper.EscapeText(title))
	fmt.Fprintf(&b, "%s\n", helper.EscapeText(report.Summary))

	writeReportList(&b, "🔎 Observaciones", report.Observations)
	writeReportList(&b, "⚠️ Alertas", report.Alerts)
	writeReportList(&b, "🎯 Próximos pasos", report.Actions)

	return strings.TrimSpace(b.String())
}

func writeReportList(b *strings.Builder, heading string, items []string) {
	if len(items) == 0 {
		return
	}

	fmt.Fprintf(b, "\n*%s*\n", helper.EscapeText(heading))
	for _, item := range items {
		fmt.Fprintf(b, "• %s\n", helper.EscapeText(item))
	}
}

func buildMealPromptText(mealType nutrition.MealType, foodNames []string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "¿Has comido esta comida ahora? (%s)\n", mealTypeLabel(mealType))
	for _, name := range foodNames {
		fmt.Fprintf(&b, "• %s\n", name)
	}

	return strings.TrimSpace(b.String())
}

func buildSavedMealConfirmationText(sessionSlug string, candidate *nutrition.SavedMealCandidate, mealType nutrition.MealType) string {
	var b strings.Builder

	fmt.Fprintf(&b, "*SomaBot \\#%s*\n\n", sessionSlug)
	fmt.Fprintf(&b, "¿Quieres registrar esta comida guardada? \\(%s\\)\n", helper.EscapeText(mealTypeLabel(mealType)))
	fmt.Fprintf(&b, "*%s*\n", helper.EscapeText(candidate.Name))
	for _, food := range candidate.Foods {
		fmt.Fprintf(&b, "• %s\n", helper.EscapeText(food.Name))
	}

	return strings.TrimSpace(b.String())
}

func mealTypeLabel(mealType nutrition.MealType) string {
	switch mealType {
	case nutrition.MealBreakfast:
		return "Desayuno"
	case nutrition.MealLunch:
		return "Comida"
	case nutrition.MealDinner:
		return "Cena"
	default:
		return string(mealType)
	}
}
