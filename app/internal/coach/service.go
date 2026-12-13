package coach

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/adriein/soma/app/internal/customer"
	"github.com/adriein/soma/app/internal/meal"
	"github.com/adriein/soma/app/pkg/constants"
	"github.com/adriein/soma/app/pkg/helper"
	"github.com/adriein/soma/app/pkg/prompts"
	"github.com/adriein/soma/app/pkg/vendor"
	"github.com/rotisserie/eris"
)

type ctxKey string

const (
	CoachSystemTmpl              = "coach_system"
	CoachUserTmpl                = "coach_user"
	AssessmentChunkMaxCharLength = 2000
	CtxSessionID                 ctxKey = "SessionID"
)

type CoachService interface {
	StartSession(ctx context.Context, chatID int64) error
	HandleReply(ctx context.Context, chatID int64, input string) error
	RunSession(ctx context.Context, chatID int64) error
	CancelSession(ctx context.Context, chatID int64) error
}

type Service struct {
	customerServ customer.CustomerService
	mealServ     meal.MealService
	aiServ       vendor.AI
	sessionRepo  SessionRepository
	bot          vendor.Bot
	logger       *slog.Logger
}

func NewService(
	customerServ customer.CustomerService,
	mealServ meal.MealService,
	aiServ vendor.AI,
	sessionRepo SessionRepository,
	bot vendor.Bot,
	logger *slog.Logger,
) *Service {
	return &Service{
		customerServ: customerServ,
		mealServ:     mealServ,
		aiServ:       aiServ,
		sessionRepo:  sessionRepo,
		bot:          bot,
		logger:       logger,
	}
}

func (s *Service) StartSession(ctx context.Context, chatID int64) error {
	sessionID := helper.TinyUuid()

	ctx = context.WithValue(ctx, CtxSessionID, sessionID)

	if _, err := s.customerServ.GetCustomer(ctx, chatID); err != nil {
		s.logger.Error(
			"Failed to fetch customer",
			"session_id", sessionID,
			"chat_id", chatID,
			"error", err,
		)

		errorFeedback := vendor.OutgoingMessage{
			ChatID:    chatID,
			Text:      fmt.Sprintf("*SomaBot \\#%s*\n\n❌ Error al iniciar la sesión", sessionID),
			ParseMode: vendor.TelegramMarkdownV2,
		}

		if sendErr := s.bot.SendMessage(ctx, errorFeedback); sendErr != nil {
			s.logger.Error(
				"Failed to send error feedback message",
				"session_id", sessionID,
				"chat_id", chatID,
				"error", sendErr,
			)

			return eris.Wrap(sendErr, "Send error feedback")
		}

		return eris.Wrap(err, "Fetch customer")
	}

	startingQuestion := vendor.OutgoingMessage{
		ChatID:    chatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n\n📅 Sesión iniciada\\. ¿Cuantos días quieres analizar?", sessionID),
		ParseMode: vendor.TelegramMarkdownV2,
	}

	if err := s.bot.SendMessage(ctx, startingQuestion); err != nil {
		s.logger.Error(
			"Failed to send starting question",
			"session_id", sessionID,
			"chat_id", chatID,
			"error", err,
		)

		return eris.Wrap(err, "Send error feedback")
	}

	session := &Session{
		Slug:   sessionID,
		ChatID: chatID,
		State:  StateAwaitingDays,
		Transcript: []Turn{
			{
				Role:      RoleUser,
				Text:      "/assessment",
				Timestamp: helper.Timestamp(),
			},
			{
				Role:      RoleBot,
				Text:      startingQuestion.Text,
				Timestamp: helper.Timestamp(),
			},
		},
	}

	if err := s.sessionRepo.Save(ctx, session); err != nil {
		s.logger.Error(
			"Failed to save coach session",
			"session_id", sessionID,
			"chat_id", chatID,
			"error", err,
		)

		return eris.Wrap(err, "Save coach session")
	}

	return nil
}

func (s *Service) HandleReply(ctx context.Context, chatID int64, input string) error {
	session, err := s.sessionRepo.GetActiveByChatID(ctx, chatID)
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			noSessionMsg := vendor.OutgoingMessage{
				ChatID:    chatID,
				Text:      "*SomaBot*\n\n⚠️ No tienes ninguna sesión activa\\. Usa /assessment para iniciar una\\.",
				ParseMode: vendor.TelegramMarkdownV2,
			}

			if sendErr := s.bot.SendMessage(ctx, noSessionMsg); sendErr != nil {
				s.logger.Error(
					"Failed sending domain error feedback",
					"chat_id", chatID,
					"error", err,
				)

				return eris.Wrap(sendErr, "Send no active session feedback")
			}

			return nil
		}

		s.logger.Error(
			"Failed to fetch active coach session",
			"chat_id", chatID,
			"error", err,
		)

		return eris.Wrap(err, "Get active session")
	}

	ctx = context.WithValue(ctx, CtxSessionID, session.Slug)

	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleUser,
		Text:      input,
		Timestamp: helper.Timestamp(),
	})

	switch session.State {
	case StateAwaitingDays:
		days, convErr := strconv.Atoi(strings.TrimSpace(input))
		if convErr != nil || days <= 0 {
			reply := fmt.Sprintf("*SomaBot \\#%s*\n\n🔢 Por favor, indica un número válido de días \\(mayor que 0\\)\\.", session.Slug)
			if err := s.sendBotTurn(ctx, session, reply); err != nil {
				return err
			}

			return nil
		}

		session.EvalDays = days
		session.State = StateAwaitingAction

		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n✅ Perfecto, analizaré %d días\\. Responde */run* para iniciar el análisis o *cancel* para cancelar la sesión\\.", session.Slug, days)
		if err := s.sendBotTurn(ctx, session, reply); err != nil {
			return err
		}
	default:
		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n⚠️ Estado de la sesión inconsistente\\.", session.Slug)
		if err := s.sendBotTurn(ctx, session, reply); err != nil {
			return err
		}

		return nil
	}

	if err := s.sessionRepo.Save(ctx, session); err != nil {
		s.logger.Error(
			"Failed to save coach session",
			"session_id", session.Slug,
			"chat_id", chatID,
			"error", err,
		)

		return eris.Wrap(err, "Save coach session")
	}

	return nil
}

func (s *Service) RunSession(ctx context.Context, chatID int64) error {
	session, err := s.sessionRepo.GetActiveByChatID(ctx, chatID)
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			noSessionMsg := vendor.OutgoingMessage{
				ChatID:    chatID,
				Text:      "*SomaBot*\n\n⚠️ No tienes ninguna sesión activa\\. Usa /assessment para iniciar una\\.",
				ParseMode: vendor.TelegramMarkdownV2,
			}

			if sendErr := s.bot.SendMessage(ctx, noSessionMsg); sendErr != nil {
				s.logger.Error(
					"Failed sending domain error feedback",
					"chat_id", chatID,
					"error", sendErr,
				)

				return eris.Wrap(sendErr, "Send no active session feedback")
			}

			return nil
		}

		s.logger.Error(
			"Failed to fetch active coach session",
			"chat_id", chatID,
			"error", err,
		)

		return eris.Wrap(err, "Get active session")
	}

	ctx = context.WithValue(ctx, CtxSessionID, session.Slug)

	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleUser,
		Text:      "/run",
		Timestamp: helper.Timestamp(),
	})

	switch session.State {
	case StateAwaitingAction:
		cust, err := s.customerServ.GetCustomer(ctx, chatID)
		if err != nil {
			s.logger.Error(
				"Failed to fetch customer",
				"session_id", session.Slug,
				"chat_id", chatID,
				"error", err,
			)

			errorFeedback := vendor.OutgoingMessage{
				ChatID:    chatID,
				Text:      fmt.Sprintf("*SomaBot \\#%s*\n\n❌ Error al iniciar el análisis", session.Slug),
				ParseMode: vendor.TelegramMarkdownV2,
			}

			if sendErr := s.bot.SendMessage(ctx, errorFeedback); sendErr != nil {
				s.logger.Error(
					"Failed to send error feedback message",
					"session_id", session.Slug,
					"chat_id", chatID,
					"error", sendErr,
				)

				return eris.Wrap(sendErr, "Send error feedback")
			}

			return eris.Wrap(err, "Fetch customer")
		}

		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n🔍 Iniciando el análisis\\.\\.\\.", session.Slug)
		if err := s.sendBotTurn(ctx, session, reply); err != nil {
			return err
		}

		data := AssessmentData{
			Days:    session.EvalDays,
			Profile: cust,
			Plan:    strings.TrimSpace(prompts.InitialPlan),
		}

		meals, err := s.collectMeals(ctx, &data)
		if err != nil {
			s.logger.Error(
				"Failed to collect meals",
				"session_id", session.Slug,
				"chat_id", chatID,
				"error", err,
			)

			return err
		}

		data.Diet = meals

		assessment, err := s.aiAssessment(ctx, &data)
		if err != nil {
			s.logger.Error(
				"Failed to run AI assessment",
				"session_id", session.Slug,
				"chat_id", chatID,
				"error", err,
			)

			return err
		}

		var chunks []string
		if len(assessment.Content) >= vendor.TelegramMaxMessageCharLength {
			chunks = helper.SplitMessage(assessment.Content, AssessmentChunkMaxCharLength)
		} else {
			chunks = []string{assessment.Content}
		}

		for _, chunk := range chunks {
			text := fmt.Sprintf("*SomaBot \\#%s*\n\n%s", session.Slug, chunk)

			if err := helper.ValidateMarkdownV2(text); err != nil {
				s.logger.Error(
					"Failed to validate assessment markdown",
					"session_id", session.Slug,
					"chat_id", chatID,
					"error", err,
				)

				return eris.Wrap(err, "Validate markdown")
			}

			if err := s.sendBotTurn(ctx, session, text); err != nil {
				return err
			}
		}

		session.State = StateCompleted
	default:
		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n⚠️ Estado de la sesión inconsistente\\.", session.Slug)
		if err := s.sendBotTurn(ctx, session, reply); err != nil {
			return err
		}

		return nil
	}

	if err := s.sessionRepo.Save(ctx, session); err != nil {
		s.logger.Error(
			"Failed to save coach session",
			"session_id", session.Slug,
			"chat_id", chatID,
			"error", err,
		)

		return eris.Wrap(err, "Save coach session")
	}

	return nil
}

func (s *Service) CancelSession(ctx context.Context, chatID int64) error {
	return nil
}

func (s *Service) sendBotTurn(ctx context.Context, session *Session, text string) error {
	msg := vendor.OutgoingMessage{
		ChatID:    session.ChatID,
		Text:      text,
		ParseMode: vendor.TelegramMarkdownV2,
	}

	if err := s.bot.SendMessage(ctx, msg); err != nil {
		s.logger.Error(
			"Failed to send coach message",
			"session_id", session.Slug,
			"chat_id", session.ChatID,
			"error", err,
		)

		return eris.Wrap(err, "Send coach message")
	}

	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleBot,
		Text:      text,
		Timestamp: time.Now().UTC().Unix(),
	})

	return nil
}

func (s *Service) collectMeals(ctx context.Context, data *AssessmentData) ([]*DiaryEntry, error) {
	feedback := vendor.OutgoingMessage{
		ChatID:    data.Profile.TelegramChatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n🍉 Recopilando datos de todas las comidas\\.\\.\\.", ctx.Value(CtxSessionID)),
		ParseMode: vendor.TelegramMarkdownV2,
	}

	if err := s.bot.SendMessage(ctx, feedback); err != nil {
		return nil, eris.Wrap(err, "Error sending feedback message")
	}

	loc, err := time.LoadLocation(constants.TimeLocationMadrid)
	if err != nil {
		return nil, eris.Wrap(err, "Error loading location")
	}

	now := time.Now().In(loc)

	// The fist date I've added meals is 2026-06-25
	targetDate := time.Date(2026, time.June, 25, 0, 0, 0, 0, loc)

	if data.Days > 0 {
		targetDate = now.AddDate(0, 0, -data.Days)
	}

	dur := now.Sub(targetDate)

	daysElapsed := int(dur.Hours() / 24)

	var results []*DiaryEntry

	for day := daysElapsed; day >= 0; day-- {
		meals, err := s.mealServ.Get(ctx, data.Profile, day)
		if err != nil {
			return nil, eris.Wrapf(err, "Error fetching meals in day: %d", day)
		}

		entry := &DiaryEntry{
			Date:  now.AddDate(0, 0, -day),
			Meals: meals,
		}

		results = append(results, entry)
	}

	return results, nil
}

func (s *Service) aiAssessment(ctx context.Context, data *AssessmentData) (*Assessment, error) {
	systemPrompt, err := renderPromptTemplate(CoachSystemTmpl, prompts.NutritionCoachSystemPromptTmpl, data)
	if err != nil {
		return nil, eris.Wrap(err, "Error rendering system prompt template")
	}

	userPrompt, err := renderPromptTemplate(CoachUserTmpl, prompts.NutritionCoachUserPromptTmpl, data)
	if err != nil {
		return nil, eris.Wrap(err, "Error rendering user prompt template")
	}

	feedback := vendor.OutgoingMessage{
		ChatID:    data.Profile.TelegramChatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n🤖 Estableciendo conexión con la IA\\.\\.\\.", ctx.Value(CtxSessionID)),
		ParseMode: vendor.TelegramMarkdownV2,
	}

	if err := s.bot.SendMessage(ctx, feedback); err != nil {
		return nil, eris.Wrap(err, "Error sending feedback message")
	}

	aiRes, err := s.aiServ.Coach(ctx, systemPrompt, userPrompt)
	if err != nil {
		if errors.Is(err, vendor.ErrAISpikeDemand) {
			feedback = vendor.OutgoingMessage{
				ChatID:    data.Profile.TelegramChatID,
				Text:      fmt.Sprintf("*SomaBot \\#%s*\n⏳ Modelo no disponible, porfavor intentelo luego\\.", ctx.Value(CtxSessionID)),
				ParseMode: vendor.TelegramMarkdownV2,
			}

			if err := s.bot.SendMessage(ctx, feedback); err != nil {
				return nil, eris.Wrap(err, "Error sending feedback message")
			}
		}

		return nil, eris.Wrap(err, "Assesment error calling AI")
	}

	return &Assessment{Content: formatCoachResponse(aiRes)}, nil
}

func renderPromptTemplate(name, tmplStr string, data *AssessmentData) (string, error) {
	tmpl, err := template.New(name).Parse(tmplStr)
	if err != nil {
		return "", err
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", err
	}

	return buf.String(), nil
}

func formatCoachResponse(resp *vendor.CoachResponse) string {
	var b strings.Builder

	fmt.Fprintf(&b, "*1\\. Balance de Macros y Masa Muscular*\n")
	fmt.Fprintf(&b, "• *Resumen:* %s\n", helper.EscapeText(resp.MacrosAndMuscle.ProteinAndCaloriesSummary))
	fmt.Fprintf(&b, "• *Síntesis proteica alcanzada:* %s\n", boolLabel(resp.MacrosAndMuscle.ProteinSynthesisReached))
	fmt.Fprintf(&b, "• *Justificación:* %s\n\n", helper.EscapeText(resp.MacrosAndMuscle.Justification))

	fmt.Fprintf(&b, "*2\\. Microbiota y Longevidad*\n")
	fmt.Fprintf(&b, "• *Plantas distintas:* %d\n", resp.MicrobiotaAndLongevity.DistinctPlantsCount)
	if len(resp.MicrobiotaAndLongevity.FibersAndPolyphenols) > 0 {
		fmt.Fprintf(&b, "• *Fibras y polifenoles:* %s\n", helper.EscapeText(strings.Join(resp.MicrobiotaAndLongevity.FibersAndPolyphenols, ", ")))
	}
	fmt.Fprintf(&b, "• *Ritmo circadiano e inflamación:* %s\n\n", helper.EscapeText(resp.MicrobiotaAndLongevity.CircadianAndInflammation))

	fmt.Fprintf(&b, "*3\\. Evaluación Calórica*\n")
	fmt.Fprintf(&b, "• *Objetivo diario estimado:* %d kcal\n", resp.CalorieAssessment.EstimatedDailyTargetKcal)
	fmt.Fprintf(&b, "• *Ingesta estimada:* %d kcal\n", resp.CalorieAssessment.EstimatedIntakeKcal)
	fmt.Fprintf(&b, "• *Suficiente para objetivos:* %s\n", boolLabel(resp.CalorieAssessment.SufficientForGoals))
	fmt.Fprintf(&b, "• *Ajuste:* %s\n", helper.EscapeText(resp.CalorieAssessment.AdjustmentExplanation))
	if len(resp.CalorieAssessment.FoodsToAddOrRemove) > 0 {
		fmt.Fprintf(&b, "• *Alimentos a añadir o quitar:*\n")
		for _, food := range resp.CalorieAssessment.FoodsToAddOrRemove {
			fmt.Fprintf(&b, "  \\- %s\n", helper.EscapeText(food))
		}
	}
	b.WriteString("\n")

	if len(resp.ActionPlan) > 0 {
		fmt.Fprintf(&b, "*4\\. Plan de Acción*\n")
		for _, item := range resp.ActionPlan {
			fmt.Fprintf(&b, "• *%s:* %s\n", actionTypeLabel(item.Type), helper.EscapeText(item.Recommendation))
			if justification := escapeInlineSingleLine(item.Justification); justification != "" {
				fmt.Fprintf(&b, "  _%s_\n", justification)
			}
		}
		b.WriteString("\n")
	}

	if resp.Routine != nil {
		fmt.Fprintf(&b, "*🏋️ Rutina de Entrenamiento*\n")
		fmt.Fprintf(&b, "• *Enfoque:* %s\n", helper.EscapeText(resp.Routine.Focus))
		fmt.Fprintf(&b, "• *Calentamiento:* %s\n", helper.EscapeText(resp.Routine.Warmup))
		for _, ex := range resp.Routine.Exercises {
			fmt.Fprintf(&b, "• *%s* \\(%s\\)\n", escapeInlineSingleLine(ex.Name), escapeInlineSingleLine(ex.Prescription))
			if notes := escapeInlineSingleLine(ex.Notes); notes != "" {
				fmt.Fprintf(&b, "  _%s_\n", notes)
			}
		}
		fmt.Fprintf(&b, "• *Finisher:* %s\n\n", helper.EscapeText(resp.Routine.Finisher))
	}

	fmt.Fprintf(&b, "*💬 Comentario Final*\n%s", helper.EscapeText(resp.FinalComment))

	return b.String()
}

func escapeInlineSingleLine(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	singleLine := strings.Join(strings.Fields(trimmed), " ")
	return helper.EscapeText(singleLine)
}

func boolLabel(v bool) string {
	if v {
		return "✅ Sí"
	}
	return "❌ No"
}

func actionTypeLabel(t string) string {
	switch t {
	case "remove":
		return "🗑️ Eliminar o reducir"
	case "substitute":
		return "🔄 Sustituir"
	case "add_on":
		return "➕ Añadir"
	default:
		return helper.EscapeText(t)
	}
}
