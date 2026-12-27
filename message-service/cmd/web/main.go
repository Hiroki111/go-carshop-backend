package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/config"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkadlq"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkasource"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/migrations"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/processor"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/repository"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/serviceauth"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/smtpmailer"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/userclient"
	"github.com/joho/godotenv"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
	log.Println("message-service stopped")
}

func run() error {
	_ = godotenv.Load()
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	log.Printf("starting with config: %v", cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := gorm.Open(postgres.Open(cfg.DatabaseDSN), &gorm.Config{TranslateError: true})
	if err != nil {
		return fmt.Errorf("open database connection: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("get database instance: %w", err)
	}
	defer func() {
		if sqlDB != nil {
			log.Println("Closing database connection...")
			_ = sqlDB.Close()
		}
	}()

	repo := repository.NewRepository(db)
	if err := migrations.Up(ctx, sqlDB); err != nil {
		return err
	}

	tokens, err := serviceauth.NewClientCredentials(serviceauth.Config{
		TokenURL:     cfg.UserServiceURL + "/oauth/token",
		ClientID:     cfg.OAuthClientID,
		ClientSecret: cfg.OAuthClientSecret,
		Scopes:       []string{"users:read"},
	})
	if err != nil {
		return fmt.Errorf("set up client credentials: %w", err)
	}

	users := userclient.NewHTTPUserClient(cfg.UserServiceURL, tokens)

	mail := smtpmailer.New(cfg.SMTPAddr, cfg.MailFrom)

	proc := processor.New(repo, users, mail)

	dlq, err := kafkadlq.New(cfg.KafkaBrokers, cfg.DeadLetterTopic)
	if err != nil {
		return fmt.Errorf("open kafka DLQ publisher: %w", err)
	}
	defer dlq.Close()

	parker, err := kafkadlq.New(cfg.KafkaBrokers, cfg.ParkingTopic)
	if err != nil {
		return fmt.Errorf("open kafka parker publisher: %w", err)
	}
	defer dlq.Close()

	src, err := kafkasource.New(cfg.KafkaBrokers, cfg.ConsumerGroup, cfg.OrdersTopic)
	if err != nil {
		return fmt.Errorf("open kafka source consumer: %w", err)
	}
	defer src.Close()

	c := consumer.New(
		src, proc, dlq, parker,
		consumer.Config{
			Backoff:      consumer.ExponentialBackoff(5*time.Second, time.Minute),
			ParkingTopic: cfg.ParkingTopic,
			MaxAttempts:  cfg.MaxAttempts,
		},
	)
	log.Println("running")

	return c.Run(ctx)
}
