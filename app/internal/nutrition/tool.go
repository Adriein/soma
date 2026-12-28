package nutrition

import (
	"context"
	"strconv"
	"time"

	"github.com/adriein/soma/app/pkg/helper/clock"
	"github.com/rotisserie/eris"
)

type Credentials struct {
	Token    string
	Secret   string
	Verifier int
}

type Provider interface {
	GetDiaryMeals(ctx context.Context, creds Credentials, from time.Time) ([]*Meal, error)
	GetSavedMeals(ctx context.Context, creds Credentials) ([]*Meal, error)
	GetFoodInSavedMeal(ctx context.Context, creds Credentials, mealID int) ([]*Meal, error)
	CopyMealFromDate(ctx context.Context, creds Credentials, date time.Time) error
}

type NutritionTool interface {
	GetMealsFromDaysAgo(ctx context.Context, creds Credentials, days int) ([]*Meal, error)
	GetMealsOnDate(ctx context.Context, creds Credentials, date time.Time) ([]*Meal, error)
	GetSavedMeals(ctx context.Context, creds Credentials) ([]*Meal, error)
	CopyMealFromDate(ctx context.Context, creds Credentials, date time.Time) error
}

type Tool struct {
	provider Provider
}

func NewTool(
	provider Provider,
) *Tool {
	return &Tool{
		provider: provider,
	}
}

func (t *Tool) GetMealsFromDaysAgo(ctx context.Context, creds Credentials, days int) ([]*Meal, error) {
	from := clock.Now().AddDate(0, 0, -days)

	meals, err := t.provider.GetDiaryMeals(ctx, creds, from)
	if err != nil {
		return nil, eris.Wrap(err, "Error fetching meals")
	}

	return meals, nil
}

func (t *Tool) GetMealsOnDate(ctx context.Context, creds Credentials, date time.Time) ([]*Meal, error) {
	meals, err := t.provider.GetDiaryMeals(ctx, creds, date)
	if err != nil {
		return nil, eris.Wrap(err, "Error fetching meals")
	}

	return meals, nil
}

func (t *Tool) GetSavedMeals(ctx context.Context, creds Credentials) ([]*Meal, error) {
	savedMeals, err := t.provider.GetSavedMeals(ctx, creds)
	if err != nil {
		return nil, eris.Wrap(err, "Error fetching saved meals")
	}

	var meals []*Meal
	for _, savedMeal := range savedMeals {
		mealID, err := strconv.Atoi(savedMeal.ID)
		if err != nil {
			return nil, eris.Wrapf(err, "Invalid saved meal ID %q", savedMeal.ID)
		}

		foods, err := t.provider.GetFoodInSavedMeal(ctx, creds, mealID)
		if err != nil {
			return nil, eris.Wrapf(err, "Error fetching foods in saved meal %d", mealID)
		}

		for _, food := range foods {
			if food.Meal == "" {
				food.Meal = savedMeal.Meal
			}
			meals = append(meals, food)
		}
	}

	return meals, nil
}

func (t *Tool) CopyMealFromDate(ctx context.Context, creds Credentials, date time.Time) error {
	if err := t.provider.CopyMealFromDate(ctx, creds, date); err != nil {
		return eris.Wrap(err, "copying meals between dates")
	}

	return nil
}
