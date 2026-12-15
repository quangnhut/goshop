# Architecture

## How an order is placed

Orders and stock live in different databases, so no single transaction can cover both. Checkout is
a saga instead: small steps, each safe to repeat.

```mermaid
sequenceDiagram
    participant G as gateway
    participant O as order
    participant P as product
    participant W as worker
    G->>O: CreateOrder (user, idempotency key, items)
    O->>O: save the order as "pending"
    O->>P: ReserveStock (order ID)
    P->>P: UPDATE … WHERE stock >= quantity
    O->>O: save "placed" and the event in one transaction
    O-->>G: 201
    O--)W: order.created, through outbox and Redis Stream
    W->>O: ConfirmOrder
    W->>W: send the email
```

| What goes wrong | What happens |
| --- | --- |
| Two buyers want the last item | The check and the decrement are one SQL statement. One gets `409`. |
| The client never sees the response | It retries with the same `Idempotency-Key` and gets the same order. |
| The client disconnects halfway | Checkout finishes anyway. |
| `order` crashes after reserving stock | A retry continues the order. Without a retry, the reconciler cancels it after 2 minutes and returns the stock. |
| A late reservation arrives after a cancellation | The cancellation left a marker, so the reservation is refused. |
| `product` is down during a cancellation | The order stays `cancelling` until the reconciler can return the stock. |
| Redis is down | Events wait in the outbox. Products are read from PostgreSQL. |
| A worker is killed | Its events stay pending, and another worker takes them after 2 minutes. |
| Redis loses its last second of data in a power cut | Orders still unconfirmed after 10 minutes get their event once more. |
| An event fails 3 times | It moves to the dead-letter stream, and an alert fires. |

Events are delivered *at least once*. The worker checks whether it already sent an email, but a crash
at exactly the wrong moment can still send it twice.

## Security

- **Passwords:** bcrypt, cost 12. Unknown emails take as long to reject as wrong passwords.
- **Access tokens:** valid for 15 minutes, signed with Ed25519. Only `user` has the private key.
- **Refresh tokens:** random, stored as hashes, usable once. Reusing one ends the session, because it
  means that somebody has a copy.
- **Between services:** every gRPC call carries a one-minute token. Network policies only admit the
  gateway's port from outside.
- **Errors:** only errors raised on purpose reach clients. Everything else is logged and becomes
  "something went wrong" with a request ID.
- **Containers:** no shell, not root, read-only file system. CI blocks images with known serious
  vulnerabilities.
- **Development secrets:** they are public in this repository, so services refuse them unless
  `APP_ENV=development`.

## Trade-offs

**Microservices.** For a shop this size, a single service would be simpler and faster: checkout would
be one transaction, with no saga. The split is here to practise what larger teams need: independent
scaling, deployment and data ownership.

**Redis Streams, not Kafka.** Redis is already there for caching, and a stream with a consumer group
covers one kind of event. Kafka would earn its place with many consumers or replay of old events.

**The gateway enforces roles.** Services trust the gateway to have checked the user, which keeps the
rules in one place. The price is that a compromised gateway could act as anyone.

**No TLS between services.** Internal traffic is authenticated but not encrypted. A service mesh such as
Linkerd would add mutual TLS without code changes.

**Rate limits per replica.** Each gateway counts logins itself, so the real limit grows with the number
of replicas. A shared counter in Redis would be exact, but logins would then depend on Redis.

**Cached stock may be old.** A product page can show stock that is up to a minute out of date if an
invalidation fails. Orders always check the database.

**Page numbers.** `page` and `limit` are easy to use but get slow on very deep pages. The CSV export
walks by ID instead.

## Lessons from testing failure

- grpc-go waits 30 seconds between DNS lookups. A rolling update replaced every pod faster than that,
  and 24% of requests failed until `internal/platform/grpcx` lowered the limit.
- With Redis down, every product read waited for a 200 ms timeout. A one-second cool-down after a
  failure cut p95 from 212 ms to 8 ms.
- A real power cut left Redis unable to start and 108 orders without their event. That led to the
  torn-log setting in the chart and to the 10-minute resend.
