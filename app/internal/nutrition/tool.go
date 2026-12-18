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
	GetMeals(ctx context.Context, creds Credentials, from time.Time) ([]*Meal, error)
}

type NutritionTool interface {
	Get(ctx context.Context, creds Credentials, days int) ([]*Meal, error)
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

func (t *Tool) Get(ctx context.Context, creds Credentials, days int) ([]*Meal, error) {
	from := clock.Now().AddDate(0, 0, -days)

	meals, err := t.provider.GetMeals(ctx, creds, from)

	if err != nil {
		return nil, eris.Wrap(err, "Error fetching meals")
	}

	return meals, nil
}
