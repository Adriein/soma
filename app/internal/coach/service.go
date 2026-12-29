package coach

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/adriein/soma/app/internal/customer"
	"github.com/adriein/soma/app/internal/nutrition"
	"github.com/adriein/soma/app/internal/workout"
	"github.com/adriein/soma/app/pkg/helper"
	"github.com/adriein/soma/app/pkg/helper/clock"
	"github.com/adriein/soma/app/pkg/integrations"
	"github.com/adriein/soma/app/pkg/prompts"
	"github.com/adriein/soma/app/pkg/transport"
	"github.com/rotisserie/eris"
)

type ctxKey string

const (
	AssessmentChunkMaxCharLength        = 2000
	MaxEvalDays                         = 90
	PendingMealTTL                      = 1 * time.Hour
	CallbackSeenTTL                     = 24 * time.Hour
	CtxSessionID                 ctxKey = "SessionID"
)

type CoachService interface {
	StartSession(ctx context.Context, chatID int64) error
	HandleReply(ctx context.Context, chatID int64, input string) error
	RunSession(ctx context.Context, chatID int64) error
	CancelSession(ctx context.Context, chatID int64) error
	AutoMealRegistration(ctx context.Context, chatID int64, date time.Time) error
	StartAlternativeMealRegistration(ctx context.Context, chatID int64, callbackID string, sourceDate time.Time) error
	ConfirmAlternativeMealRegistration(ctx context.Context, chatID int64, callbackID string, pendingID string, confirmed bool) error
	IsDuplicateCallback(callbackID string) bool
}

type Service struct {
	customerServ  customer.CustomerService
	nutritionTool nutrition.NutritionTool
	workoutTool   workout.WorkoutTool
	aiServ        integrations.AI
	sessionRepo   SessionRepository
	bot           transport.Bot
	logger        *slog.Logger
	callbackMu    sync.Mutex
	seenCallbacks map[string]time.Time
}

func NewService(
	customerServ customer.CustomerService,
	nutritionTool nutrition.NutritionTool,
	workoutTool workout.WorkoutTool,
	aiServ integrations.AI,
	sessionRepo SessionRepository,
	bot transport.Bot,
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
		seenCallbacks: make(map[string]time.Time),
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

	startingQuestion := transport.TelegramOutgoingMessage{
		ChatID:    chatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n\n📅 Sesión iniciada\\. ¿Cuantos días quieres analizar?", sessionID),
		ParseMode: transport.TelegramMarkdownV2,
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

	if isMealSessionState(session.State) {
		if isMealSessionExpired(session, clock.Now()) {
			session.State = StateCancelled
			if saveErr := s.sessionRepo.Save(ctx, session); saveErr != nil {
				s.logger.Error(
					"Failed to expire meal registration session",
					"session_id", session.Slug,
					"chat_id", chatID,
					"error", saveErr,
				)
			}

			return s.sendNoActiveSession(ctx, chatID)
		}

		switch session.State {
		case StateAwaitingMealDescription:
			return s.handleMealDescriptionReply(ctx, session, input)
		case StateAwaitingMealConfirmation:
			return s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
				ChatID: chatID,
				Text:   "Por favor, confirma o rechaza la comida propuesta usando los botones de arriba.",
			})
		case StateRegisteringMeal:
			return s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
				ChatID: chatID,
				Text:   "⏳ Estoy registrando tu comida, espera un momento.",
			})
		}
	}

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
		if len(header)+len(assessment.Content) >= transport.TelegramMaxMessageCharLength {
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

func (s *Service) AutoMealRegistration(ctx context.Context, chatID int64, date time.Time) error {
	customer, err := s.customerServ.GetCustomer(ctx, chatID)
	if err != nil {
		return eris.Wrap(err, "Fetch customer")
	}

	creds := nutrition.Credentials{
		Token:    customer.Token,
		Secret:   customer.TokenSecret,
		Verifier: customer.TokenVerifier,
	}

	if err := s.nutritionTool.CopyMealFromDate(ctx, creds, date); err != nil {
		errMsg := transport.TelegramOutgoingMessage{
			ChatID:    chatID,
			Text:      "*SomaBot*\n\n❌ Error al copiar la comida\\. No se ha podido registrar automáticamente\\.",
			ParseMode: transport.TelegramMarkdownV2,
		}

		if sendErr := s.bot.SendMessage(ctx, errMsg); sendErr != nil {
			s.logger.Error(
				"Failed to send error feedback message",
				"chat_id", chatID,
				"error", sendErr,
			)
		}

		return eris.Wrap(err, "Copy meal from date")
	}

	return nil
}

func (s *Service) IsDuplicateCallback(callbackID string) bool {
	if callbackID == "" {
		return false
	}

	now := clock.Now()

	s.callbackMu.Lock()
	defer s.callbackMu.Unlock()

	for id, seenAt := range s.seenCallbacks {
		if now.Sub(seenAt) > CallbackSeenTTL {
			delete(s.seenCallbacks, id)
		}
	}

	if _, exists := s.seenCallbacks[callbackID]; exists {
		return true
	}

	s.seenCallbacks[callbackID] = now
	return false
}

func (s *Service) StartAlternativeMealRegistration(ctx context.Context, chatID int64, callbackID string, sourceDate time.Time) error {
	if s.IsDuplicateCallback(callbackID) {
		return nil
	}

	if err := s.cancelActiveSessionIfExists(ctx, chatID); err != nil {
		return err
	}

	sessionID := helper.TinyUuid()
	ctx = context.WithValue(ctx, CtxSessionID, sessionID)

	mealCtx := mealSessionContext{
		Date:     sourceDate.AddDate(0, 0, 7).Format(time.RFC3339),
		MealType: mealTypeForHour(sourceDate.In(clock.Location()).Hour()),
	}

	ctxBytes, err := json.Marshal(mealCtx)
	if err != nil {
		return eris.Wrap(err, "Marshal meal session context")
	}

	promptText := "¿Qué has comido? Descríbelo en un mensaje (por ejemplo: \"pollo, arroz y manzana\")."
	nowTS := clock.Timestamp()

	session := &Session{
		Slug:   sessionID,
		ChatID: chatID,
		State:  StateAwaitingMealDescription,
		Transcript: []Turn{
			{
				Role:      RoleSystem,
				Text:      string(ctxBytes),
				Timestamp: nowTS,
			},
			{
				Role:      RoleBot,
				Text:      promptText,
				Timestamp: nowTS,
			},
		},
	}

	if err := s.sessionRepo.Save(ctx, session); err != nil {
		return eris.Wrap(err, "Save meal registration session")
	}

	if err := s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
		ChatID: chatID,
		Text:   promptText,
	}); err != nil {
		session.State = StateCancelled
		if saveErr := s.sessionRepo.Save(ctx, session); saveErr != nil {
			s.logger.Error(
				"Failed to cancel meal registration session after send error",
				"session_id", session.Slug,
				"chat_id", chatID,
				"error", saveErr,
			)
		}
		return eris.Wrap(err, "Send meal description prompt")
	}

	return nil
}

func (s *Service) ConfirmAlternativeMealRegistration(ctx context.Context, chatID int64, callbackID string, pendingID string, confirmed bool) error {
	if s.IsDuplicateCallback(callbackID) {
		return nil
	}

	session, err := s.sessionRepo.GetActiveByChatID(ctx, chatID)
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			return nil
		}
		return eris.Wrap(err, "Get active session for meal confirmation")
	}

	if session.Slug != pendingID || session.State != StateAwaitingMealConfirmation {
		return nil
	}

	if isMealSessionExpired(session, clock.Now()) {
		session.State = StateCancelled

		if saveErr := s.sessionRepo.Save(ctx, session); saveErr != nil {
			s.logger.Error(
				"Failed to save expired meal confirmation session",
				"session_id", session.Slug,
				"chat_id", chatID,
				"error", saveErr,
			)

			return eris.Wrap(saveErr, "Save expired meal confirmation session")
		}

		sendErr := s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
			ChatID: chatID,
			Text:   "La confirmación ha expirado. No se ha registrado ninguna comida.",
		})

		if sendErr != nil {
			return eris.Wrap(sendErr, "Send meal confirmation expired message")
		}

		return nil
	}

	if !confirmed {
		claimed, err := s.sessionRepo.TryTransitionState(ctx, session.ID, StateAwaitingMealConfirmation, StateCancelled)
		if err != nil {
			return eris.Wrap(err, "Cancel meal confirmation session")
		}
		if !claimed {
			return nil
		}

		reply := "Entendido, no se ha registrado ninguna comida."
		session.State = StateCancelled
		session.Transcript = append(session.Transcript,
			Turn{Role: RoleUser, Text: "No", Timestamp: clock.Timestamp()},
			Turn{Role: RoleBot, Text: reply, Timestamp: clock.Timestamp()},
		)
		if err := s.sessionRepo.Save(ctx, session); err != nil {
			return eris.Wrap(err, "Save rejected meal session")
		}

		return s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
			ChatID: chatID,
			Text:   reply,
		})
	}

	claimed, err := s.sessionRepo.TryTransitionState(ctx, session.ID, StateAwaitingMealConfirmation, StateRegisteringMeal)
	if err != nil {
		return eris.Wrap(err, "Claim meal confirmation session")
	}
	if !claimed {
		return nil
	}

	session.State = StateRegisteringMeal
	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleUser,
		Text:      "Sí",
		Timestamp: clock.Timestamp(),
	})

	mealCtx, err := extractMealSessionContext(session)
	if err != nil {
		return s.failMealSession(ctx, session, "❌ Error interno al recuperar la comida seleccionada.", err)
	}

	mealDate, err := time.Parse(time.RFC3339, mealCtx.Date)
	if err != nil {
		return s.failMealSession(ctx, session, "❌ Error interno con la fecha de la comida.", eris.Wrap(err, "Parse meal session date"))
	}

	cust, err := s.customerServ.GetCustomer(ctx, chatID)
	if err != nil {
		return s.failMealSession(ctx, session, "❌ No se pudo obtener tu perfil para registrar la comida.", eris.Wrap(err, "Fetch customer for saved meal registration"))
	}

	creds := nutrition.Credentials{
		Token:    cust.Token,
		Secret:   cust.TokenSecret,
		Verifier: cust.TokenVerifier,
	}

	if err := s.nutritionTool.RegisterSavedMeal(ctx, creds, mealCtx.SelectedMealID, mealDate, mealCtx.MealType); err != nil {
		return s.failMealSession(ctx, session, "❌ Error al registrar la comida seleccionada en FatSecret.", eris.Wrap(err, "Register saved meal"))
	}

	reply := fmt.Sprintf("✅ Comida registrada: %s", mealCtx.SelectedMealName)
	session.State = StateCompleted
	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleBot,
		Text:      reply,
		Timestamp: clock.Timestamp(),
	})

	if err := s.sessionRepo.Save(ctx, session); err != nil {
		s.logger.Error(
			"Failed to save completed meal registration session",
			"session_id", session.Slug,
			"chat_id", chatID,
			"error", err,
		)
	}

	return s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
		ChatID: chatID,
		Text:   reply,
	})
}

func (s *Service) handleMealDescriptionReply(ctx context.Context, session *Session, input string) error {
	description := strings.TrimSpace(input)
	if description == "" {
		return s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
			ChatID: session.ChatID,
			Text:   "Por favor, describe qué has comido en un mensaje de texto.",
		})
	}

	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleUser,
		Text:      description,
		Timestamp: clock.Timestamp(),
	})

	mealCtx, err := extractMealSessionContext(session)
	if err != nil {
		return s.failMealSession(ctx, session, "❌ Error interno al recuperar el contexto de la comida.", err)
	}

	cust, err := s.customerServ.GetCustomer(ctx, session.ChatID)
	if err != nil {
		return s.failMealSession(ctx, session, "❌ No se pudo obtener tu perfil para buscar tus comidas guardadas.", eris.Wrap(err, "Fetch customer for saved meals"))
	}

	creds := nutrition.Credentials{
		Token:    cust.Token,
		Secret:   cust.TokenSecret,
		Verifier: cust.TokenVerifier,
	}

	candidates, err := s.nutritionTool.GetSavedMealCandidates(ctx, creds)
	if err != nil {
		return s.failMealSession(ctx, session, "❌ Error al obtener tus comidas guardadas de FatSecret.", eris.Wrap(err, "Fetch saved meal candidates"))
	}

	if len(candidates) == 0 {
		return s.endMealSessionWithMessage(ctx, session, StateCancelled, "No tienes comidas guardadas en FatSecret para poder identificar esta comida.")
	}

	sysPrompt, userPrompt, err := prompts.Render(prompts.AgentMealMatcher, MealMatcherPromptData{
		MealType:    mealCtx.MealType,
		Description: description,
		Candidates:  candidates,
	})
	if err != nil {
		return s.failMealSession(ctx, session, "❌ Error al preparar la búsqueda de tu comida.", eris.Wrap(err, "Render meal matcher prompt"))
	}

	match, err := s.aiServ.MatchSavedMeal(ctx, sysPrompt, userPrompt)
	if err != nil {
		return s.failMealSession(ctx, session, "❌ Error al analizar tu descripción. Inténtalo de nuevo más tarde.", eris.Wrap(err, "Match saved meal with AI"))
	}

	var matchedCandidate *nutrition.SavedMealCandidate
	if match.Matched && match.SavedMealID != "" {
		for _, c := range candidates {
			if c.ID == match.SavedMealID {
				matchedCandidate = c
				break
			}
		}
	}

	if matchedCandidate == nil {
		return s.endMealSessionWithMessage(ctx, session, StateCancelled, "No he podido identificar ninguna comida guardada en tu FatSecret que coincida con lo que has descrito. No se ha registrado nada.")
	}

	mealCtx.SelectedMealID = matchedCandidate.ID
	mealCtx.SelectedMealName = matchedCandidate.Name
	mealCtx.SelectedMealFoods = append([]string(nil), matchedCandidate.Foods...)

	ctxBytes, err := json.Marshal(mealCtx)
	if err != nil {
		return s.failMealSession(ctx, session, "❌ Error interno al guardar la comida seleccionada.", eris.Wrap(err, "Marshal matched meal context"))
	}

	confirmText := buildSavedMealConfirmationText(matchedCandidate, mealCtx.MealType)
	nowTS := clock.Timestamp()

	session.State = StateAwaitingMealConfirmation
	session.Transcript = append(session.Transcript,
		Turn{Role: RoleSystem, Text: string(ctxBytes), Timestamp: nowTS},
		Turn{Role: RoleBot, Text: confirmText, Timestamp: nowTS},
	)

	if err := s.sessionRepo.Save(ctx, session); err != nil {
		return eris.Wrap(err, "Save meal confirmation session")
	}

	return s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
		ChatID: session.ChatID,
		Text:   confirmText,
		ReplyMarkup: &transport.TelegramInlineKeyboardMarkup{
			InlineKeyboard: [][]transport.InlineKeyboardButton{{
				{Text: "Sí", CallbackData: fmt.Sprintf("meal_confirm:yes:%s", session.Slug)},
				{Text: "No", CallbackData: fmt.Sprintf("meal_confirm:no:%s", session.Slug)},
			}},
		},
	})
}

func (s *Service) cancelActiveSessionIfExists(ctx context.Context, chatID int64) error {
	active, err := s.sessionRepo.GetActiveByChatID(ctx, chatID)
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			return nil
		}
		return eris.Wrap(err, "Check active session")
	}

	active.State = StateCancelled
	if saveErr := s.sessionRepo.Save(ctx, active); saveErr != nil {
		s.logger.Error(
			"Failed to close previous active session",
			"session_id", active.Slug,
			"chat_id", chatID,
			"error", saveErr,
		)
	}

	return nil
}

func (s *Service) failMealSession(ctx context.Context, session *Session, userText string, err error) error {
	if endErr := s.endMealSessionWithMessage(ctx, session, StateCancelled, userText); endErr != nil {
		s.logger.Error(
			"Failed to send meal session failure feedback",
			"session_id", session.Slug,
			"chat_id", session.ChatID,
			"error", endErr,
		)
	}
	return err
}

func (s *Service) endMealSessionWithMessage(ctx context.Context, session *Session, state State, userText string) error {
	session.State = state
	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleBot,
		Text:      userText,
		Timestamp: clock.Timestamp(),
	})

	if saveErr := s.sessionRepo.Save(ctx, session); saveErr != nil {
		s.logger.Error(
			"Failed to save terminal meal session",
			"session_id", session.Slug,
			"chat_id", session.ChatID,
			"error", saveErr,
		)
	}

	return s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
		ChatID: session.ChatID,
		Text:   userText,
	})
}

func isMealSessionState(state State) bool {
	return state == StateAwaitingMealDescription ||
		state == StateAwaitingMealConfirmation ||
		state == StateRegisteringMeal
}

func isMealSessionExpired(session *Session, now time.Time) bool {
	if len(session.Transcript) > 0 {
		lastTurn := session.Transcript[len(session.Transcript)-1]
		return now.Unix()-lastTurn.Timestamp > int64(PendingMealTTL.Seconds())
	}

	return now.Sub(session.UpdatedAt) > PendingMealTTL
}

func extractMealSessionContext(session *Session) (*mealSessionContext, error) {
	for i := len(session.Transcript) - 1; i >= 0; i-- {
		if session.Transcript[i].Role != RoleSystem {
			continue
		}

		var mealCtx mealSessionContext
		if err := json.Unmarshal([]byte(session.Transcript[i].Text), &mealCtx); err != nil {
			return nil, eris.Wrap(err, "Unmarshal meal session context")
		}

		return &mealCtx, nil
	}

	return nil, eris.New("Meal session context not found in transcript")
}

func buildSavedMealConfirmationText(candidate *nutrition.SavedMealCandidate, mealType nutrition.MealType) string {
	var b strings.Builder

	fmt.Fprintf(&b, "¿Quieres registrar esta comida guardada? (%s)\n", mealTypeLabel(mealType))
	fmt.Fprintf(&b, "%s\n", candidate.Name)
	for _, food := range candidate.Foods {
		fmt.Fprintf(&b, "• %s\n", food)
	}

	return strings.TrimSpace(b.String())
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
		return nil, s.sendNoActiveSession(ctx, chatID)
	}

	s.logger.Error(
		"Failed to fetch active coach session",
		"chat_id", chatID,
		"error", err,
	)

	errMsg := transport.TelegramOutgoingMessage{
		ChatID:    chatID,
		Text:      "*SomaBot*\n\n❌ Error al recuperar la sesión activa\\.",
		ParseMode: transport.TelegramMarkdownV2,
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

func (s *Service) sendNoActiveSession(ctx context.Context, chatID int64) error {
	noSessionMsg := transport.TelegramOutgoingMessage{
		ChatID:    chatID,
		Text:      "*SomaBot*\n\n⚠️ No tienes ninguna sesión activa\\. Usa /assessment para iniciar una\\.",
		ParseMode: transport.TelegramMarkdownV2,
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

func (s *Service) notifyFailure(ctx context.Context, chatID int64, sessionID, userText, logMsg string, err error) error {
	s.logger.Error(
		logMsg,
		"session_id", sessionID,
		"chat_id", chatID,
		"error", err,
	)

	errorFeedback := transport.TelegramOutgoingMessage{
		ChatID:    chatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n\n%s", sessionID, userText),
		ParseMode: transport.TelegramMarkdownV2,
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
	msg := transport.TelegramOutgoingMessage{
		ChatID:    session.ChatID,
		Text:      text,
		ParseMode: transport.TelegramMarkdownV2,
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
	feedback := transport.TelegramOutgoingMessage{
		ChatID:    data.Profile.TelegramChatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n🍉 Usando Fatsecret tool\\.\\.\\.", sessionID),
		ParseMode: transport.TelegramMarkdownV2,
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
		meals, err := s.nutritionTool.GetMealsFromDaysAgo(ctx, creds, day)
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
	feedback := transport.TelegramOutgoingMessage{
		ChatID:    data.Profile.TelegramChatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n🏋️ Usando Hevy tool\\.\\.\\.", sessionID),
		ParseMode: transport.TelegramMarkdownV2,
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

type coordinatorInput struct {
	Profile   *customer.Customer
	Nutrition *integrations.AgentReport
	Training  *integrations.AgentReport
}

func (s *Service) aiAssessment(ctx context.Context, sessionID string, data *AssessmentData) (*Assessment, error) {
	feedback := transport.TelegramOutgoingMessage{
		ChatID:    data.Profile.TelegramChatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n🤖 Estableciendo conexión con la IA\\.\\.\\.", sessionID),
		ParseMode: transport.TelegramMarkdownV2,
	}

	if err := s.bot.SendMessage(ctx, feedback); err != nil {
		return nil, eris.Wrap(err, "Error sending feedback message")
	}

	nutritionReport, err := s.runAgent(ctx, prompts.AgentNutrition, data)
	if err != nil {
		return nil, eris.Wrap(err, "Nutrition agent failed")
	}

	trainingReport, err := s.runAgent(ctx, prompts.AgentTraining, data)
	if err != nil {
		return nil, eris.Wrap(err, "Training agent failed")
	}

	coordinatorReport, err := s.runAgent(ctx, prompts.AgentCoordinator, &coordinatorInput{
		Profile:   data.Profile,
		Nutrition: nutritionReport,
		Training:  trainingReport,
	})
	if err != nil {
		return nil, eris.Wrap(err, "Coordinator agent failed")
	}

	return &Assessment{Content: formatAgentReport("🧠 Evaluación Integral", coordinatorReport)}, nil
}

func (s *Service) runAgent(ctx context.Context, agent prompts.Agent, data any) (*integrations.AgentReport, error) {
	systemPrompt, userPrompt, err := prompts.Render(agent, data)
	if err != nil {
		return nil, eris.Wrapf(err, "Error rendering prompt templates for agent %s", agent)
	}

	report, err := s.aiServ.Ask(ctx, systemPrompt, userPrompt)
	if err != nil {
		return nil, eris.Wrapf(err, "Assessment error calling AI for agent %s", agent)
	}

	return report, nil
}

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
