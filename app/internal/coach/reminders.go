package coach

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/adriein/soma/app/internal/nutrition"
	"github.com/adriein/soma/app/pkg/helper"
	"github.com/adriein/soma/app/pkg/helper/clock"
	"github.com/adriein/soma/app/pkg/prompts"
	"github.com/adriein/soma/app/pkg/transport"
	"github.com/rotisserie/eris"
)

func (s *Service) AutoMealRegistration(ctx context.Context, chatID int64, date time.Time) error {
	cust, err := s.customerServ.GetCustomer(ctx, chatID)
	if err != nil {
		return eris.Wrap(err, "Fetch customer")
	}

	creds := nutrition.Credentials{
		Token:    cust.Token,
		Secret:   cust.TokenSecret,
		Verifier: cust.TokenVerifier,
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

func (s *Service) StartAlternativeMealRegistration(ctx context.Context, chatID int64, sourceDate time.Time, mealType nutrition.MealType) error {
	canStart, err := s.ensureNoActiveSession(ctx, chatID)
	if err != nil {
		return err
	}
	if !canStart {
		return nil
	}

	sessionID := helper.TinyUuid()
	ctx = context.WithValue(ctx, CtxSessionID, sessionID)

	mealCtx := mealSessionContext{
		Date:     sourceDate.AddDate(0, 0, 7).Format(time.RFC3339),
		MealType: mealType,
	}

	ctxBytes, err := json.Marshal(mealCtx)
	if err != nil {
		return eris.Wrap(err, "Marshal meal session context")
	}

	promptText := fmt.Sprintf("*SomaBot \\#%s*\n\n¿Qué has comido? Descríbelo en un mensaje \\(por ejemplo: \"pollo, arroz y manzana\"\\)\\.", sessionID)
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
		ChatID:    chatID,
		Text:      promptText,
		ParseMode: transport.TelegramMarkdownV2,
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

func (s *Service) ConfirmAlternativeMealRegistration(ctx context.Context, chatID int64, pendingID string, confirmed bool) error {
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

	if !confirmed {
		claimed, err := s.sessionRepo.TryTransitionState(ctx, session.ID, StateAwaitingMealConfirmation, StateCancelled)
		if err != nil {
			return eris.Wrap(err, "Cancel meal confirmation session")
		}
		if !claimed {
			return nil
		}

		reply := fmt.Sprintf("*SomaBot \\#%s*\n\nEntendido, no se ha registrado ninguna comida\\.", session.Slug)
		session.State = StateCancelled
		session.Transcript = append(session.Transcript,
			Turn{Role: RoleUser, Text: "No", Timestamp: clock.Timestamp()},
			Turn{Role: RoleBot, Text: reply, Timestamp: clock.Timestamp()},
		)
		if err := s.sessionRepo.Save(ctx, session); err != nil {
			return eris.Wrap(err, "Save rejected meal session")
		}

		return s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
			ChatID:    chatID,
			Text:      reply,
			ParseMode: transport.TelegramMarkdownV2,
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

	mealCtx, err := session.MealContext()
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

	if err := s.nutritionTool.RegisterSavedMeal(ctx, creds, mealCtx.SelectedMealFoods, mealDate); err != nil {
		return s.failMealSession(ctx, session, "❌ Error al registrar la comida seleccionada en FatSecret.", eris.Wrap(err, "Register saved meal"))
	}

	reply := fmt.Sprintf("*SomaBot \\#%s*\n\n✅ Comida registrada: %s", session.Slug, helper.EscapeText(mealCtx.SelectedMealName))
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
		ChatID:    chatID,
		Text:      reply,
		ParseMode: transport.TelegramMarkdownV2,
	})
}

func (s *Service) handleMealDescriptionReply(ctx context.Context, session *Session, input string) error {
	description := strings.TrimSpace(input)
	if description == "" {
		return s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
			ChatID:    session.ChatID,
			Text:      fmt.Sprintf("*SomaBot \\#%s*\n\nPor favor, describe qué has comido en un mensaje de texto\\.", session.Slug),
			ParseMode: transport.TelegramMarkdownV2,
		})
	}

	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleUser,
		Text:      description,
		Timestamp: clock.Timestamp(),
	})

	mealCtx, err := session.MealContext()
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

	candidates, err := s.nutritionTool.GetSavedMeals(ctx, creds)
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
	mealCtx.SelectedMealFoods = make([]*nutrition.Meal, 0, len(matchedCandidate.Foods))
	for _, food := range matchedCandidate.Foods {
		if food == nil {
			continue
		}
		foodCopy := *food
		foodCopy.Meal = mealCtx.MealType
		mealCtx.SelectedMealFoods = append(mealCtx.SelectedMealFoods, &foodCopy)
	}

	ctxBytes, err := json.Marshal(mealCtx)
	if err != nil {
		return s.failMealSession(ctx, session, "❌ Error interno al guardar la comida seleccionada.", eris.Wrap(err, "Marshal matched meal context"))
	}

	confirmText := buildSavedMealConfirmationText(session.Slug, matchedCandidate, mealCtx.MealType)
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
		ChatID:    session.ChatID,
		Text:      confirmText,
		ParseMode: transport.TelegramMarkdownV2,
		ReplyMarkup: &transport.TelegramInlineKeyboardMarkup{
			InlineKeyboard: [][]transport.InlineKeyboardButton{{
				{Text: "Sí", CallbackData: fmt.Sprintf("meal_confirm:yes:%s", session.Slug)},
				{Text: "No", CallbackData: fmt.Sprintf("meal_confirm:no:%s", session.Slug)},
			}},
		},
	})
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
	text := fmt.Sprintf("*SomaBot \\#%s*\n\n%s", session.Slug, helper.EscapeText(userText))

	session.State = state
	session.Transcript = append(session.Transcript, Turn{
		Role:      RoleBot,
		Text:      text,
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
		ChatID:    session.ChatID,
		Text:      text,
		ParseMode: transport.TelegramMarkdownV2,
	})
}
