// Package coach
package coach

import (
	"time"

	"github.com/adriein/soma/app/internal/customer"
	"github.com/adriein/soma/app/internal/nutrition"
	"github.com/adriein/soma/app/internal/workout"
)

type State string

const (
	StateAwaitingDays             State = "awaiting_days"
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
	Transcript []Turn    `json:"transcript"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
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
	SelectedMealFoods []string           `json:"selectedMealFoods,omitempty"`
}
