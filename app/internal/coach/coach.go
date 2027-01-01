// Package coach
package coach

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/adriein/soma/app/internal/customer"
	"github.com/adriein/soma/app/internal/nutrition"
	"github.com/adriein/soma/app/internal/workout"
	"github.com/rotisserie/eris"
)

type State string

const (
	StateAwaitingDays             State = "awaiting_days"
	StateAwaitingWeight           State = "awaiting_weight"
	StateAwaitingAction           State = "awaiting_action" // e.g., "run" to evaluate, "cancel"
	StateRunning                  State = "running"
	StateAwaitingMealDescription  State = "awaiting_meal_description"
	StateAwaitingMealConfirmation State = "awaiting_meal_confirmation"
	StateRegisteringMeal          State = "registering_meal"
	StateCompleted                State = "completed"
	StateCancelled                State = "cancelled"
)

type Role string

const (
	RoleUser   Role = "user"
	RoleBot    Role = "bot"
	RoleSystem Role = "system"
)

type Turn struct {
	ID           int    `json:"id"`
	AssessmentID int    `json:"assessmentId"`
	Role         Role   `json:"role"` // "bot" or "user"
	Text         string `json:"text"`
	Timestamp    int64  `json:"timestamp"`
}

type Session struct {
	ID         int       `json:"id"`
	Slug       string    `json:"slug"` // tiny UUID needle, e.g. "c_94b1e2a7"
	ChatID     int64     `json:"chatId"`
	State      State     `json:"state"`
	EvalDays   int       `json:"evalDays,omitempty"`
	WeightKg   float64   `json:"weightKg,omitempty"`
	Transcript []Turn    `json:"transcript"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

func (s *Session) IsMealRegistration() bool {
	return s.State == StateAwaitingMealDescription ||
		s.State == StateAwaitingMealConfirmation ||
		s.State == StateRegisteringMeal
}

func (s *Session) MealContext() (*mealSessionContext, error) {
	for _, turn := range slices.Backward(s.Transcript) {
		if turn.Role != RoleSystem {
			continue
		}

		var mealCtx mealSessionContext
		if err := json.Unmarshal([]byte(turn.Text), &mealCtx); err != nil {
			return nil, eris.Wrap(err, "Unmarshal meal session context")
		}

		return &mealCtx, nil
	}

	return nil, eris.New("Meal session context not found in transcript")
}

type Assessment struct {
	ID      int
	Content string
	DateAdd time.Time
}

type DiaryEntry struct {
	Date  time.Time
	Meals []*nutrition.Meal
}

type AssessmentData struct {
	Days     int
	WeightKg float64
	Profile  *customer.Customer
	Diet     []*DiaryEntry
	Workouts []*workout.Workout
	Plan     string
	Sources  string
}

type MealMatcherPromptData struct {
	MealType    nutrition.MealType
	Description string
	Candidates  []*nutrition.SavedMealCandidate
}

type mealSessionContext struct {
	Date              string             `json:"date"`
	MealType          nutrition.MealType `json:"mealType"`
	SelectedMealID    string             `json:"selectedMealId,omitempty"`
	SelectedMealName  string             `json:"selectedMealName,omitempty"`
	SelectedMealFoods []*nutrition.Meal  `json:"selectedMealFoods,omitempty"`
}
