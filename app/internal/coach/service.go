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

	"github.com/adriein/soma/app/internal/customer"
	"github.com/adriein/soma/app/internal/nutrition"
	"github.com/adriein/soma/app/internal/workout"
	"github.com/adriein/soma/app/pkg/helper"
	"github.com/adriein/soma/app/pkg/helper/clock"
	"github.com/adriein/soma/app/pkg/integrations"
	"github.com/adriein/soma/app/pkg/prompts"
	"github.com/rotisserie/eris"
)

type ctxKey string

const (
	CoachSystemTmpl                     = "coach_system"
	CoachUserTmpl                       = "coach_user"
	AssessmentChunkMaxCharLength        = 2000
	MaxEvalDays                         = 90
	CtxSessionID                 ctxKey = "SessionID"
)

type CoachService interface {
	StartSession(ctx context.Context, chatID int64) error
	HandleReply(ctx context.Context, chatID int64, input string) error
	RunSession(ctx context.Context, chatID int64) error
	CancelSession(ctx context.Context, chatID int64) error
}

type Service struct {
	customerServ  customer.CustomerService
	nutritionTool nutrition.NutritionTool
	workoutTool   workout.WorkoutTool
	aiServ        integrations.AI
	sessionRepo   SessionRepository
	bot           integrations.Bot
	logger        *slog.Logger
}

func NewService(
	customerServ customer.CustomerService,
	nutritionTool nutrition.NutritionTool,
	workoutTool workout.WorkoutTool,
	aiServ integrations.AI,
	sessionRepo SessionRepository,
	bot integrations.Bot,
	logger *slog.Logger,
) *Service {
	return &Service{
		customerServ:  customerServ,
		nutritionTool: nutritionTool,
		workoutTool:   workoutTool,
		aiServ:        aiServ,
		sessionRepo:   sessionRepo,
		bot:           bot,
		logger:        logger,
	}
}

func (s *Service) StartSession(ctx context.Context, chatID int64) error {
	sessionID := helper.TinyUuid()

	ctx = context.WithValue(ctx, CtxSessionID, sessionID)

	if active, err := s.sessionRepo.GetActiveByChatID(ctx, chatID); err != nil {
		if !errors.Is(err, ErrSessionNotFound) {
			return s.notifyFailure(
				ctx,
				chatID,
				sessionID,
				"❌ Error al iniciar la sesión\\.",
				"Failed to check active coach session",
				eris.Wrap(err, "Check active session"),
			)
		}
	} else {
		active.State = StateCancelled
		if saveErr := s.sessionRepo.Save(ctx, active); saveErr != nil {
			s.logger.Error(
				"Failed to close previous active session",
				"session_id", active.Slug,
				"chat_id", chatID,
				"error", saveErr,
			)
		}
	}

	if _, err := s.customerServ.GetCustomer(ctx, chatID); err != nil {
		return s.notifyFailure(
			ctx,
			chatID,
			sessionID,
			"❌ Error al iniciar la sesión\\.",
			"Failed to fetch customer",
			eris.Wrap(err, "Fetch customer"),
		)
	}

	startingQuestion := integrations.OutgoingMessage{
		ChatID:    chatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n\n📅 Sesión iniciada\\. ¿Cuantos días quieres analizar?", sessionID),
		ParseMode: integrations.TelegramMarkdownV2,
	}

	session := &Session{
		Slug:   sessionID,
		ChatID: chatID,
		State:  StateAwaitingDays,
		Transcript: []Turn{
			{
				Role:      RoleUser,
				Text:      "/assessment",
				Timestamp: clock.Timestamp(),
			},
			{
				Role:      RoleBot,
				Text:      startingQuestion.Text,
				Timestamp: clock.Timestamp(),
			},
		},
	}

	if err := s.sessionRepo.Save(ctx, session); err != nil {
		return s.notifyFailure(
			ctx,
			chatID,
			sessionID,
			"❌ Error al guardar la sesión\\.",
			"Failed to save coach session",
			eris.Wrap(err, "Save coach session"),
		)
	}

	if err := s.bot.SendMessage(ctx, startingQuestion); err != nil {
		s.logger.Error(
			"Failed to send starting question",
			"session_id", sessionID,
			"chat_id", chatID,
			"error", err,
		)

		return eris.Wrap(err, "Send starting question")
	}

	return nil
}

func (s *Service) HandleReply(ctx context.Context, chatID int64, input string) error {
	session, err := s.getActiveSessionOrNotify(ctx, chatID)
	if err != nil || session == nil {
		return err
	}

	ctx = context.WithValue(ctx, CtxSessionID, session.Slug)

	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleUser,
		Text:      input,
		Timestamp: clock.Timestamp(),
	})

	trimmed := strings.TrimSpace(input)

	switch session.State {
	case StateAwaitingDays:
		days, convErr := strconv.Atoi(trimmed)
		if convErr != nil || days <= 0 || days > MaxEvalDays {
			reply := fmt.Sprintf("*SomaBot \\#%s*\n\n🔢 Por favor, indica un número válido de días \\(entre 1 y %d\\)\\.", session.Slug, MaxEvalDays)
			if err := s.sendBotTurn(ctx, session, reply); err != nil {
				return err
			}

			return nil
		}

		session.EvalDays = days
		session.State = StateAwaitingAction

		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n✅ Perfecto, analizaré %d días\\. Responde */run* para iniciar el análisis o */cancel* para cancelar la sesión\\.", session.Slug, days)
		if err := s.sendBotTurn(ctx, session, reply); err != nil {
			return err
		}

	case StateRunning:
		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n⏳ Ya hay un análisis en curso\\. Espera a que termine\\.", session.Slug)
		if err := s.sendBotTurn(ctx, session, reply); err != nil {
			return err
		}
	default:
		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n⚠️ Estado de la sesión inconsistente\\.", session.Slug)
		if err := s.sendBotTurn(ctx, session, reply); err != nil {
			return err
		}
	}

	if err := s.sessionRepo.Save(ctx, session); err != nil {
		return s.notifyFailure(
			ctx,
			chatID,
			session.Slug,
			"❌ Error al guardar la sesión\\.",
			"Failed to save coach session",
			eris.Wrap(err, "Save coach session"),
		)
	}

	return nil
}

func (s *Service) RunSession(ctx context.Context, chatID int64) error {
	session, err := s.getActiveSessionOrNotify(ctx, chatID)
	if err != nil || session == nil {
		return err
	}

	ctx = context.WithValue(ctx, CtxSessionID, session.Slug)

	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleUser,
		Text:      "/run",
		Timestamp: clock.Timestamp(),
	})

	switch session.State {
	case StateRunning:
		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n⏳ El análisis ya está en curso\\. Espera a que termine\\.", session.Slug)
		if err := s.sendBotTurn(ctx, session, reply); err != nil {
			return err
		}
	case StateAwaitingAction:
		cust, err := s.customerServ.GetCustomer(ctx, chatID)
		if err != nil {
			return s.notifyFailure(
				ctx,
				chatID,
				session.Slug,
				"❌ Error obteniendo el perfil\\.",
				"Failed to fetch customer",
				eris.Wrap(err, "Fetch customer"),
			)
		}

		session.State = StateRunning

		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n🔍 Iniciando el análisis\\.\\.\\.", session.Slug)
		if err := s.sendBotTurn(ctx, session, reply); err != nil {
			return err
		}

		if err := s.sessionRepo.Save(ctx, session); err != nil {
			return s.notifyFailure(
				ctx,
				chatID,
				session.Slug,
				"❌ Error al iniciar el análisis\\.",
				"Failed to save running coach session",
				eris.Wrap(err, "Save running coach session"),
			)
		}

		data := AssessmentData{
			Days:    session.EvalDays,
			Profile: cust,
			Plan:    strings.TrimSpace(prompts.InitialPlan),
		}

		meals, err := s.collectMeals(ctx, session.Slug, &data)
		if err != nil {
			s.revertSessionToAwaitingAction(ctx, session)
			return s.notifyFailure(
				ctx,
				chatID,
				session.Slug,
				"❌ Error al obtener las comidas de FatSecret\\. Inténtalo de nuevo más tarde\\.",
				"Failed to collect meals",
				err,
			)
		}

		data.Diet = meals

		workouts, err := s.collectWorkouts(ctx, session.Slug, &data)
		if err != nil {
			s.revertSessionToAwaitingAction(ctx, session)
			return s.notifyFailure(
				ctx,
				chatID,
				session.Slug,
				"❌ Error al obtener los entrenamientos de Hevy\\. Inténtalo de nuevo más tarde\\.",
				"Failed to collect workouts",
				err,
			)
		}

		data.Workouts = workouts

		assessment, err := s.aiAssessment(ctx, session.Slug, &data)
		if err != nil {
			s.revertSessionToAwaitingAction(ctx, session)

			userMsg := "❌ Error al generar el análisis con la IA\\. Inténtalo de nuevo más tarde\\."
			if errors.Is(err, integrations.ErrAISpikeDemand) {
				userMsg = "⏳ Modelo no disponible, por favor inténtalo luego\\."
			}

			return s.notifyFailure(
				ctx,
				chatID,
				session.Slug,
				userMsg,
				"Failed to run AI assessment",
				err,
			)
		}

		header := fmt.Sprintf("*SomaBot \\#%s*\n\n", session.Slug)

		var chunks []string
		if len(header)+len(assessment.Content) >= integrations.TelegramMaxMessageCharLength {
			chunks = helper.SplitMessage(assessment.Content, AssessmentChunkMaxCharLength)
		} else {
			chunks = []string{assessment.Content}
		}

		for _, chunk := range chunks {
			text := header + chunk

			if err := helper.ValidateMarkdownV2(text); err != nil {
				s.revertSessionToAwaitingAction(ctx, session)
				return s.notifyFailure(
					ctx,
					chatID,
					session.Slug,
					"❌ Error al formatear la respuesta del análisis\\.",
					"Failed to validate assessment markdown",
					eris.Wrap(err, "Validate markdown"),
				)
			}

			if err := s.sendBotTurn(ctx, session, text); err != nil {
				s.revertSessionToAwaitingAction(ctx, session)
				return s.notifyFailure(
					ctx,
					chatID,
					session.Slug,
					"❌ Error al enviar el análisis\\.",
					"Failed to send assessment chunk",
					err,
				)
			}
		}

		session.State = StateCompleted
	default:
		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n⚠️ Estado de la sesión inconsistente\\.", session.Slug)
		if err := s.sendBotTurn(ctx, session, reply); err != nil {
			return err
		}
	}

	if err := s.sessionRepo.Save(ctx, session); err != nil {
		return s.notifyFailure(
			ctx,
			chatID,
			session.Slug,
			"❌ Error al guardar la sesión\\.",
			"Failed to save coach session",
			eris.Wrap(err, "Save coach session"),
		)
	}

	return nil
}

func (s *Service) CancelSession(ctx context.Context, chatID int64) error {
	session, err := s.getActiveSessionOrNotify(ctx, chatID)
	if err != nil || session == nil {
		return err
	}

	ctx = context.WithValue(ctx, CtxSessionID, session.Slug)

	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleUser,
		Text:      "/cancel",
		Timestamp: clock.Timestamp(),
	})

	return s.cancelSession(ctx, session)
}

func (s *Service) cancelSession(ctx context.Context, session *Session) error {
	session.State = StateCancelled

	reply := fmt.Sprintf("*SomaBot \\#%s*\n\n🛑 Sesión cancelada\\.", session.Slug)
	if err := s.sendBotTurn(ctx, session, reply); err != nil {
		return err
	}

	if err := s.sessionRepo.Save(ctx, session); err != nil {
		return s.notifyFailure(
			ctx,
			session.ChatID,
			session.Slug,
			"❌ Error al cancelar la sesión\\.",
			"Failed to save cancelled coach session",
			eris.Wrap(err, "Save cancelled coach session"),
		)
	}

	return nil
}

func (s *Service) getActiveSessionOrNotify(ctx context.Context, chatID int64) (*Session, error) {
	session, err := s.sessionRepo.GetActiveByChatID(ctx, chatID)
	if err == nil {
		return session, nil
	}

	if errors.Is(err, ErrSessionNotFound) {
		noSessionMsg := integrations.OutgoingMessage{
			ChatID:    chatID,
			Text:      "*SomaBot*\n\n⚠️ No tienes ninguna sesión activa\\. Usa /assessment para iniciar una\\.",
			ParseMode: integrations.TelegramMarkdownV2,
		}

		if sendErr := s.bot.SendMessage(ctx, noSessionMsg); sendErr != nil {
			s.logger.Error(
				"Failed sending domain error feedback",
				"chat_id", chatID,
				"error", sendErr,
			)

			return nil, eris.Wrap(sendErr, "Send no active session feedback")
		}

		return nil, nil
	}

	s.logger.Error(
		"Failed to fetch active coach session",
		"chat_id", chatID,
		"error", err,
	)

	errMsg := integrations.OutgoingMessage{
		ChatID:    chatID,
		Text:      "*SomaBot*\n\n❌ Error al recuperar la sesión activa\\.",
		ParseMode: integrations.TelegramMarkdownV2,
	}
	if sendErr := s.bot.SendMessage(ctx, errMsg); sendErr != nil {
		s.logger.Error(
			"Failed to send active session error feedback",
			"chat_id", chatID,
			"error", sendErr,
		)
	}

	return nil, eris.Wrap(err, "Get active session")
}

func (s *Service) notifyFailure(ctx context.Context, chatID int64, sessionID, userText, logMsg string, err error) error {
	s.logger.Error(
		logMsg,
		"session_id", sessionID,
		"chat_id", chatID,
		"error", err,
	)

	errorFeedback := integrations.OutgoingMessage{
		ChatID:    chatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n\n%s", sessionID, userText),
		ParseMode: integrations.TelegramMarkdownV2,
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

	return err
}

func (s *Service) revertSessionToAwaitingAction(ctx context.Context, session *Session) {
	session.State = StateAwaitingAction
	if err := s.sessionRepo.Save(ctx, session); err != nil {
		s.logger.Error(
			"Failed to revert session state",
			"session_id", session.Slug,
			"chat_id", session.ChatID,
			"error", err,
		)
	}
}

func (s *Service) sendBotTurn(ctx context.Context, session *Session, text string) error {
	msg := integrations.OutgoingMessage{
		ChatID:    session.ChatID,
		Text:      text,
		ParseMode: integrations.TelegramMarkdownV2,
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
		Timestamp: clock.Timestamp(),
	})

	return nil
}

func (s *Service) collectMeals(ctx context.Context, sessionID string, data *AssessmentData) ([]*DiaryEntry, error) {
	feedback := integrations.OutgoingMessage{
		ChatID:    data.Profile.TelegramChatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n🍉 Usando Fatsecret tool\\.\\.\\.", sessionID),
		ParseMode: integrations.TelegramMarkdownV2,
	}

	if err := s.bot.SendMessage(ctx, feedback); err != nil {
		return nil, eris.Wrap(err, "Error sending feedback message")
	}

	now := clock.Now()
	creds := nutrition.Credentials{
		Token:    data.Profile.Token,
		Secret:   data.Profile.TokenSecret,
		Verifier: data.Profile.TokenVerifier,
	}

	results := make([]*DiaryEntry, 0, data.Days)

	for day := data.Days - 1; day >= 0; day-- {
		meals, err := s.nutritionTool.Get(ctx, creds, day)
		if err != nil {
			return nil, eris.Wrapf(err, "Error fetching meals in day: %d", day)
		}

		results = append(results, &DiaryEntry{
			Date:  now.AddDate(0, 0, -day),
			Meals: meals,
		})
	}

	return results, nil
}

func (s *Service) collectWorkouts(ctx context.Context, sessionID string, data *AssessmentData) ([]*workout.Workout, error) {
	feedback := integrations.OutgoingMessage{
		ChatID:    data.Profile.TelegramChatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n🏋️ Usando Hevy tool\\.\\.\\.", sessionID),
		ParseMode: integrations.TelegramMarkdownV2,
	}

	if err := s.bot.SendMessage(ctx, feedback); err != nil {
		return nil, eris.Wrap(err, "Error sending feedback message")
	}

	workouts, err := s.workoutTool.Get(ctx, data.Days)
	if err != nil {
		return nil, eris.Wrap(err, "Error using hevy tool")
	}

	return workouts, nil
}

func (s *Service) aiAssessment(ctx context.Context, sessionID string, data *AssessmentData) (*Assessment, error) {
	systemPrompt, err := renderPromptTemplate(CoachSystemTmpl, prompts.NutritionCoachSystemPromptTmpl, data)
	if err != nil {
		return nil, eris.Wrap(err, "Error rendering system prompt template")
	}

	userPrompt, err := renderPromptTemplate(CoachUserTmpl, prompts.NutritionCoachUserPromptTmpl, data)
	if err != nil {
		return nil, eris.Wrap(err, "Error rendering user prompt template")
	}

	feedback := integrations.OutgoingMessage{
		ChatID:    data.Profile.TelegramChatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n🤖 Estableciendo conexión con la IA\\.\\.\\.", sessionID),
		ParseMode: integrations.TelegramMarkdownV2,
	}

	if err := s.bot.SendMessage(ctx, feedback); err != nil {
		return nil, eris.Wrap(err, "Error sending feedback message")
	}

	aiRes, err := s.aiServ.Coach(ctx, systemPrompt, userPrompt)
	if err != nil {
		return nil, eris.Wrap(err, "Assessment error calling AI")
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

func formatCoachResponse(resp *integrations.CoachResponse) string {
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
