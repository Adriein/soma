// Package internal
package internal

import (
	"database/sql"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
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
	logFile  *os.File
}

func (a *App) Close() {
	if a.logFile != nil {
		_ = a.logFile.Close()
	}
}

func NewApp() *App {
	env := os.Getenv(constants.Env)

	if env != constants.Prod {
		if dotenvErr := loadDotEnv(); dotenvErr != nil {
			log.Fatal("Error loading .env file")
		}

		env = os.Getenv(constants.Env)
	}

	logger, logFile := initLogger(env)

	if err := clock.SetTimeZone("Europe/Madrid"); err != nil {
		log.Fatal(err.Error())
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

	db := database.New()

	if env != constants.Dev {
		applied, migrateErr := database.MigrateUp(db)
		if migrateErr != nil {
			log.Fatal(migrateErr.Error())
		}
		if applied > 0 {
			logger.Info("Applied database migrations", "count", applied)
		}
	}

	modules := initModules(db, logger)

	return &App{
		Database: db,
		Modules:  modules,
		Logger:   logger,
		logFile:  logFile,
	}
}

const (
	defaultLogDir = "./logs"
	logFileName   = "soma.log"
	logMaxAge     = 7 * 24 * time.Hour
)

func initLogger(env string) (*slog.Logger, *os.File) {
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
		return slog.New(slog.NewTextHandler(os.Stdout, opts)), nil
	}

	logDir := os.Getenv(constants.LogDir)
	if logDir == "" {
		logDir = defaultLogDir
	}

	logFile, err := openLogFile(logDir, logMaxAge, time.Now())
	if err != nil {
		log.Fatal(err.Error())
	}

	log.SetOutput(io.MultiWriter(os.Stderr, logFile))

	out := io.MultiWriter(os.Stdout, logFile)
	return slog.New(slog.NewJSONHandler(out, opts)), logFile
}

func loadDotEnv() error {
	if err := godotenv.Load(); err == nil {
		return nil
	}

	exePath, err := os.Executable()
	if err != nil {
		return err
	}

	return godotenv.Load(filepath.Join(filepath.Dir(exePath), ".env"))
}

func openLogFile(logDir string, maxAge time.Duration, now time.Time) (*os.File, error) {
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil, err
	}

	logPath := filepath.Join(logDir, logFileName)

	if info, err := os.Stat(logPath); err == nil {
		if now.Sub(info.ModTime()) > maxAge {
			if removeErr := os.Remove(logPath); removeErr != nil {
				return nil, removeErr
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	return os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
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
