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
	RegisterSavedMeal(ctx context.Context, creds Credentials, savedMealID string, date time.Time, mealType MealType) error
}

type NutritionTool interface {
	GetMealsFromDaysAgo(ctx context.Context, creds Credentials, days int) ([]*Meal, error)
	GetMealsOnDate(ctx context.Context, creds Credentials, date time.Time) ([]*Meal, error)
	GetSavedMeals(ctx context.Context, creds Credentials) ([]*Meal, error)
	GetSavedMealCandidates(ctx context.Context, creds Credentials) ([]*SavedMealCandidate, error)
	CopyMealFromDate(ctx context.Context, creds Credentials, date time.Time) error
	RegisterSavedMeal(ctx context.Context, creds Credentials, savedMealID string, date time.Time, mealType MealType) error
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

func (t *Tool) GetSavedMealCandidates(ctx context.Context, creds Credentials) ([]*SavedMealCandidate, error) {
	savedMeals, err := t.provider.GetSavedMeals(ctx, creds)
	if err != nil {
		return nil, eris.Wrap(err, "Error fetching saved meals")
	}

	candidates := make([]*SavedMealCandidate, 0, len(savedMeals))
	for _, savedMeal := range savedMeals {
		mealID, err := strconv.Atoi(savedMeal.ID)
		if err != nil {
			return nil, eris.Wrapf(err, "Invalid saved meal ID %q", savedMeal.ID)
		}

		foods, err := t.provider.GetFoodInSavedMeal(ctx, creds, mealID)
		if err != nil {
			return nil, eris.Wrapf(err, "Error fetching foods in saved meal %d", mealID)
		}

		foodNames := make([]string, 0, len(foods))
		for _, food := range foods {
			foodNames = append(foodNames, food.Name)
		}

		candidates = append(candidates, &SavedMealCandidate{
			ID:          savedMeal.ID,
			Name:        savedMeal.Name,
			Description: savedMeal.Description,
			MealType:    savedMeal.Meal,
			Foods:       foodNames,
		})
	}

	return candidates, nil
}

func (t *Tool) CopyMealFromDate(ctx context.Context, creds Credentials, date time.Time) error {
	if err := t.provider.CopyMealFromDate(ctx, creds, date); err != nil {
		return eris.Wrap(err, "copying meals between dates")
	}

	return nil
}

func (t *Tool) RegisterSavedMeal(ctx context.Context, creds Credentials, savedMealID string, date time.Time, mealType MealType) error {
	if err := t.provider.RegisterSavedMeal(ctx, creds, savedMealID, date, mealType); err != nil {
		return eris.Wrap(err, "registering saved meal")
	}

	return nil
}
