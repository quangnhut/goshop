# GoShop

[![CI](https://github.com/quangnhut/goshop/actions/workflows/ci.yml/badge.svg)](https://github.com/quangnhut/goshop/actions/workflows/ci.yml)

An e-commerce backend in Go: four gRPC microservices and a worker behind a REST gateway. It never
oversells, and it is tested against crashes, lost messages and rolling updates.

```mermaid
flowchart LR
    client([Client]) -- REST --> gateway
    gateway -- gRPC --> user & product & order
    order -- reserve / release stock --> product
    user --> users[(users)]
    product --> products[(products)]
    product --> cache[(Redis cache)]
    order --> orders[(orders + outbox)]
    order -- order.created --> stream[[Redis Stream]]
    stream --> worker
    worker -- confirm --> order
    worker -- get email --> user
    worker --> mail([Email])
```

| Service | Job |
| --- | --- |
| `gateway` | Public REST API: validation, JWT check, rate limits, OpenAPI |
| `user` | Accounts, logins, rotating refresh tokens |
| `product` | Catalog and stock, with a Redis cache |
| `order` | Orders and the checkout saga; publishes events |
| `worker` | Confirms orders and emails customers; retries and dead letters |

**Stack:** Go 1.27 · gRPC and Protocol Buffers · PostgreSQL 17 (pgx, sqlc, goose) · Redis Streams ·
OpenTelemetry, Prometheus, Grafana, Jaeger · Docker · Kubernetes and Helm · Terraform (AWS) · GitHub Actions

## Run it

You only need Docker:

```bash
docker compose up --build
```

- API docs to try in the browser: <http://localhost:8080/swagger/index.html>
- Emails the shop sends: <http://localhost:8025>
- Admin login: `admin@goshop.local` / `admin-dev-only`

```bash
make smoke      # walk through the whole shop, from sign-up to cancellation
make up-obs     # also start Grafana (:3001), Prometheus (:9091) and Jaeger (:16686)
make down       # stop and delete the data
```

## Place an order

```bash
API=http://localhost:8080/api/v1
curl $API/auth/register -d '{"email":"an@example.com","password":"password1","name":"An"}'
curl $API/auth/login    -d '{"email":"an@example.com","password":"password1"}'   # copy access_token
curl $API/orders -H "Authorization: Bearer $TOKEN" -H "Idempotency-Key: my-first-order" \
     -d '{"items":[{"product_id":"<id>","quantity":1}]}'
```

Repeat the last command: you get the same order back, not a second one. Errors always look like this:

```json
{"error": {"code": "INSUFFICIENT_STOCK", "message": "not enough stock for \"Keyboard\"", "request_id": "…"}}
```

## Run it on Kubernetes

```bash
make tools      # kubectl, helm, k3d and the other tools, pinned, into ./bin
make k8s-up     # a local k3d cluster with everything, on http://localhost:8081
make k8s-down
```

For AWS, see [docs/deploy.md](docs/deploy.md).

## What it can take

Measured on one 16-core machine that also ran the load generator, with 80% reads and 20% orders:

| Scenario | Failed requests | p95 read | p95 order |
| --- | --- | --- | --- |
| Compose, 500 requests/s | 0 of 25,553 | 3 ms | 13 ms |
| Compose, 2,000 requests/s | 0 of 100,149 | 25 ms | 74 ms |
| Compose, 500 requests/s, Redis down for 8 s | 0 of 25,553 | 8 ms | 140 ms |
| Kubernetes, 300 requests/s, one pod of each service killed, then a rolling update | 1 of 15,553 | 10 ms | 29 ms |

After each failure test, the units sold matched the units taken from stock exactly. Repeat it with
`make loadtest`.

![Grafana dashboard under load](docs/images/grafana.png)

One order, followed through all five processes, including the jump across the queue:

![Jaeger trace of an order](docs/images/trace.png)

## Develop

```bash
make test       # everything, with the race detector; starts Postgres and Redis by itself
make lint
make generate   # after changing proto/, queries/ or API comments
make help       # everything else
```

```
cmd/<service>/             main: configuration and wiring
internal/<service>/        server.go (gRPC) → service.go (rules) → repository.go (SQL)
internal/platform/         shared: auth, gRPC, telemetry, lifecycle
proto/                     service contracts; generated code is in gen/
deploy/                    Helm chart and Terraform
```

How it works and why: [docs/architecture.md](docs/architecture.md).
