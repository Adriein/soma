// Package internal
package internal

import (
	"database/sql"
	"log"
	"log/slog"
	"os"
	"time"

	"github.com/adriein/soma/app/database"
	"github.com/adriein/soma/app/internal/coach"
	"github.com/adriein/soma/app/internal/customer"
	"github.com/adriein/soma/app/internal/nutrition"
	"github.com/adriein/soma/app/internal/worker"
	"github.com/adriein/soma/app/internal/workout"
	"github.com/adriein/soma/app/pkg/constants"
	"github.com/adriein/soma/app/pkg/helper"
	"github.com/adriein/soma/app/pkg/helper/clock"
	"github.com/adriein/soma/app/pkg/integrations"
	"github.com/adriein/soma/app/pkg/transport"
	"github.com/joho/godotenv"
)

type Modules struct {
	Customer       customer.CustomerService
	TelegramWorker *worker.Worker
	CoachWorker    *coach.Worker
	Workout        workout.WorkoutTool
}

type App struct {
	Database *sql.DB
	Modules  *Modules
	Logger   *slog.Logger
}

func NewApp() *App {
	if err := clock.SetTimeZone("Europe/Madrid"); err != nil {
		log.Fatal(err.Error())
	}

	env := os.Getenv(constants.Env)

	if env != constants.Prod {
		dotenvErr := godotenv.Load()

		if dotenvErr != nil {
			log.Fatal("Error loading .env file")
		}
	}

	checker := helper.NewEnvVarChecker(
		constants.SQLitePath,
		constants.Env,
		constants.GeminiApiKey,
		constants.TelegramBotApiToken,
		constants.FatSecretClientId,
		constants.FatSecretApiKeyOauth1,
	)

	if envCheckerErr := checker.Check(); envCheckerErr != nil {
		log.Fatal(envCheckerErr.Error())
	}

	logger := initLogger(env)

	db := database.New()
	modules := initModules(db, logger)

	return &App{
		Database: db,
		Modules:  modules,
		Logger:   logger,
	}
}

func initLogger(env string) *slog.Logger {
	lvl := slog.LevelInfo

	if env != constants.Prod {
		lvl = slog.LevelDebug
	}

	opts := &slog.HandlerOptions{
		Level: lvl,
		ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.TimeKey {
				formatted := attr.Value.Time().UTC().Format(time.DateTime)

				return slog.String(slog.TimeKey, formatted)
			}

			return attr
		},
	}

	if env == constants.Dev {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}

	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}

func initModules(db *sql.DB, logger *slog.Logger) *Modules {
	telegram := transport.NewTelegramBot()
	fsAPI := integrations.NewFatSecret()
	aiAPI := integrations.NewGemini(logger)

	customerRepo := customer.NewSQLiteCustomerRepository(db)
	customerServ := customer.NewService(fsAPI, telegram, customerRepo)

	nutritionTool := nutrition.NewTool(fsAPI)
	coachWorker := coach.New(logger, customerServ, nutritionTool, telegram)

	hevyAdapter := integrations.NewHevyAdapter(integrations.DefaultHevyConfig())
	workoutTool := workout.NewTool(hevyAdapter)

	sessionRepo := coach.NewSQLiteSessionRepository(db)

	coachServ := coach.NewService(
		customerServ,
		nutritionTool,
		workoutTool,
		aiAPI,
		sessionRepo,
		telegram,
		logger,
	)

	worker := worker.New(customerServ, coachServ, logger, telegram)

	return &Modules{
		Customer:       customerServ,
		TelegramWorker: worker,
		CoachWorker:    coachWorker,
		Workout:        workoutTool,
	}
}
