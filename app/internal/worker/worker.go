// Package worker
package worker

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/adriein/soma/app/internal/coach"
	"github.com/adriein/soma/app/internal/customer"
	"github.com/adriein/soma/app/internal/nutrition"
	"github.com/adriein/soma/app/pkg/helper/clock"
	"github.com/adriein/soma/app/pkg/transport"
	"github.com/rotisserie/eris"
)

const (
	StartWorkerCommand         = "/start"
	AuthWorkerCommand          = "/auth"
	AssessmentWorkerCommand    = "/assessment"
	RunAssessmentWorkerCommand = "/run"
	CancelWorkerCommand        = "/cancel"

	MealEatenCallbackPrefix   = "meal_eaten"
	MealConfirmCallbackPrefix = "meal_confirm"
	MealEatenYesAction        = "yes"
	MealEatenNoAction         = "no"

	CallbackSeenTTL = 24 * time.Hour
)

type Worker struct {
	logger        *slog.Logger
	telegram      transport.Bot
	ch            chan transport.TelegramUpdate
	customerServ  customer.CustomerService
	coachServ     coach.CoachService
	callbackMu    sync.Mutex
	seenCallbacks map[string]time.Time
}

func New(
	customerServ customer.CustomerService,
	coachServ coach.CoachService,
	logger *slog.Logger,
	telegram transport.Bot,
) *Worker {
	ch := make(chan transport.TelegramUpdate, 20)

	return &Worker{
		logger:        logger,
		telegram:      telegram,
		customerServ:  customerServ,
		coachServ:     coachServ,
		ch:            ch,
		seenCallbacks: make(map[string]time.Time),
	}
}

func (w *Worker) Start(ctx context.Context) {
	go w.Dispatch(ctx, w.ch)

	go w.telegram.Poll(ctx, w.ch)
}

func (w *Worker) Dispatch(ctx context.Context, ch <-chan transport.TelegramUpdate) {
	for {
		select {
		case <-ctx.Done():
			return

		case update, ok := <-ch:
			if !ok {
				w.logger.Info("Channel closed. Exiting dispatcher loop.")
				return
			}

			w.handleUpdate(ctx, update)
		}
	}
}

func (w *Worker) handleUpdate(ctx context.Context, update transport.TelegramUpdate) {
	w.logger.Debug(fmt.Sprintf("Dispatched update: %+v", update))

	if update.CallbackQuery != nil {
		if err := w.handleCallback(ctx, update.CallbackQuery); err != nil {
			w.logger.Error(eris.ToString(err, true))
		}
		return
	}

	args := strings.Fields(update.Message.Text)

	if len(args) == 0 {
		w.logger.Error("No command provided")

		return
	}

	command := args[0]

	switch command {
	case StartWorkerCommand:
		err := w.handleConnect(ctx, update)
		if err != nil {
			w.logger.Error("Failed connection", "error_details", eris.ToJSON(err, true))
		}
	case AuthWorkerCommand:
		err := w.handleExchangeToken(ctx, update, args)
		if err != nil {
			w.logger.Error(eris.ToString(err, true))
		}
	case AssessmentWorkerCommand:
		err := w.handleAssessment(ctx, update, args)
		if err != nil {
			w.logger.Error(eris.ToString(err, true))
		}
	case RunAssessmentWorkerCommand:
		err := w.handleRun(ctx, update, args)
		if err != nil {
			w.logger.Error(eris.ToString(err, true))
		}
	case CancelWorkerCommand:
		err := w.handleCancel(ctx, update, args)
		if err != nil {
			w.logger.Error(eris.ToString(err, true))
		}

	default:
		err := w.handleReply(ctx, update)
		if err != nil {
			w.logger.Error(eris.ToString(err, true))
		}
	}
}

func (w *Worker) handleCallback(ctx context.Context, callback *transport.TelegramCallbackQuery) error {
	if err := w.telegram.AnswerCallbackQuery(ctx, callback.ID, ""); err != nil {
		w.logger.Warn("Failed to answer callback query", "callback_id", callback.ID, "error", err)
	}

	if w.isDuplicateCallback(callback.ID) {
		return nil
	}

	chatID := callback.Message.Chat.ID
	if chatID == 0 {
		return eris.New("callback query missing chat ID")
	}

	parts := strings.SplitN(callback.Data, ":", 3)
	if len(parts) < 2 {
		w.logger.Warn("Unknown callback data", "data", callback.Data, "chat_id", chatID)
		return nil
	}

	switch parts[0] {
	case MealEatenCallbackPrefix:
		return w.handleMealEatenCallback(ctx, chatID, parts)
	case MealConfirmCallbackPrefix:
		return w.handleMealConfirmCallback(ctx, chatID, parts)
	default:
		w.logger.Warn("Unknown callback prefix", "data", callback.Data, "chat_id", chatID)
		return nil
	}
}

func (w *Worker) isDuplicateCallback(callbackID string) bool {
	if callbackID == "" {
		return false
	}

	now := clock.Now()

	w.callbackMu.Lock()
	defer w.callbackMu.Unlock()

	for id, seenAt := range w.seenCallbacks {
		if now.Sub(seenAt) > CallbackSeenTTL {
			delete(w.seenCallbacks, id)
		}
	}

	if _, exists := w.seenCallbacks[callbackID]; exists {
		return true
	}

	w.seenCallbacks[callbackID] = now
	return false
}

func (w *Worker) handleMealEatenCallback(ctx context.Context, chatID int64, parts []string) error {
	if len(parts) < 3 || parts[2] == "" {
		return eris.New("callback query missing meal type and date")
	}

	payload := strings.SplitN(parts[2], ":", 2)
	if len(payload) < 2 || payload[0] == "" || payload[1] == "" {
		return eris.New("callback query missing meal type or date")
	}

	mealType := nutrition.MealType(payload[0])

	mealDate, err := time.Parse(time.RFC3339, payload[1])
	if err != nil {
		return eris.Wrap(err, "parse meal date from callback data")
	}

	switch parts[1] {
	case MealEatenYesAction:
		return w.coachServ.AutoMealRegistration(ctx, chatID, mealDate)
	case MealEatenNoAction:
		return w.coachServ.StartAlternativeMealRegistration(ctx, chatID, mealDate, mealType)
	default:
		w.logger.Warn("Unknown meal_eaten callback action", "action", parts[1], "chat_id", chatID)
		return nil
	}
}

func (w *Worker) handleMealConfirmCallback(ctx context.Context, chatID int64, parts []string) error {
	if len(parts) < 3 || parts[2] == "" {
		return eris.New("callback query missing pending meal ID")
	}

	pendingID := parts[2]

	switch parts[1] {
	case MealEatenYesAction:
		return w.coachServ.ConfirmAlternativeMealRegistration(ctx, chatID, pendingID, true)
	case MealEatenNoAction:
		return w.coachServ.ConfirmAlternativeMealRegistration(ctx, chatID, pendingID, false)
	default:
		w.logger.Warn("Unknown meal_confirm callback action", "action", parts[1], "chat_id", chatID)
		return nil
	}
}

func (w *Worker) handleConnect(ctx context.Context, update transport.TelegramUpdate) error {
	return w.customerServ.ConnectNutritionApp(ctx, update.Message.Chat.ID, update.Message.From.FirstName)
}

func (w *Worker) handleExchangeToken(ctx context.Context, update transport.TelegramUpdate, args []string) error {
	verificator := args[1]

	return w.customerServ.ExchangeToken(ctx, update.Message.Chat.ID, verificator)
}

func (w *Worker) handleAssessment(ctx context.Context, update transport.TelegramUpdate, args []string) error {
	if len(args) == 1 {
		return w.coachServ.StartSession(ctx, update.Message.Chat.ID)
	}

	return nil
}

func (w *Worker) handleReply(ctx context.Context, update transport.TelegramUpdate) error {
	return w.coachServ.HandleReply(ctx, update.Message.Chat.ID, update.Message.Text)
}

func (w *Worker) handleRun(ctx context.Context, update transport.TelegramUpdate, args []string) error {
	if len(args) == 1 {
		return w.coachServ.RunSession(ctx, update.Message.Chat.ID)
	}

	return nil
}

func (w *Worker) handleCancel(ctx context.Context, update transport.TelegramUpdate, args []string) error {
	if len(args) == 1 {
		return w.coachServ.CancelSession(ctx, update.Message.Chat.ID)
	}

	return nil
}
