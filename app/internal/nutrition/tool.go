package nutrition

import (
	"context"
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
	GetSavedMeals(ctx context.Context, creds Credentials, from time.Time) ([]*Meal, error)
	GetFoodInSavedMeal(ctx context.Context, creds Credentials, mealID int) ([]*Meal, error)
	CopyMealFromDate(ctx context.Context, creds Credentials, date time.Time) error
}

type NutritionTool interface {
	GetMealsFromDaysAgo(ctx context.Context, creds Credentials, days int) ([]*Meal, error)
	GetMealsOnDate(ctx context.Context, creds Credentials, date time.Time) ([]*Meal, error)
	GetSavedMeals(ctx context.Context, creds Credentials, from time.Time) ([]*Meal, error)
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

func (t *Tool) GetSavedMeals(ctx context.Context, creds Credentials, from time.Time) ([]*Meal, error) {
	return nil, nil
}

func (t *Tool) CopyMealFromDate(ctx context.Context, creds Credentials, date time.Time) error {
	if err := t.provider.CopyMealFromDate(ctx, creds, date); err != nil {
		return eris.Wrap(err, "copying meals between dates")
	}

	return nil
}
