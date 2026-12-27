// Package worker
package worker

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/adriein/soma/app/internal/coach"
	"github.com/adriein/soma/app/internal/customer"
	"github.com/adriein/soma/app/pkg/transport"
	"github.com/rotisserie/eris"
)

const (
	StartWorkerCommand         = "/start"
	AuthWorkerCommand          = "/auth"
	AssessmentWorkerCommand    = "/assessment"
	RunAssessmentWorkerCommand = "/run"

	MealEatenCallbackPrefix = "meal_eaten"
	MealEatenYesAction      = "yes"
	MealEatenNoAction       = "no"
)

type Worker struct {
	logger       *slog.Logger
	telegram     transport.Bot
	ch           chan transport.TelegramUpdate
	customerServ customer.CustomerService
	coachServ    coach.CoachService
}

func New(
	customerServ customer.CustomerService,
	coachServ coach.CoachService,
	logger *slog.Logger,
	telegram transport.Bot,
) *Worker {
	ch := make(chan transport.TelegramUpdate, 20)

	return &Worker{
		logger:       logger,
		telegram:     telegram,
		customerServ: customerServ,
		coachServ:    coachServ,
		ch:           ch,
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

	default:
		err := w.handleReply(ctx, update)
		if err != nil {
			w.logger.Error(eris.ToString(err, true))
		}
	}
}

func (w *Worker) handleCallback(ctx context.Context, callback *transport.TelegramCallbackQuery) error {
	chatID := callback.Message.Chat.ID
	if chatID == 0 {
		return eris.New("callback query missing chat ID")
	}

	parts := strings.SplitN(callback.Data, ":", 3)
	if len(parts) < 2 || parts[0] != MealEatenCallbackPrefix {
		w.logger.Warn("Unknown callback data", "data", callback.Data, "chat_id", chatID)
		return nil
	}

	switch parts[1] {
	case MealEatenYesAction:
		if len(parts) < 3 || parts[2] == "" {
			return eris.New("callback query missing meal date")
		}

		mealDate, err := time.Parse(time.RFC3339, parts[2])
		if err != nil {
			return eris.Wrap(err, "parse meal date from callback data")
		}

		return w.coachServ.AutoMealRegistration(ctx, chatID, mealDate)
	case MealEatenNoAction:
		w.logger.Debug("User did not eat the meal", "chat_id", chatID)
		return nil
	default:
		w.logger.Warn("Unknown meal_eaten callback action", "action", parts[1], "chat_id", chatID)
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
