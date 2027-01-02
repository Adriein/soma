package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/adriein/soma/app/internal"
	_ "modernc.org/sqlite"
)

func main() {
	app := internal.NewApp()
	defer app.Close()

	if len(os.Args) < 2 {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		defer app.Modules.Workout.Close()

		app.Modules.TelegramWorker.Start(ctx)
		app.Modules.CoachWorker.Start(ctx)

		app.Logger.Info("Soma workers started")

		<-ctx.Done()
		app.Logger.Info("Shutting down Soma worker")

		return
	}

	switch os.Args[1] {
	default:
		fmt.Printf("Unknown command: %s\n", os.Args[1])
		os.Exit(1)
	}
}
