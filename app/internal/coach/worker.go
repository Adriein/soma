package coach

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/adriein/soma/app/internal/customer"
	"github.com/adriein/soma/app/internal/nutrition"
	"github.com/adriein/soma/app/pkg/helper/clock"
	"github.com/adriein/soma/app/pkg/transport"
)

var cronHours = [...]int{9, 14, 22}

type Worker struct {
	logger        *slog.Logger
	customerServ  customer.CustomerService
	nutritionTool nutrition.NutritionTool
	telegram      transport.Bot
}

func New(
	logger *slog.Logger,
	customerServ customer.CustomerService,
	nutritionTool nutrition.NutritionTool,
	telegram transport.Bot,
) *Worker {
	return &Worker{
		logger:        logger,
		customerServ:  customerServ,
		nutritionTool: nutritionTool,
		telegram:      telegram,
	}
}

func (w *Worker) Start(ctx context.Context) {
	go func() {
		w.runScheduledTask(ctx, nutrition.MealBreakfast)
		/*for {
			now := clock.Now()
			next := nextRun(now)
			timer := time.NewTimer(next.Sub(now))

			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				w.runScheduledTask(ctx, mealTypeForHour(next.Hour()))
			}
		}*/
	}()
}

func mealTypeForHour(hour int) nutrition.MealType {
	switch hour {
	case 9:
		return nutrition.MealBreakfast
	case 14:
		return nutrition.MealLunch
	case 22:
		return nutrition.MealDinner
	default:
		return ""
	}
}

func nextRun(now time.Time) time.Time {
	loc := clock.Location()
	now = now.In(loc)

	for dayOffset := 0; ; dayOffset++ {
		day := now.AddDate(0, 0, dayOffset)
		for _, hour := range cronHours {
			candidate := time.Date(day.Year(), day.Month(), day.Day(), hour, 0, 0, 0, loc)
			if candidate.After(now) {
				return candidate
			}
		}
	}
}

func (w *Worker) runScheduledTask(ctx context.Context, mealType nutrition.MealType) {
	customers, err := w.customerServ.GetCustomers(ctx)
	if err != nil {
		w.logger.Error("Scheduled coach worker failed to fetch customers",
			"meal_type", mealType,
			"error", err,
		)
		return
	}

	for _, cust := range customers {
		creds := nutrition.Credentials{
			Token:    cust.Token,
			Secret:   cust.TokenSecret,
			Verifier: cust.TokenVerifier,
		}

		lastWeek := clock.Now().AddDate(0, 0, -7)

		meals, err := w.nutritionTool.GetMealsOnDate(ctx, creds, lastWeek)
		if err != nil {
			w.logger.Error("Scheduled coach worker failed to fetch customer meals",
				"chat_id", cust.TelegramChatID,
				"meal_type", mealType,
				"error", err,
			)
			continue
		}

		if len(meals) == 0 {
			payload := transport.TelegramOutgoingMessage{
				ChatID: cust.TelegramChatID,
				Text:   "No hemos encontrado ninguna comida en el diario, abortamos el registro?",
				ReplyMarkup: &transport.TelegramInlineKeyboardMarkup{
					InlineKeyboard: [][]transport.InlineKeyboardButton{{
						{Text: "Sí", CallbackData: fmt.Sprintf("meal_eaten:yes:%s:%s", mealType, lastWeek.Format(time.RFC3339))},
						{Text: "No", CallbackData: fmt.Sprintf("meal_eaten:no:%s:%s", mealType, lastWeek.Format(time.RFC3339))},
					}},
				},
			}

			if err := w.telegram.SendMessage(ctx, payload); err != nil {
				w.logger.Error("Scheduled coach worker failed to send meal prompt",
					"chat_id", cust.TelegramChatID,
					"meal_type", mealType,
					"error", err,
				)
			}

		}

		var foodNames []string
		for _, meal := range meals {
			if meal.Meal != mealType {
				continue
			}
			foodNames = append(foodNames, meal.Name)
		}

		if len(foodNames) == 0 {
			continue
		}

		payload := transport.TelegramOutgoingMessage{
			ChatID: cust.TelegramChatID,
			Text:   buildMealPromptText(mealType, foodNames),
			ReplyMarkup: &transport.TelegramInlineKeyboardMarkup{
				InlineKeyboard: [][]transport.InlineKeyboardButton{{
					{Text: "Sí", CallbackData: fmt.Sprintf("meal_eaten:yes:%s:%s", mealType, lastWeek.Format(time.RFC3339))},
					{Text: "No", CallbackData: fmt.Sprintf("meal_eaten:no:%s:%s", mealType, lastWeek.Format(time.RFC3339))},
				}},
			},
		}

		if err := w.telegram.SendMessage(ctx, payload); err != nil {
			w.logger.Error("Scheduled coach worker failed to send meal prompt",
				"chat_id", cust.TelegramChatID,
				"meal_type", mealType,
				"error", err,
			)
		}
	}
}
