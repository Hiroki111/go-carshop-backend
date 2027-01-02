//go:build integration

// These tests start two "instances" of the outbox relay, each with its own
// database pool, the way two pods of order-service would run. They need a real
// Postgres. Point ORDER_SERVICE_TEST_DSN at a database you can use freely:
//
//	ORDER_SERVICE_TEST_DSN="host=localhost port=5433 user=... password=... dbname=... sslmode=disable" \
//	  go test -tags integration ./cmd/web/ -run OutboxRelay -count=1
//
// Every test creates a schema of its own, puts its tables there, and drops the
// schema at the end, so the data of your development database isn't touched.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Hiroki111/go-carshop-backend/order-service/internal/domain"
	"github.com/Hiroki111/go-carshop-backend/order-service/internal/outbox"
	"github.com/Hiroki111/go-carshop-backend/order-service/internal/repository"
)

const relayTestDSNVariable = "ORDER_SERVICE_TEST_DSN"

// recordingPublisher stands for Kafka: it remembers what it was asked to send.
type recordingPublisher struct {
	mu       sync.Mutex
	payloads []string
}

func (p *recordingPublisher) Publish(ctx context.Context, key string, value []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.payloads = append(p.payloads, string(value))
	return nil
}

func (p *recordingPublisher) Payloads() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.payloads...)
}

// relayInstance is what one pod of order-service has for the outbox: its own
// database pool, its own publisher, and the relay that main builds.
type relayInstance struct {
	repo      *repository.Repository
	publisher *recordingPublisher
	relay     *outbox.Relay
}

func openRelayDB(t *testing.T, dsn string) (*gorm.DB, *sql.DB) {
	t.Helper()

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		TranslateError: true,
		Logger:         logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)

	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	return db, sqlDB
}

// withSearchPath makes every connection opened with the DSN use the schema.
func withSearchPath(dsn, schema string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		separator := "?"
		if strings.Contains(dsn, "?") {
			separator = "&"
		}
		return dsn + separator + "search_path=" + schema
	}
	return dsn + " search_path=" + schema
}

// newSchemaDSN creates an empty schema with the order-service tables in it, and
// returns a DSN that works inside that schema only.
func newSchemaDSN(t *testing.T) string {
	t.Helper()

	dsn := os.Getenv(relayTestDSNVariable)
	if dsn == "" {
		t.Skipf("%s is not set", relayTestDSNVariable)
	}

	schema := fmt.Sprintf("order_service_test_%d", rand.Int63())
	admin, _ := openRelayDB(t, dsn)
	require.NoError(t, admin.Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() { _ = admin.Exec("DROP SCHEMA " + schema + " CASCADE").Error })

	schemaDSN := withSearchPath(dsn, schema)
	db, _ := openRelayDB(t, schemaDSN)
	require.NoError(t, repository.NewRepository(db).Migrate())

	return schemaDSN
}

// newRelayInstance builds an instance the way main does, by calling
// newOutboxRelay.
func newRelayInstance(t *testing.T, dsn string) *relayInstance {
	t.Helper()

	db, sqlDB := openRelayDB(t, dsn)
	repo := repository.NewRepository(db)
	publisher := &recordingPublisher{}
	relay := newOutboxRelay(repo, publisher, sqlDB, outbox.Config{
		BatchSize:    5,
		PollInterval: 20 * time.Millisecond,
	})
	return &relayInstance{repo: repo, publisher: publisher, relay: relay}
}

// start runs the relay in the background. The returned function stops it and
// waits until Run has returned, which includes giving the lock up.
func (in *relayInstance) start(t *testing.T) (stop func()) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- in.relay.Run(ctx) }()

	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(10 * time.Second):
				t.Error("Run did not return after its context was cancelled")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// record writes events first..last into the outbox and returns their payloads.
func (in *relayInstance) record(t *testing.T, first, last int) []string {
	t.Helper()

	var payloads []string
	for n := first; n <= last; n++ {
		event := domain.OutboxEvent{
			EventID:   fmt.Sprintf("event-%d", n),
			EventType: domain.EventTypeOrderConfirmed,
			OrderID:   uint(n%3) + 1,
			Payload:   fmt.Sprintf(`{"n":%d}`, n),
		}
		require.NoError(t, in.repo.CreateOutboxEvent(event))
		payloads = append(payloads, event.Payload)
	}
	return payloads
}

func (in *relayInstance) waitingEvents(t *testing.T) int {
	t.Helper()

	events, err := in.repo.GetUnpublishedOutboxEvents(1000)
	require.NoError(t, err)
	return len(events)
}

// Each pod starts its own relay. Only one of them may send, or every event
// would reach Kafka once per pod.
func TestOutboxRelay_TwoInstancesSendEachEventOnce(t *testing.T) {
	dsn := newSchemaDSN(t)
	first, second := newRelayInstance(t, dsn), newRelayInstance(t, dsn)
	payloads := first.record(t, 1, 20)
	stopFirst, stopSecond := first.start(t), second.start(t)

	require.Eventually(t, func() bool {
		return first.waitingEvents(t) == 0
	}, 10*time.Second, 20*time.Millisecond)
	// Give a second sender every chance to show up.
	time.Sleep(300 * time.Millisecond)

	sender, bystander := first, second
	if len(sender.publisher.Payloads()) == 0 { // Is this block necessary?
		sender, bystander = second, first
	}
	require.Equal(t, payloads, sender.publisher.Payloads(), "one instance sends every event once, in order")
	require.Empty(t, bystander.publisher.Payloads(), "the other instance sends nothing")

	stopFirst()
	stopSecond()
}

// When the pod that sends is stopped, for example by a rolling deployment,
// another pod must carry on without sending anything twice.
func TestOutboxRelay_WhenTheSendingInstanceStopsAnotherOneCarriesOn(t *testing.T) {
	dsn := newSchemaDSN(t)
	first, second := newRelayInstance(t, dsn), newRelayInstance(t, dsn)
	sentByFirst := first.record(t, 1, 3)
	stopFirst := first.start(t)
	require.Eventually(t, func() bool {
		return len(first.publisher.Payloads()) == len(sentByFirst)
	}, 10*time.Second, 20*time.Millisecond)

	stopSecond := second.start(t)
	time.Sleep(200 * time.Millisecond) // the second one is now waiting for the lock
	stopFirst()

	sentBySecond := second.record(t, 4, 6)
	require.Eventually(t, func() bool {
		return len(second.publisher.Payloads()) == len(sentBySecond)
	}, 10*time.Second, 20*time.Millisecond, "the second instance takes over once the first has stopped")
	require.Equal(t, sentBySecond, second.publisher.Payloads(), "it sends only what the first one had not sent")
	require.Equal(t, sentByFirst, first.publisher.Payloads())
	require.Zero(t, second.waitingEvents(t))

	stopSecond()
}
