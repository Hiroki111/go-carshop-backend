# go-carshop-backend

## Initial plan
- car-service, which holds individual cars. The service has CRUD API endpoints. One of the endpoints can return a list of cars, which could be used by UI to show a list of available cars. Another endpoint can show a details of one car. Each car has availability status (available, reserved, sold).
- order-service, which accepts an order from customers. The service accepts an order only if the car is still available. The service has records of past orders. Each order has status, which is pending, confirmed, cancelled, perhaps failed. When an order is accepted, the service will sent a message to message-service to send an email to the customer.
- message-service, which receives a message from order-serice via a queue (I want to use Kafka, because I want to learn it). When the message is accepted, this service will send an email to the customer.

## Key learning opportunities to build in deliberately
- Make reserving a car concurrency-safe, so two customers cannot buy it. -> DONE
- Make `POST /orders` safe to retry. A unique index already allows only one live (pending or confirmed) order per car. A retry by the same customer returns their original order, and completes it if it was still pending, instead of failing with 409. A car is one of a kind, so the car ID acts as the idempotency key. An explicit `Idempotency-Key` header would be needed if a customer could legitimately order the same thing twice. -> DONE
- Allow car-service to release a car upon order cancellation. -> DONE
- Use Kafka events such as order.created. -> DONE
- Replay events that are dead-lettered in Kafka. -> DONE
- Implement the transactional outbox pattern eventually, so saving an order and publishing its event remain reliable even during failures.
- Make message-service idempotent, since Kafka consumers may receive messages more than once.
- Introduce refresh tokens to user-service. When a user logs in, user-service creates an access token and a refresh token and saves the refresh token's hash in a refresh_tokens table with the user ID and an expiry. When the access token is expired, the UI sends the refresh token to POST /refresh-token. Then, user-service issues a new access token. This requires a refresh_tokens table, /login-user returning a refresh token, POST /refresh-token, POST /logout revoking an existing refresh token, and an access-token TTL of about 15 minutes.
- Add structured logging, health endpoints, and tracing once the basic workflow works.
- Add a centralized key-distribution endpoint: user-service exposes something like `GET /.well-known/jwks.json` serving its current public key(s) in a standard format. Instead of reading a static file once at startup, car-service, order-service, etc periodically fetch and cache that endpoint (say, refresh every few minutes, or re-fetch whenever they see a token signed with an unfamiliar kid).
- Once Kubernets is introduced, try centralized secret-management tooling (e.g., Vault, AWS Secrets Manager) for key rotation and replace the centralized key-distribution endpoint with it. 
- Find out how to test that reserving a car is concurrency-safe end-to-end.
- Refactor test cases that are duplicated.

## Future development plan
- Recondier using versions in outbox event payloads.
- Add metrics for the outbox relay so that a relay that falls behind, or stops, is noticed. The main one is the age of the oldest unpublished event in `outbox_events` (a gauge): it stays near zero while the relay keeps up, and grows while Kafka is down, the relay is stuck on one event, or no instance holds the relay's lock. Add the number of unpublished events and the number of parked ones, and alert when the oldest event is older than, say, a minute. This fits together with structured logging, health endpoints and tracing, and the Prometheus and Grafana setup.
- Update the login endpoint so that an email is used instead of a user name. Then, drop the uniqueness on user_name and adjust test cases if necessary.
- payments, search, image storage, authentication, notifications, and a gateway
- Introduce a reconciler for stuck orders and cars (e.g. If order-service crashes after saving the pending order, the order stays pending and still blocks the car for everyone else. Also, when an admin cancels an order while the car is being reserved, the code tries to release the car, and on failure it only logs a line (releaseCarOfCancelledOrder). A cancelled order can then leave its car reserved.)

## Local development

### Keys for access tokens

user-service signs access tokens (JWTs) with a private key. The other services verify those tokens with the matching public key, so they never need the private key.

Generate the key pair from the root of the `user-service` folder:
```bash
mkdir -p keys
openssl genrsa -out keys/private.pem 2048
openssl rsa -in keys/private.pem -pubout -out keys/public.pem
```

Then copy the public key into every service that verifies access tokens. From the repository root:
```bash
mkdir -p car-service/keys order-service/keys
cp user-service/keys/public.pem car-service/keys/public.pem
cp user-service/keys/public.pem order-service/keys/public.pem
```

You should end up with:
- `user-service/keys/private.pem` and `user-service/keys/public.pem`
- `car-service/keys/public.pem`
- `order-service/keys/public.pem`

The `keys/` folders are gitignored. Docker Compose mounts these files into the containers, so they are not baked into any image. If you regenerate the key pair, copy the new `public.pem` again and restart the services; tokens signed with the old key stop being valid.

### Tokens for service-to-service calls

When one service calls an internal endpoint of another (for example order-service reserving a car in car-service), it does not use a customer's token. It authenticates as itself with the OAuth2 client-credentials grant and receives a short-lived token with scopes such as `cars:reserve`. user-service issues these tokens at `POST /oauth/token`, signed with the same key as user tokens, so car-service verifies them with the public key it already has. The endpoint it calls checks the scope, so a customer or admin token can't use it.

Give each client a secret. Generate one with `openssl rand -hex 32` and put it in `user-service/.env` (see `.env.example`):
```bash
ORDER_SERVICE_CLIENT_SECRET=<output of openssl rand -hex 32>
```
user-service refuses to start without it. order-service gets the same value as its client secret. Stick to hex or alphanumeric secrets: HTTP clients that don't form-encode the Basic credentials, as RFC 6749 section 2.3.1 requires, mangle characters such as `+` and `%`.

Request a token (`-u` sends the client ID and secret as HTTP Basic credentials). The secret lives in `user-service/.env`, which your terminal does not read, so load it into your shell first. If the variable is empty, curl sends an empty password and you get `invalid_client`:
```bash
export ORDER_SERVICE_CLIENT_SECRET=$(grep '^ORDER_SERVICE_CLIENT_SECRET=' user-service/.env | cut -d= -f2-)
curl -s -u "order-service:$ORDER_SERVICE_CLIENT_SECRET" \
  -d grant_type=client_credentials -d scope=cars:reserve \
  http://localhost:8082/oauth/token
```
The response has `access_token`, `token_type`, `expires_in` (seconds) and `scope`. Without a `scope` parameter the token gets every scope the client is allowed. Use it as `Authorization: Bearer <access_token>` on the internal endpoint, for example `POST /internal/cars/{id}/reservations` in car-service.

### Running a service locally

Start the databases and Redis from the repository root:

```bash
docker compose up -d car-service-db order-service-db user-service-db redis
```

Check that the containers are healthy:

```bash
docker compose ps
```

Then start the car service from its directory:

```bash
cd car-service
cp .env.example .env # only needed if .env does not already exist
go run ./cmd/web
```

Populate `cars` table by running this from the `car-service` directory:
```bash
docker exec -i car-service-db psql -U car_service_user -d car_service < migrations/seed.sql
```

The service uses PostgreSQL on `localhost:5432` and Redis on `localhost:6379`.
Stop the dependencies with `docker compose down`. Their data persists in Docker volumes; use `docker compose down -v` only when you intentionally want to delete local database and cache data.

### Running the tests

Most tests need nothing but Go:

```bash
cd car-service
go test ./...
```

The tests about concurrency (for example, many customers reserving the same car at once) need a real PostgreSQL, because an in-memory SQLite database serializes every write and would hide the race. They are skipped unless `TEST_POSTGRES_DSN` points at a Postgres. With the databases from `docker compose up -d` running:

```bash
cd car-service
TEST_POSTGRES_DSN="postgres://car_service_user:password@localhost:5432/car_service?sslmode=disable" go test ./...
```

Each such test creates its own throwaway schema and drops it when it finishes, so the data the app uses is never touched. In CI, run a Postgres container next to the job (for example a `services:` block in GitHub Actions) and set the same variable.

### Testing concurrent orders

Replace `$TOKEN` with an actual token and `$CAR_ID` with a car ID.

```
for i in $(seq 1 10); do
  curl -s -o /dev/null -w "%{http_code}\n" -X POST http://localhost:8081/orders \
    -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
    -d '{"car_id": $CAR_ID}' &
done; wait
```

### Testing Kafka client adaptors in message-service

The Kafka adaptors in `message-service` (`kafkasource`, which reads the `orders` topic, and `kafkadlq`, which writes dead letters) can only be tested against a real Kafka broker. Their tests carry the build tag `integration`, so a plain `go test ./...` skips them.

Make sure that Docker is running on your machine (Docker Desktop, in case you use it), then start Kafka from the repository root and wait until it is healthy:

```bash
docker compose up -d --wait kafka
```

Then run the tests:

```bash
cd message-service
KAFKA_BROKERS=localhost:29092 go test -tags integration ./internal/kafkasource ./internal/kafkadlq -count=1 -v
```

`localhost:29092` is the broker's listener for programs running on your own machine; containers in the Compose project use `kafka:9092`. If `KAFKA_BROKERS` is not set, the tests that need Kafka are skipped, which `-v` shows as `SKIP`.

Each test creates its own topic and consumer group with a unique name and deletes them when it finishes, so the `orders` topic and its consumers are not touched. The broker doesn't create topics automatically (`KAFKA_AUTO_CREATE_TOPICS_ENABLE` is `false` in `docker-compose.yaml`), which is why the tests create them; you don't need `kafka-init` to have run.

### Trying message-service by hand

This runs the whole flow: you publish an order event to Kafka, and message-service emails the customer.

Before you start:

- `message-service/.env` exists (copy `.env.example` if it doesn't). Its `OAUTH_CLIENT_SECRET` must equal `MESSAGE_SERVICE_CLIENT_SECRET` in `user-service/.env`.
- You have a user in user-service. You need its ID for `user_id` below.

Build and start message-service. Compose also starts what it depends on (its database, Kafka, user-service and Mailpit), and `kafka-init` creates the `orders` and `orders.dlq` topics:

```bash
docker compose up -d --build message-service
```

Define a small shell function that publishes one event. The message key is the order ID, so all events of one order go to the same partition and are read in the order they were written:

```bash
# usage: publish ORDER_ID USER_ID EVENT_TYPE OCCURRED_AT [EVENT_ID]
publish() {
  local event_id="${5:-$(uuidgen)}"
  printf '%s|{"event_id":"%s","event_type":"%s","version":1,"occurred_at":"%s","order_id":%s,"user_id":%s,"car_id":99,"car_name":"test car","price_cents":100000}\n' \
    "$1" "$event_id" "$3" "$4" "$1" "$2" \
  | docker exec -i kafka /opt/kafka/bin/kafka-console-producer.sh \
      --bootstrap-server kafka:9092 --topic orders \
      --property parse.key=true --property 'key.separator=|'
}

publish 99 3 order.confirmed 2026-12-01T10:00:00Z
```

Things to know when you change the event:

- `event_id` must be new every time. message-service treats a repeated ID as a duplicate and skips it without sending an email. The function generates a fresh one unless you pass a fifth argument.
- `user_id` must exist in user-service. If it doesn't, the event goes to the dead-letter topic.
- `event_type` is `order.confirmed` or `order.cancelled`. Any other value goes to the dead-letter topic.

Then look at the result:

```bash
# the email: open Mailpit at http://localhost:8025
docker compose logs -f message-service
docker exec message-service-db psql -U message_service_user -d message_service \
  -c 'select event_id, order_id, occurred_at from processed_events order by processed_at;'
```

To see the stale-event guard, publish two events of the same order with the newer one first. The customer gets only the cancellation email. The log says the confirmed event was skipped, and `processed_events` has no row for it:

```bash
publish 100 3 order.cancelled 2026-12-01T10:01:00Z
publish 100 3 order.confirmed 2026-12-01T10:00:00Z
```

To see the dead-letter topic, run this. It prints every dead letter ever written (`--from-beginning`) and stops after 10 seconds without a new one:

```bash
docker exec kafka /opt/kafka/bin/kafka-console-consumer.sh \
  --bootstrap-server kafka:9092 --topic orders.dlq --from-beginning --timeout-ms 10000 \
  --formatter-property print.headers=true --formatter-property print.key=true
```

### Replaying dead letters

A dead letter is an event that message-service could not process and parked on the `orders.dlq` topic, for example because its `user_id` did not exist in user-service at the time. After you fix the cause, `replay` copies the dead letters back to the `orders` topic, where message-service reads them again like any other event.

Start Kafka if it isn't running, rebuild the image if the code changed, and run the command from the repository root:

```bash
docker compose up -d --wait kafka
docker compose build message-service
docker compose run --rm --no-deps --entrypoint ./replay message-service
```

`run` starts a one-off container from the message-service image. `--entrypoint ./replay` runs the `replay` program instead of the service, `--no-deps` stops Compose from starting the database, Mailpit and so on (replay only needs Kafka), and `--rm` removes the container when it finishes. The output ends with the number of dead letters copied:

```
dead letters replayed: 2
```

Without Docker, run it from `message-service` with `go run ./cmd/replay`. It reads `.env`, so `KAFKA_BROKERS=localhost:29092` is enough.

How it behaves:

- **It runs once and stops.** It copies the dead letters that were on `orders.dlq` when it started, then exits. Dead letters that arrive while it runs are left for the next run.
- **It remembers where it stopped.** Progress is stored in the consumer group `message-service-replay`, so a second run copies only the dead letters added since the first. Nothing is deleted from `orders.dlq`; it stays as a log. To copy everything again, run it with another group, for example `docker compose run --rm --no-deps -e KAFKA_REPLAY_GROUP_ID=replay-2 --entrypoint ./replay message-service`.
- **It copies the key and the value only.** The headers that explain why an event was dead-lettered are not copied.
- **It is safe to repeat.** If a run stops half-way (the error message says after how many dead letters), run it again. A dead letter can be copied twice in rare cases, but message-service skips an event ID it has already processed, so the customer gets one email.
- **Dead letters expire.** `kafka-init` creates `orders.dlq` with `retention.ms=2592000000`, so Kafka deletes a dead letter 30 days after it was written (the default for a topic is 7 days). Replay them before then.
- **It does not fix anything.** An event that still fails, such as one for a user who does not exist, is dead-lettered again as a new record, and the next replay picks it up. Fix the cause first.

Settings, all optional: `KAFKA_TOPIC` (default `orders`), `KAFKA_DLQ_TOPIC` (default `orders.dlq`) and `KAFKA_REPLAY_GROUP_ID` (default `message-service-replay`). The two topics must be different.

To check the result, watch `docker compose logs -f message-service` and Mailpit at http://localhost:8025.

### Parked records

A dead letter is an event that can never succeed as it is. A parked record is different: it failed for a reason that may pass, such as user-service or the mail server being down, and message-service gave up after `KAFKA_MAX_ATTEMPTS` attempts (default 5). Without a limit, one such record would hold up every later order on its partition for as long as the outage lasts. After the last failed attempt, message-service publishes the record to `orders.parked` and goes on with the next one. The `reason` header reads `gave up after 5 attempts: <last error>`.

With the default backoff (5 seconds, doubling up to 60), the five attempts of one record take about 75 seconds.

To see it, stop user-service, publish an event with the `publish` function from "Trying message-service by hand", and watch the log. You see four `Retrying...` lines, then nothing more for that record:

```bash
docker compose stop user-service
publish 300 3 order.confirmed 2026-12-01T10:00:00Z
docker compose logs -f message-service
```

After about 75 seconds, look at the parked record:

```bash
docker exec kafka /opt/kafka/bin/kafka-console-consumer.sh \
  --bootstrap-server kafka:9092 --topic orders.parked --from-beginning --timeout-ms 10000 \
  --formatter-property print.headers=true --formatter-property print.key=true
```

(The consumer ends with a `TimeoutException`. That is only `--timeout-ms` running out.) Then start user-service again with `docker compose start user-service`. Later events are processed as usual.

Parked records are replayed with the same command as dead letters, pointed at the other topic. Fix the cause first, because each replayed record that fails again holds up its partition for another 75 seconds before it is parked again. Use a separate group, so its progress is kept apart from the dead-letter replays:

```bash
docker compose run --rm --no-deps \
  -e KAFKA_DLQ_TOPIC=orders.parked -e KAFKA_REPLAY_GROUP_ID=message-service-replay-parked \
  --entrypoint ./replay message-service
```

A parked record is replayed after the events that came behind it, so an order's events can arrive out of order. The check that skips a stale event (see "Trying message-service by hand") handles that.

Settings: `KAFKA_MAX_ATTEMPTS` (default 5, at least 1) and `KAFKA_PARKING_TOPIC` (default `orders.parked`). The orders, dead-letter and parking topics must all be different. Like dead letters, parked records are deleted after 30 days.

## Note:

### How to develop and run the app

Make sure the following ones are installed:

- Go (V1.27 or higher recommended)
- Docker

Create `.env` for each service by following `.env.example`.

There are two ways to run the services. Either way, the databases are reachable from your machine on `localhost:5432` (car-service), `localhost:5433` (order-service) and `localhost:5434` (user-service).

**Everything in Docker** (for example, to try the endpoints with Postman):
```bash
docker compose up --build -d
```
car-service is then at http://localhost:8080, order-service at http://localhost:8081 and user-service at http://localhost:8082.

**One service on your machine, the rest in Docker** (for example, to debug it or to iterate quickly): start everything, stop the container of the service you are working on, and run that service from its folder:
```bash
docker compose up --build -d
docker compose stop car-service   # the container would otherwise hold port 8080
cd car-service
go run ./cmd/web/
```
When you are done, `docker compose start car-service` brings the container back.

The `.env` files copied from `.env.example` use `localhost` and the host-side database ports, which is what a locally-run service needs. Inside Docker, `docker-compose.yaml` overrides them (`DB_HOST`, `DB_PORT`, `CAR_SERVICE_URL`, and the key paths) so the containers reach each other by service name.

To run *all* services on your machine instead, start only the infra:
```bash
docker compose up -d car-service-db order-service-db user-service-db redis prometheus grafana
```

Note that Prometheus scrapes `car-service:8080` inside the Docker network, so its target shows as DOWN while car-service runs on your machine instead of in a container.

(Use `docker compose stop` for stopping containers, `docker compose start` for starting them again, and `docker compose down` for removing them. To remove containers and remove persistent volume, run `docker compose down -v`.)

### Docker command cheat sheet

```bash
# For example, you can examine Redis cache for car-service by:
docker exec -it car-service-redis redis-cli

# After running the command above, try following ones:
# KEYS cars:*
# KEYS car:*
# GET "<key>"
# MONITOR
# CONFIG GET maxmemory-policy
# CONFIG GET maxmemory

```

### Prometheus
- Go to http://localhost:9090/targets, make sure services like "http://car-service:8080/metrics" are UP.
- Go to http://localhost:9090, enter an item (e.g. app_cache_cars_hits_total) to the search box, hit Execute and click Graph

### Grafana
- Go to http://localhost:3000
- Use admin for both username and password.
- In the left side bar, click Connections -> Data sources -> Add data source -> Prometheus. Use http://host.docker.internal:9090 as Prometheus server URL -> Save & test.
- Then, create a dashboard. In the left sidebar, click Dashboards -> New -> New dashboard -> Add visualization. Select Prometheus as the data source.

### Swagger

Every time you change your annotations or DTOs, you need to regenerate the docs. Run this from the root of the service:
```
swag init -g cmd/web/main.go
```
