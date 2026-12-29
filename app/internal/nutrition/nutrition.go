// Package nutrition
package nutrition

type MealType string

const (
	MealBreakfast MealType = "Breakfast"
	MealLunch     MealType = "Lunch"
	MealDinner    MealType = "Dinner"
)

type Meal struct {
	ID                 string
	Calcium            string
	Calories           string
	Carbohydrate       string
	Cholesterol        string
	DateInt            string
	Fat                string
	Fiber              string
	Description        string
	Name               string
	FoodID             string
	Iron               string
	Meal               MealType
	MonounsaturatedFat string
	NumberOfUnits      string
	PolyunsaturatedFat string
	Potassium          string
	Protein            string
	SaturatedFat       string
	ServingID          string
	Sodium             string
	Sugar              string
	VitaminA           string
	VitaminC           string
}

type SavedMealCandidate struct {
	ID          string
	Name        string
	Description string
	MealType    MealType
	Foods       []string
}
