package coach

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/adriein/soma/app/internal/customer"
	"github.com/adriein/soma/app/internal/nutrition"
	"github.com/adriein/soma/app/internal/workout"
	"github.com/adriein/soma/app/pkg/helper"
	"github.com/adriein/soma/app/pkg/helper/clock"
	"github.com/adriein/soma/app/pkg/integrations"
	"github.com/adriein/soma/app/pkg/transport"
	"github.com/rotisserie/eris"
)

type ctxKey string

const (
	AssessmentChunkMaxCharLength        = 2000
	MaxEvalDays                         = 90
	MinWeightKg                         = 20.0
	MaxWeightKg                         = 300.0
	CtxSessionID                 ctxKey = "SessionID"
)

type CoachService interface {
	StartSession(ctx context.Context, chatID int64) error
	HandleReply(ctx context.Context, chatID int64, input string) error
	RunSession(ctx context.Context, chatID int64) error
	CancelSession(ctx context.Context, chatID int64) error
	AutoMealRegistration(ctx context.Context, chatID int64, date time.Time) error
	StartAlternativeMealRegistration(ctx context.Context, chatID int64, sourceDate time.Time, mealType nutrition.MealType) error
	ConfirmAlternativeMealRegistration(ctx context.Context, chatID int64, pendingID string, confirmed bool) error
}

type Service struct {
	customerServ  customer.CustomerService
	nutritionTool nutrition.NutritionTool
	workoutTool   workout.WorkoutTool
	aiServ        integrations.AI
	sessionRepo   SessionRepository
	bot           transport.Bot
	logger        *slog.Logger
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
	}
}

func (s *Service) HandleReply(ctx context.Context, chatID int64, input string) error {
	session, err := s.getActiveSessionOrNotify(ctx, chatID)
	if err != nil || session == nil {
		return err
	}

	ctx = context.WithValue(ctx, CtxSessionID, session.Slug)

	if session.IsMealRegistration() {
		switch session.State {
		case StateAwaitingMealDescription:
			return s.handleMealDescriptionReply(ctx, session, input)
		case StateAwaitingMealConfirmation:
			return s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
				ChatID:    chatID,
				Text:      fmt.Sprintf("*SomaBot \\#%s*\n\nPor favor, confirma o rechaza la comida propuesta usando los botones de arriba\\.", session.Slug),
				ParseMode: transport.TelegramMarkdownV2,
			})
		case StateRegisteringMeal:
			return s.bot.SendMessage(ctx, transport.TelegramOutgoingMessage{
				ChatID:    chatID,
				Text:      fmt.Sprintf("*SomaBot \\#%s*\n\n⏳ Estoy registrando tu comida, espera un momento\\.", session.Slug),
				ParseMode: transport.TelegramMarkdownV2,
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
		session.State = StateAwaitingWeight

		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n✅ Perfecto, analizaré %d días\\.\n\n⚖️ ¿Cuál es tu peso de esta semana \\(en kg\\)?", session.Slug, days)
		if err := s.sendBotTurn(ctx, session, reply); err != nil {
			return err
		}

	case StateAwaitingWeight:
		weight, ok := parseWeightKg(trimmed)
		if !ok {
			reply := fmt.Sprintf("*SomaBot \\#%s*\n\n⚖️ Por favor, indica un peso válido en kg \\(entre %.0f y %.0f, por ejemplo 69\\.5\\)\\.", session.Slug, MinWeightKg, MaxWeightKg)
			if err := s.sendBotTurn(ctx, session, reply); err != nil {
				return err
			}

			return nil
		}

		session.WeightKg = weight
		session.State = StateAwaitingAction

		formattedWeight := helper.EscapeText(strconv.FormatFloat(weight, 'f', -1, 64))
		reply := fmt.Sprintf("*SomaBot \\#%s*\n\n✅ Peso registrado \\(%s kg\\)\\. Responde */run* para iniciar el análisis o */cancel* para cancelar la sesión\\.", session.Slug, formattedWeight)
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

func (s *Service) ensureNoActiveSession(ctx context.Context, chatID int64) (bool, error) {
	active, err := s.sessionRepo.GetActiveByChatID(ctx, chatID)
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			return true, nil
		}
		return false, eris.Wrap(err, "Check active session")
	}

	msg := transport.TelegramOutgoingMessage{
		ChatID:    chatID,
		Text:      fmt.Sprintf("*SomaBot \\#%s*\n\n⚠️ Ya tienes una sesión activa\\. Usa /cancel para cerrarla antes de iniciar una nueva\\.", active.Slug),
		ParseMode: transport.TelegramMarkdownV2,
	}

	if sendErr := s.bot.SendMessage(ctx, msg); sendErr != nil {
		return false, eris.Wrap(sendErr, "Send active session warning")
	}

	return false, nil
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

func parseWeightKg(input string) (float64, bool) {
	normalized := strings.ReplaceAll(strings.TrimSpace(input), ",", ".")
	weight, err := strconv.ParseFloat(normalized, 64)
	if err != nil || math.IsNaN(weight) || math.IsInf(weight, 0) {
		return 0, false
	}

	if weight < MinWeightKg || weight > MaxWeightKg {
		return 0, false
	}

	return weight, true
}
