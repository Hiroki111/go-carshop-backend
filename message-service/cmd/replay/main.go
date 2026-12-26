package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/config"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkareplay"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/replay"
	"github.com/joho/godotenv"
)

func main() {
	_ = godotenv.Load()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.LookupEnv, os.Stdout); err != nil {
		log.Fatal(err)
	}
	log.Println("message-service replay finished")
}

func run(ctx context.Context, lookup func(string) (string, bool), out io.Writer) error {
	cfg, err := config.LoadReplay(lookup)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	log.Printf("starting with config: %v", cfg)

	src, err := kafkareplay.NewSource(cfg.KafkaBrokers, cfg.ReplayGroup, cfg.DeadLetterTopic)
	if err != nil {
		return fmt.Errorf("create kafka source for replay: %w", err)
	}
	defer src.Close()

	publisher, err := kafkareplay.NewPublisher(cfg.KafkaBrokers, cfg.OrdersTopic)
	if err != nil {
		return fmt.Errorf("create kafka publisher for replay: %w", err)
	}
	defer publisher.Close()

	n, err := replay.Run(ctx, src, publisher)
	if err != nil {
		return fmt.Errorf("replay stopped after %d dead letters: %w", n, err)
	}

	_, err = fmt.Fprintf(out, "dead letters replayed: %d\n", n)

	return err
}
