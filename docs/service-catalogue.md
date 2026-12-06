# Service Catalogue

**TL;DR:** One entry per service, recorded from `app/services/`. Secrets feed P6-06, events feed P1-01 to P1-05, and the call graph feeds P6-08 NetworkPolicies. Tracked in [#3](https://github.com/tahmidachoudhury/aks-v2-platform/issues/3).

## Summary

| Service                                       | Language | Port               | Tables                                                             | Publishes                                                 | Consumes                | Calls                            |
| --------------------------------------------- | -------- | ------------------ | ------------------------------------------------------------------ | --------------------------------------------------------- | ----------------------- | -------------------------------- |
| [order-service](#order-service)               | Go 1.27  | 8081               | `orders`, `order_events`                                           | `order.created`, `order.status_changed`                   | none                    | none                             |
| [api-gateway](#api-gateway)                   | Go 1.27  | 8080               | none                                                               | none                                                      | none                    | Proxies to the six HTTP services |
| [inventory-service](#inventory-service)       | Go 1.27  | 8082               | `products`, `reservations`                                         | none                                                      | none                    | none                             |
| [payment-service](#payment-service)           | Go 1.27  | 8083               | `payments`, `ledger_entries`                                       | `payment.completed`, `payment.failed`, `payment.refunded` | none                    | none                             |
| [notification-service](#notification-service) | Go 1.27  | 8084               | `notifications`, `notification_templates`                          | none                                                      | none                    | none                             |
| [shipping-service](#shipping-service)         | Go 1.27  | 8085               | `shipments`, `tracking_events`                                     | `shipment.created`, `shipment.<status>`                   | none                    | none                             |
| [worker](#worker)                             | Go 1.27  | 8090 (health only) | none                                                               | none                                                      | 6 event types, log only | none (5 services stubbed)        |
| [scheduler](#scheduler)                       | Go 1.27  | 8091 (health only) | none (writes `order_events`, `products`, `reservations`)           | none                                                      | none                    | order-service, inventory-service |
| [dashboard-api](#dashboard-api)               | Go 1.27  | 8086               | none (reads `orders`, `payments`, `products`, `shipments`)         | none                                                      | none                    | none                             |

Seven services connect to one Postgres database, `orders`, as one user, `app`. Only api-gateway and worker have no database.

## Event flow

| Event                  | Published by     | Consumed by                                         |
| ---------------------- | ---------------- | --------------------------------------------------- |
| `order.created`        | order-service    | worker (log only)                                   |
| `order.status_changed` | order-service    | worker (log only)                                   |
| `payment.completed`    | payment-service  | worker (log only)                                   |
| `payment.failed`       | payment-service  | worker (log only)                                   |
| `payment.refunded`     | payment-service  | none                                                |
| `shipment.created`     | shipping-service | worker (log only)                                   |
| `shipment.<status>`    | shipping-service | worker handles `shipment.delivered` only (log only) |

Every event goes to one Service Bus queue, `order-events`. The worker receives all of them, but its handlers only log, so no event changes anything downstream yet.

## Identity and roles

api-gateway checks the JWT and sets `X-User-Email` from `sub` and `X-User-Role` from `role` on every proxied request. It drops any copy of either header the client sends. The backends trust these two headers as given.

| Role       | Who                                                    | Set by                                                                       |
| ---------- | ------------------------------------------------------ | ---------------------------------------------------------------------------- |
| `customer` | Anyone who logs in or registers with any other email   | api-gateway                                                                  |
| `admin`    | An email in the gateway's `ADMIN_EMAILS`, with `ADMIN_PASSWORD` | api-gateway                                                         |
| `service`  | An internal caller. The scheduler sends `X-User-Email: scheduler` | The caller, straight to the backend. The gateway never issues it |

A missing or unknown role counts as `customer`. Every backend applies the same rules:

- Customers see and change only their own data. Lists are filtered to the caller. A record that belongs to another customer returns 404, as if it were missing. Naming another customer in the request, as in `/balance/{customer_id}` or `/history?recipient=`, returns 403.
- The only order status change a customer can make is cancelling their own order. Any other transition returns 403 unless the caller is `admin` or `service`.
- `admin` and `service` see and change every customer's data.
- Only `admin` and `service` can make these writes: inventory `/reserve`, `/release` and `/fulfil`, payment `/charge` and `/refund`, notification `/send` and shipping `POST /shipments`.
- Only `admin` can add products and read the dashboard.
- Any signed-in user can read products, `/low-stock`, notification `/templates` and shipping `/track/{tracking_number}`.

Limits:

- The headers are not signed. Anything that reaches a backend directly can claim any email and any role, including `service`. The P6-08 NetworkPolicies close this. Until then, only the gateway and internal callers should reach the backends.
- Login checks a password only for the emails in `ADMIN_EMAILS`, against `ADMIN_PASSWORD` (P9-12). Any other password for them gets 401, and so does every password while `ADMIN_PASSWORD` is unset. Every other email logs in with any password, so anyone can act as any customer. `admin@platform.local` is the dashboard UI's login. Compose sets it, and AKS does from P9-12c ([order](../k8s/apps/README.md#admin-login)).
- The worker calls no service yet. When it does, it must send `X-User-Role: service`.

## Health

Every service serves `/livez`, always 200, and `/healthz` for readiness. Readiness returns 503 only for Postgres, for SIGTERM, and for Service Bus on the worker. It never calls another service, so one service going down does not remove its callers from the Service endpoints.

A service that can serve without a dependency reports it instead of failing on it. order-service, payment-service and shipping-service have a `servicebus` field and the gateway a `redis` field, each `ok`, `degraded` or `disabled`, left out while shutting down. The worker fails readiness on Service Bus, because receiving is its whole job and a new pod that cannot receive must not replace a working one during a rollout.

A background loop checks Service Bus once at startup, before the server listens, and then every 5 seconds. Each check opens a new link, gives up after 2 seconds, and stores the result. `/healthz` only reads that result, so it never waits on Service Bus, and a pod opens one link per 5 seconds however often `/healthz` is called. This matters because `/healthz` is public through the gateway. An existing link is unreliable: a sender's open link reports nothing until a send fails, and a peek on the worker's receiver kept failing after the emulator came back. Each service entry below lists what its readiness checks and reports.

## Shutdown

The seven HTTP services (api-gateway, order, inventory, payment, notification, shipping and dashboard-api) handle SIGTERM in this order:

1. `/healthz` returns 503 `shutting down`, so a readiness probe removes the pod from the Service endpoints. `/livez` stays 200.
2. The service keeps serving for `SHUTDOWN_DRAIN_DELAY`, a Go duration, default `5s`. This covers the time kube-proxy and the ingress take to stop sending traffic.
3. `server.Shutdown` stops accepting connections and waits up to 30 seconds for in-flight requests.
4. The service closes its Service Bus sender and client and its Redis client. It flushes its traces and metrics for up to 5 seconds, then closes its database pool and exits.

Steps 2 and 3 can take 35 seconds together, so set `terminationGracePeriodSeconds` on the Deployments above that, such as 40. Kubernetes defaults to 30.

The worker finishes its current batch and abandons any messages received after SIGTERM, so Service Bus redelivers them. It then closes its receiver and client, and flushes its traces and metrics for up to 5 seconds.

The scheduler starts no new job runs. It waits up to `SHUTDOWN_TIMEOUT`, a Go duration, default `20s`, for a running job to finish. Every job runs its queries and service calls with the shutdown context, so a query or call in flight is aborted and the job stops before its next step. `abandoned_carts` and `expire_reservations` leave their remaining orders and reservations for the next run. If a job still outlasts the timeout, the scheduler logs the jobs it is abandoning. The scheduler then stops its health server, flushes its traces and metrics, and closes the database pool. The health server and the flush get up to 5 seconds each.

## Tracing and metrics

Every service runs the OpenTelemetry Go SDK, set up by `telemetry.go` (P11-05, [#111](https://github.com/tahmidachoudhury/aks-v2-platform/issues/111)). The file is the same in all nine. The four Service Bus services also share `messaging.go`. There is no New Relic agent: the services send OTLP to the collector, which forwards it ([otel-collector](../k8s/otel-collector/README.md)).

| Variable | Notes |
| --- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | The collector's OTLP/HTTP address. Unset means nothing is exported, as in compose and the tests. Trace context still passes through |
| `OTEL_SERVICE_NAME` | The service's name in New Relic, such as `order-service` |
| `OTEL_RESOURCE_ATTRIBUTES` | Extra resource attributes, `key=value` pairs |

The SDK reads any other standard `OTEL_*` variable itself. The sampler is parent-based and always on. Spans go out in batches, and metrics every 60 seconds. Exports run in the background. While the collector is down they retry, then drop the batch and log one line. No request waits on them, and the service starts and serves without the collector.

What each service records:

- **HTTP in.** The seven HTTP services wrap their handler with `otelhttp`. Each request gets a server span and RED metrics, named for the ServeMux pattern it matched, such as `GET /charge`, never the raw path. `/livez` and any path ending in `/healthz` get neither. The worker's and the scheduler's health servers serve nothing else, so they aren't instrumented.
- **HTTP out.** The gateway's proxies and the scheduler's client use `otelhttp`'s transport. Each call gets a client span and sends `traceparent`, so the service it calls joins the trace. Health checks through the gateway send none. The worker's client has the transport too, but its handlers call no service yet.
- **The gateway's routes.** `handleProxy` does its own prefix matching. Each prefix is also on the mux, with and without the trailing `/`, only so that spans and metrics say `GET /api/orders/` rather than `GET /`.
- **Service Bus.** order, payment and shipping send each event in a producer span, `send order-events`, and put its context in the message's application properties as `traceparent`, `tracestate` and `baggage`. The worker starts a consumer span, `process order-events`, for each message, with that context as its parent. The trace runs from the request that sent the event into the worker. Both carry the queue's name and the operation. The worker's also carries the message ID and delivery count. Neither carries the body.
- **The scheduler.** Each job run is one span, named for the job, such as `expire_reservations`. Its calls to order-service and inventory-service sit under it.

The metrics are `http.server.request.duration` and `http.client.request.duration`. Their attributes are the method, status code, route (server side), scheme, protocol and server address, so no user, order or raw path ever becomes a metric series (O9). The server duration also drops `server.address` and `server.port`, which come from the caller's Host header at the public gateway. The request and response body size histograms are dropped to keep ingest small. Before export, every span loses `url.full`, `url.path`, `url.query`, `client.address` and `user_agent.original`, which `otelhttp` records by default. A path or query can hold an email, as in `/balance/{customer_id}` or `?recipient=`, and the address and user agent identify the caller. The span name keeps the route. Error text goes too, since a `*url.Error` holds the whole URL. Each exception event loses its message and stack trace. The status keeps its code but not its description.

The gateway accepts a `traceparent` from its caller and continues that trace, so one test can put an order, its payment and its shipment in a single trace. A caller can also send a `traceparent` that isn't sampled, and its requests aren't traced. The gateway drops a caller's `baggage` header before anything reads it, so caller data can't ride through every service and into the queue.

## Services

<!--
Template for each entry. Copy it and keep the headings. Write "none" for an empty field.

### service-name

Purpose in one line.

| | |
|---|---|
| **Language** | |
| **Port** | `PORT`, default |
| **Health** | liveness and readiness paths, and what readiness checks |
| **Called by** | |

**Endpoints**

| Method | Path | Purpose |
|---|---|---|

**Environment variables**

| Variable | Required | Default | Secret | Notes |
|---|---|---|---|---|

**Data:** tables owned, read or written.

**Events:** published and consumed, with where in the code.

**Outbound calls:** other services this one calls over HTTP.

**Notes:** anything that affects the platform build.
-->

### order-service

Order lifecycle and the status state machine.

|               |                                                                                 |
| ------------- | ------------------------------------------------------------------------------- |
| **Language**  | Go 1.27, `lib/pq`, `azservicebus`, `azidentity`                                 |
| **Port**      | `PORT`, default `8081`                                                          |
| **Health**    | `/livez` always 200. `/healthz` pings Postgres, 503 if it fails. Its `servicebus` field is `ok`, `degraded` (the last sender link check failed) or `disabled` (Service Bus not configured), and Service Bus never fails it |
| **Called by** | api-gateway (proxies `/api/orders`), scheduler (`PUT /status`), worker (intends to `PUT /status`, stubbed) |

**Endpoints**

| Method | Path                 | Purpose                                                                                        |
| ------ | -------------------- | ---------------------------------------------------------------------------------------------- |
| GET    | `/`                  | List the caller's orders. Admin and service callers get every order                            |
| GET    | `/{id}`              | Get one order. 404 if it belongs to another customer, unless the caller is admin or service    |
| POST   | `/`                  | Create an order, publishes `order.created`                                                     |
| PUT    | `/status`            | Move an order to a new status if the state machine allows it, publishes `order.status_changed`. 404 for another customer's order, and 403 for a customer's move other than `cancelled`, unless the caller is admin or service |
| GET    | `/livez`, `/healthz` | Health                                                                                         |

**Environment variables**

| Variable                       | Required         | Default | Secret | Notes                                                                                                                                                     |
| ------------------------------ | ---------------- | ------- | ------ | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `DATABASE_URL`                 | Yes              | none    | Yes    | Exits on startup if unset                                                                                                                                 |
| `PORT`                         | No               | `8081`  | No     |                                                                                                                                                           |
| `SERVICEBUS_QUEUE`             | Yes              | none    | No     | Queue name. Exits on startup if unset. Compose sets `order-events`                                                                                        |
| `SERVICEBUS_CONNECTION_STRING` | One of these two | none    | Yes    | Local emulator only. Used in place of `SERVICEBUS_NAMESPACE` when set. Exits on startup if both are unset. Compose uses the emulator's fixed local string |
| `SERVICEBUS_NAMESPACE`         | One of these two | none    | No     | Fully qualified namespace, such as `sb-x.servicebus.windows.net`. Authenticates with `DefaultAzureCredential` (Workload Identity in AKS)                  |

**Data:** creates `orders` and `order_events` in `migrate()` at startup with `CREATE TABLE IF NOT EXISTS`. It is the only service that inserts into them. Every create and status change writes an `order_events` row. It is not the only writer: scheduler DELETEs `order_events` rows older than 90 days. scheduler and dashboard-api read `orders`.

**Events:** publishes `order.created` (in `createOrder`) and `order.status_changed` (in `handleUpdateStatus`) through `publishEvent`. Consumes nothing.

**Outbound calls:** none.

**Notes:**

- `publishEvent` sends the `{type, payload, timestamp}` JSON to Service Bus, with `Subject` set to the event type. The sender is created once at startup. A failed send is logged and the request still succeeds, so an event is lost if the bus is down. There is no outbox.
- Schema migrations run on every pod start. Relevant to P5-04.
- A schema change to `orders` also touches scheduler and dashboard-api.
- Every path except `/livez` and `/healthz` returns 401 without `X-User-Email`. Access follows [Identity and roles](#identity-and-roles). A customer can only cancel their own order through `PUT /status`.

### api-gateway

Public entry point. Issues JWTs, rate limits and proxies to the backend services.

|               |                                                                                                    |
| ------------- | -------------------------------------------------------------------------------------------------- |
| **Language**  | Go 1.27, `go-redis/v8`, `golang-jwt/v5`                                                            |
| **Port**      | `PORT`, default `8080`                                                                             |
| **Health**    | `/livez` always 200. `/healthz` returns 200 `ok` until SIGTERM. Its `redis` field is `ok`, `degraded` (rate limiting is off) or `disabled` (no `REDIS_URL`), and Redis never fails it. A failed Redis ping at startup leaves `degraded` until restart. The ping is bounded at 300ms and skipped while shutting down. It does not check the upstreams |
| **Called by** | none. Clients and the dashboard UI call it                                                         |

**Endpoints**

| Method | Path                                                                                                                  | Purpose                                                                       |
| ------ | --------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------- |
| POST   | `/auth/login`                                                                                                         | Return a 24-hour JWT for any email and password. An email in `ADMIN_EMAILS` needs `ADMIN_PASSWORD`, or gets 401 |
| POST   | `/auth/register`                                                                                                      | Return a 24-hour JWT. Needs an email and password. Stores nothing. An email in `ADMIN_EMAILS` needs `ADMIN_PASSWORD`, as on login |
| Any    | `/api/orders/*`, `/api/inventory/*`, `/api/payments/*`, `/api/notifications/*`, `/api/shipping/*`, `/api/dashboard/*` | Rate limit, check the JWT, strip the prefix and proxy to the matching service |
| GET    | `/`                                                                                                                   | The dashboard UI page, proxied from dashboard-api. No JWT check or rate limit |
| GET    | `/livez`, `/healthz`                                                                                                  | Health                                                                        |

**Environment variables**

| Variable                                                                                                                                         | Required | Default                   | Secret | Notes                                                                                               |
| ------------------------------------------------------------------------------------------------------------------------------------------------ | -------- | ------------------------- | ------ | --------------------------------------------------------------------------------------------------- |
| `JWT_SECRET`                                                                                                                                     | Yes      | none                      | Yes    | HS256 signing key. Exits on startup if unset                                                        |
| `ADMIN_EMAILS` | No | none | No | Comma-separated emails whose tokens carry role `admin`, matched without case. Compose sets `admin@platform.local`, the dashboard UI's login. AKS sets it from P9-12c |
| `ADMIN_PASSWORD` | No | none | Yes | The password for the emails in `ADMIN_EMAILS`, compared in constant time. Unset means they cannot log in, which the gateway logs once at startup. Compose sets `local-dev-admin`. On AKS it comes from the Key Vault secret `admin-password` |
| `REDIS_URL`                                                                                                                                      | No       | none                      | No     | Rate limiting is off if unset, invalid or unreachable at startup. The compose value has no password |
| `PORT`                                                                                                                                           | No       | `8080`                    | No     |                                                                                                     |
| `TRUSTED_PROXIES`                                                                                                                                | No       | none                      | No     | Comma-separated CIDRs of proxies, such as Traefik, whose `X-Forwarded-For` the rate limit trusts. Exits on startup if an entry is invalid. Not set in compose |
| `ORDER_SERVICE_URL`, `INVENTORY_SERVICE_URL`, `PAYMENT_SERVICE_URL`, `NOTIFICATION_SERVICE_URL`, `SHIPPING_SERVICE_URL`, `DASHBOARD_SERVICE_URL` | Yes      | none                      | No     | Proxy targets. Exits on startup if any is unset. Compose sets each, such as `http://order-service:8081` |

**Data:** no tables. Redis holds `rate:<ip>` counters that expire after a minute.

**Events:** none.

**Outbound calls:** reverse proxy to order-service, inventory-service, payment-service, notification-service, shipping-service and dashboard-api. dashboard-api also serves the UI page at `/`.

**Notes:**

- Login and register accept any credentials except for an email in `ADMIN_EMAILS`. There is no user store. An admin email with `ADMIN_PASSWORD` gets role `admin`. With any other password it gets 401 and no token. A customer token would not do: it would own the orders the dashboard creates as admin. Every other email gets role `customer`.
- These paths skip the JWT check: `/healthz`, `/auth/*`, `/api/shipping/webhook` and any path ending in `/healthz`.
- The gateway drops any `X-User-Email` or `X-User-Role` the client sends. With a valid JWT, it sets `X-User-Email` from `sub` and `X-User-Role` from `role`. order-service, inventory-service, payment-service, notification-service and shipping-service return 401 without `X-User-Email`, except on `/livez`, `/healthz` and shipping's `/webhook`. They trust both headers as given and apply [Identity and roles](#identity-and-roles). Only the gateway and internal callers should reach the backends (P6-08).
- The rate limit is 100 requests a minute per client IP. The IP is the TCP peer address without the port. When the peer is in `TRUSTED_PROXIES`, the IP is the right-most `X-Forwarded-For` entry that is not itself a trusted proxy, so a client cannot choose its own counter. With `TRUSTED_PROXIES` unset, the header is ignored.
- `/api/dashboard/*` reaches dashboard-api as `/dashboard/*`. The gateway strips `/api/dashboard` and the proxy target ends in `/dashboard`.

### inventory-service

Product catalogue and stock reservations.

|               |                                                                                                       |
| ------------- | ----------------------------------------------------------------------------------------------------- |
| **Language**  | Go 1.27, `lib/pq`                                                                                     |
| **Port**      | `PORT`, default `8082`                                                                                |
| **Health**    | `/livez` always 200. `/healthz` pings Postgres, 503 if it fails                                       |
| **Called by** | api-gateway (proxies `/api/inventory`), scheduler (`POST /release` and `POST /fulfil`), worker (intends `POST /reserve` and `POST /release`, stubbed) |

**Endpoints**

| Method | Path                 | Purpose                                                                                            |
| ------ | -------------------- | -------------------------------------------------------------------------------------------------- |
| GET    | `/products`          | List up to 100 products by name, with available stock                                              |
| POST   | `/products`          | Create a product. Admin only. `id`, `name` and `sku` are required and trimmed, and `id` cannot contain `/` or be `.` or `..`. `price` and `stock` must not be negative. A create that breaks any of these rules gets 400. A duplicate `id` or `sku` gets 409, and a value the schema rejects, such as one too long or out of range, gets 400. The database's error text goes to the log, never the response |
| Any    | `/products/{id}`     | Get one product                                                                                    |
| POST   | `/reserve`           | Reserve stock for an order in one transaction with row locks. An item `quantity` below 1 returns 400 before any lock. Each reservation gets an `expires_at` 15 minutes out, but the scheduler expires it only if its order row does not exist or, as a backstop, its order is still `pending` 2 hours after it was created. Any other order's reservation is held until the order ships, is delivered or is cancelled. Admin and service only |
| POST   | `/release`           | Release an order's active reservations. It marks them `released` with a conditional UPDATE before returning their stock, so a reservation the scheduler expires at the same time is returned once. Admin and service only |
| POST   | `/fulfil`            | Fulfil an order's active reservations once it has shipped (#134). It marks them `fulfilled` with the same conditional UPDATE, then takes each quantity off both `stock` and `reserved`, in one transaction. A repeat call claims nothing and changes no stock. Answers `{"order_id", "fulfilled": n}`. Admin and service only |
| Any    | `/low-stock`         | Products with under 10 available                                                                   |
| GET    | `/livez`, `/healthz` | Health                                                                                             |

**Environment variables**

| Variable       | Required | Default | Secret | Notes                                                                        |
| -------------- | -------- | ------- | ------ | ---------------------------------------------------------------------------- |
| `DATABASE_URL` | Yes      | none    | Yes    | Exits on startup if unset. Compose points it at the shared `orders` database |
| `PORT`         | No       | `8082`  | No     |                                                                              |

**Data:** creates `products` and `reservations` in `migrate()` at startup and writes both. scheduler also UPDATEs both to expire reservations. dashboard-api reads `products`.

**Events:** none.

**Outbound calls:** none.

**Notes:**

- Reservation expiry and settling rely on scheduler's `expire_reservations` job. This service never expires reservations or deducts stock on its own: the scheduler calls `/fulfil` for shipped and delivered orders and `/release` for cancelled ones, and expires only reservations whose order row does not exist or whose order is still `pending` 2 hours after it was created. A reservation's status is `active`, `released`, `expired` or `fulfilled`.
- Only `admin` can create products. Only `admin` and `service` can reserve, release or fulfil stock. See [Identity and roles](#identity-and-roles).
- Schema migrations run on every pod start.

### payment-service

Simulated charges and refunds, with a double-entry ledger.

|               |                                                                                                                                       |
| ------------- | ------------------------------------------------------------------------------------------------------------------------------------- |
| **Language**  | Go 1.27, `lib/pq`, `azservicebus`, `azidentity`                                                                                       |
| **Port**      | `PORT`, default `8083`                                                                                                                |
| **Health**    | `/livez` always 200. `/healthz` pings Postgres, 503 if it fails. Its `servicebus` field is `ok`, `degraded` (the last sender link check failed) or `disabled` (Service Bus not configured), and Service Bus never fails it |
| **Called by** | api-gateway (proxies `/api/payments`), worker (intends `POST /charge` and `POST /refund`, stubbed), scheduler (comment only, no code) |

**Endpoints**

| Method | Path                     | Purpose                                                                                                                                                                       |
| ------ | ------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| POST   | `/charge`                | Simulate a charge that succeeds 9 times in 10. Writes the payment and, on success, two ledger rows. Publishes `payment.completed` or `payment.failed`. Returns 402 on failure. Admin and service only |
| POST   | `/refund`                | Refund a completed or partially refunded payment, in full or in part. Publishes `payment.refunded`. Admin and service only                                                                           |
| Any    | `/ledger`                | Latest 100 ledger entries. Customers get only entries for their own payments                                                                                                  |
| Any    | `/balance/{customer_id}` | Charged, refunded and net totals for one customer. 403 for a customer asking for someone else's                                                                              |
| GET    | `/livez`, `/healthz`     | Health                                                                                                                                                                        |

**Environment variables**

| Variable                       | Required         | Default | Secret | Notes                                                                                                                                                     |
| ------------------------------ | ---------------- | ------- | ------ | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `DATABASE_URL`                 | Yes              | none    | Yes    | Exits on startup if unset. Compose points it at the shared `orders` database                                                                              |
| `PORT`                         | No               | `8083`  | No     |                                                                                                                                                           |
| `SERVICEBUS_QUEUE`             | Yes              | none    | No     | Queue name. Exits on startup if unset. Compose sets `order-events`                                                                                        |
| `SERVICEBUS_CONNECTION_STRING` | One of these two | none    | Yes    | Local emulator only. Used in place of `SERVICEBUS_NAMESPACE` when set. Exits on startup if both are unset. Compose uses the emulator's fixed local string |
| `SERVICEBUS_NAMESPACE`         | One of these two | none    | No     | Fully qualified namespace, such as `sb-x.servicebus.windows.net`. Authenticates with `DefaultAzureCredential` (Workload Identity in AKS)                  |

**Data:** creates `payments` and `ledger_entries` in `migrate()` at startup and writes both. scheduler and dashboard-api read `payments`.

**Events:** publishes `payment.completed` and `payment.failed` (in `handleCharge`, as `"payment." + status`) and `payment.refunded` (in `handleRefund`) through `publishEvent`. Consumes nothing.

**Outbound calls:** none.

**Notes:**

- `publishEvent` works as in order-service.
- No payment provider. `rand.Intn(10)` decides success, so there is no provider key to manage.
- `/charge` returns 500 and publishes nothing if a ledger insert or the commit fails.
- `/refund` locks the original payment with `SELECT ... FOR UPDATE` inside its transaction, so concurrent refunds of one payment run one at a time. A `partially_refunded` payment can be refunded again, up to the original amount minus earlier refunds. The amount is rounded to pence first. An amount that is missing or above what is left is capped to it, and a positive amount under half a penny returns 400. A refund row cannot itself be refunded. A failed ledger insert or status update returns 500 and publishes nothing.
- Schema migrations run on every pod start.

### notification-service

Simulated email and SMS sends from stored templates.

|               |                                                                                                                       |
| ------------- | --------------------------------------------------------------------------------------------------------------------- |
| **Language**  | Go 1.27, `lib/pq`                                                                                                     |
| **Port**      | `PORT`, default `8084`                                                                                                |
| **Health**    | `/livez` always 200. `/healthz` pings Postgres, 503 if it fails                                                       |
| **Called by** | api-gateway (proxies `/api/notifications`), worker (intends `POST /send`, stubbed), scheduler (comment only, no code) |

**Endpoints**

| Method | Path                 | Purpose                                                             |
| ------ | -------------------- | ------------------------------------------------------------------- |
| POST   | `/send`              | Look up and render the template, record the notification as `sent` and log it. Admin and service only |
| Any    | `/history`           | Latest 50 notifications, filtered by the `recipient` query if given. Customers get only their own, and 403 for another `recipient` |
| Any    | `/templates`         | List templates                                                      |
| GET    | `/livez`, `/healthz` | Health                                                              |

**Environment variables**

| Variable       | Required | Default | Secret | Notes                                                                        |
| -------------- | -------- | ------- | ------ | ---------------------------------------------------------------------------- |
| `DATABASE_URL` | Yes      | none    | Yes    | Exits on startup if unset. Compose points it at the shared `orders` database |
| `PORT`         | No       | `8084`  | No     |                                                                              |

**Data:** creates `notifications` and `notification_templates` in `migrate()` at startup and writes both. It seeds seven templates with `ON CONFLICT DO NOTHING`. No other service touches either table.

**Events:** none.

**Outbound calls:** none.

**Notes:**

- Nothing is sent. There is no SES, SNS or other provider, so no provider credentials yet.
- `/send` renders the stored subject and body with Go's `text/template`, filling placeholders such as `{{.OrderID}}` from the request's `data` object, whose keys must match the placeholder names. Numbers render as written in the request, such as `12.50`. A placeholder with no value in `data` returns 400. An unknown template name is used as the subject and body without rendering. The request data also goes into `metadata`.
- Schema migrations and template seeding run on every pod start.

### shipping-service

Shipments, tracking and carrier status webhooks.

|               |                                                                                                                         |
| ------------- | ----------------------------------------------------------------------------------------------------------------------- |
| **Language**  | Go 1.27, `lib/pq`, `azservicebus`, `azidentity`                                                                         |
| **Port**      | `PORT`, default `8085`                                                                                                  |
| **Health**    | `/livez` always 200. `/healthz` pings Postgres, 503 if it fails. Its `servicebus` field is `ok`, `degraded` (the last sender link check failed) or `disabled` (Service Bus not configured), and Service Bus never fails it |
| **Called by** | api-gateway (proxies `/api/shipping`, with `/api/shipping/webhook` public), worker (intends `POST /shipments`, stubbed) |

**Endpoints**

| Method | Path                       | Purpose                                                                                              |
| ------ | -------------------------- | ---------------------------------------------------------------------------------------------------- |
| GET    | `/shipments`               | Latest 100 shipments. Customers get only shipments for their own orders                              |
| POST   | `/shipments`               | Create a shipment with a generated tracking number. Publishes `shipment.created`. Admin and service only |
| Any    | `/shipments/{id}`          | Get one shipment. 404 for another customer's, unless the caller is admin or service                  |
| Any    | `/track/{tracking_number}` | Current status and tracking events                                                                   |
| POST   | `/webhook`                 | Carrier status update. Checks `X-Webhook-Secret`, updates the shipment, adds a tracking event and publishes `shipment.<status>` |
| GET    | `/livez`, `/healthz`       | Health                                                                                               |

**Environment variables**

| Variable                       | Required         | Default | Secret | Notes                                                                                                                                                     |
| ------------------------------ | ---------------- | ------- | ------ | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `DATABASE_URL`                 | Yes              | none    | Yes    | Exits on startup if unset. Compose points it at the shared `orders` database                                                                              |
| `PORT`                         | No               | `8085`  | No     |                                                                                                                                                           |
| `SHIPPING_WEBHOOK_SECRET`      | No               | none    | Yes    | Shared secret carriers send in `X-Webhook-Secret`. If unset, `/webhook` rejects every request. Compose sets a local value                                 |
| `SERVICEBUS_QUEUE`             | Yes              | none    | No     | Queue name. Exits on startup if unset. Compose sets `order-events`                                                                                        |
| `SERVICEBUS_CONNECTION_STRING` | One of these two | none    | Yes    | Local emulator only. Used in place of `SERVICEBUS_NAMESPACE` when set. Exits on startup if both are unset. Compose uses the emulator's fixed local string |
| `SERVICEBUS_NAMESPACE`         | One of these two | none    | No     | Fully qualified namespace, such as `sb-x.servicebus.windows.net`. Authenticates with `DefaultAzureCredential` (Workload Identity in AKS)                  |

**Data:** creates `shipments` and `tracking_events` in `migrate()` at startup and writes both. Reads `orders.customer_id` to scope shipments to a customer. dashboard-api reads `shipments`.

**Events:** publishes `shipment.created` (in `createShipment`) and `shipment.<status>` (in `handleCarrierWebhook`) through `publishEvent`. The status comes from the webhook body and must be `label_created`, `in_transit`, `delivered` or `cancelled`. Consumes nothing.

**Outbound calls:** none.

**Notes:**

- `publishEvent` works as in order-service.
- The gateway lets the webhook through without a JWT. The service returns 401 unless `X-Webhook-Secret` matches `SHIPPING_WEBHOOK_SECRET`, compared in constant time, and 400 for a status outside the four above. It is a shared secret, not a signature over the body.
- No carrier API. Tracking numbers are generated locally.
- Schema migrations run on every pod start.

### worker

Event consumer meant to drive the order flow across services. It receives from Service Bus, but its handlers only log.

|               |                                                                                      |
| ------------- | ------------------------------------------------------------------------------------ |
| **Language**  | Go 1.27, `azservicebus`, `azidentity`                                                |
| **Port**      | No `PORT`. Health server on `HEALTH_PORT`, default `8090`. Compose publishes no port |
| **Health**    | `/livez` always 200. `/healthz` returns 503 while the last receiver link check failed |
| **Called by** | none                                                                                 |

**Endpoints**

| Method | Path                 | Purpose |
| ------ | -------------------- | ------- |
| GET    | `/livez`, `/healthz` | Health  |

**Environment variables**

| Variable                                                                                                                | Required         | Default                   | Secret | Notes                                                                                                                                    |
| ----------------------------------------------------------------------------------------------------------------------- | ---------------- | ------------------------- | ------ | ---------------------------------------------------------------------------------------------------------------------------------------- |
| `SERVICEBUS_QUEUE`                                                                                                      | Yes              | none                      | No     | Exits on startup if unset. Compose sets `order-events`                                                                                   |
| `SERVICEBUS_CONNECTION_STRING`                                                                                          | One of these two | none                      | Yes    | Local emulator only. Used in place of `SERVICEBUS_NAMESPACE` when set. Exits on startup if both are unset                                |
| `SERVICEBUS_NAMESPACE`                                                                                                  | One of these two | none                      | No     | Fully qualified namespace, such as `sb-x.servicebus.windows.net`. Authenticates with `DefaultAzureCredential` (Workload Identity in AKS) |
| `HEALTH_PORT`                                                                                                           | No               | `8090`                    | No     | Not set in compose                                                                                                                       |
| `ORDER_SERVICE_URL`, `INVENTORY_SERVICE_URL`, `PAYMENT_SERVICE_URL`, `NOTIFICATION_SERVICE_URL`, `SHIPPING_SERVICE_URL` | Yes              | none                      | No     | Exits on startup if any is unset. Read into a map that no code uses yet |

**Data:** none.

**Events:** consumes through the `handleEvent` switch: `order.created`, `order.status_changed` (branches on `new_status`: `processing`, `shipped`, `delivered`, `cancelled`), `payment.completed`, `payment.failed`, `shipment.created` and `shipment.delivered`. Every case only logs. Other types, such as `payment.refunded`, hit the default and are skipped. Publishes nothing.

**Outbound calls:** none implemented. Comments describe calls to inventory-service (`/reserve`, `/release`), payment-service (`/charge`, `/refund`), notification-service (`/send`), shipping-service (`/shipments`) and order-service (`PUT /status`). The HTTP client is created but unused.

**Notes:**

- Receives up to 10 messages at a time in PeekLock mode. A message is completed when `handleEvent` succeeds and abandoned on any failure, including a body that does not parse.
- Compose runs the Service Bus emulator. Its queue dead-letters a message after 3 deliveries and on expiry (`servicebus-emulator/Config.json`).
- No database.

### scheduler

Timed background jobs that work directly on other services' tables.

|               |                                                                                      |
| ------------- | ------------------------------------------------------------------------------------ |
| **Language**  | Go 1.27, `lib/pq`                                                                    |
| **Port**      | No `PORT`. Health server on `HEALTH_PORT`, default `8091`. Compose publishes no port |
| **Health**    | `/livez` always 200. `/healthz` pings Postgres, 503 if it fails                      |
| **Called by** | none                                                                                 |

**Endpoints**

| Method | Path                 | Purpose |
| ------ | -------------------- | ------- |
| GET    | `/livez`, `/healthz` | Health  |

**Environment variables**

| Variable       | Required | Default | Secret | Notes                                                                        |
| -------------- | -------- | ------- | ------ | ---------------------------------------------------------------------------- |
| `DATABASE_URL` | Yes      | none    | Yes    | Exits on startup if unset. Compose points it at the shared `orders` database |
| `HEALTH_PORT`  | No       | `8091`  | No     | Not set in compose                                                           |
| `ORDER_SERVICE_URL`, `INVENTORY_SERVICE_URL` | Yes | none | No | For cancelling abandoned orders and settling reservations. Exits on startup if either is unset |
| `SHUTDOWN_TIMEOUT` | No | `20s` | No | How long SIGTERM waits for a running job. Exits on startup if it is not a Go duration. Not set in compose |

**Data:** creates nothing and runs no migrations. UPDATEs `products` and `reservations` (expiry). DELETEs from `order_events`. Reads `orders`, `reservations` and `payments`.

**Events:** none directly. Cancelling through order-service publishes `order.status_changed`.

**Outbound calls:** order-service `PUT /status` to cancel abandoned orders, and inventory-service `POST /fulfil` and `POST /release` to settle reservations, sent with `X-User-Email: scheduler` and `X-User-Role: service`. Comments mention payment-service `/charge` for retries and notification-service for the digest, with no code.

**Notes:**

- Each job runs once at startup and then on a ticker:
  - `expire_reservations`, every minute, expires and then settles reservations by their order's status (#134). Expiry goes first since it needs only the database, so a slow inventory-service cannot hold it up. Every order that exists keeps its reservation until it ships, is delivered or is cancelled:
    - Shipped or delivered: it calls inventory-service's `POST /fulfil`, which takes the quantity off `stock` and `reserved` once.
    - Cancelled: it calls `POST /release`, which returns the stock.
    - Pending, confirmed or processing: the reservation is held. A pending order's is released once the order is cancelled, by the customer, an admin or `abandoned_carts` after 30 minutes, so an abandoned cart holds its stock for about 30 to 36 minutes. A paid order keeps its stock until it ships.
    - No order row, and past `expires_at`: it expires the reservation itself in `products` and `reservations`, one transaction per reservation, and logs `Expired N reservations with no order`. It moves the reservation from `active` to `expired` with a conditional UPDATE that checks its condition again, so overlapping runs return its stock once.
    - Still `pending` 2 hours after the order was created, or `pending` with no `created_at`, which `abandoned_carts` never cancels, and past `expires_at`: it expires the reservation the same way, as a backstop for an `abandoned_carts` that fails to cancel. It counts these apart and logs `WARNING: Expired N reservations of orders pending over 120 minutes: abandoned_carts may be failing`. The 2 hours is 4 times the 30-minute cutoff, so `abandoned_carts` has had 18 runs to cancel the order first and a backstop expiry means it is failing, not late. An order confirmed after its reservation expired this way ships without one and deducts nothing.
    - A failed call or reservation is logged and retried on the next run. An order with no active reservation deducts nothing. The job keeps its old name, which its span and the runbooks use.
  - `abandoned_carts`, every 5 minutes: cancels `pending` orders older than 30 minutes through order-service's `PUT /status`. If the cancel fails, the order stays `pending` and the next run retries it. This cancel is what ends an abandoned cart's reservation, but the job doesn't release the stock itself. The next `expire_reservations` run does, as for any cancelled order, keyed on the order's status at that moment, so the stock comes back up to a minute after the cancel. order-service doesn't check the status it read before writing the new one, so a confirm racing the cancel can land after it and win. If the confirm lands before the next settle run, the order keeps its reservation, which a release here would have taken. If it lands after that run has released the cancelled order's reservation, the order ends up confirmed with no reservation and deducts nothing when it ships. That lost update in order-service is a separate issue.
  - `retry_failed_payments`, every 15 minutes: counts failed payments from the last hour and logs the count. It retries nothing.
  - `daily_digest`, every hour: logs order and revenue counts.
  - `cleanup_old_events`, every 30 minutes: deletes `order_events` rows older than 90 days.
- No locking or leader election. Every replica runs every job, so run one replica.
- It needs the tables that order-service, inventory-service and payment-service create. Until they exist, most jobs log query errors.
- A schema change in those three services needs a scheduler check.

### dashboard-api

Admin dashboard UI and read-only analytics over the shared database.

|               |                                                                                                          |
| ------------- | -------------------------------------------------------------------------------------------------------- |
| **Language**  | Go 1.27, `lib/pq`. The UI is embedded from `static/`                                                     |
| **Port**      | `PORT`, default `8086`                                                                                   |
| **Health**    | `/livez` always 200. `/healthz` and `/dashboard/healthz` ping Postgres, 503 if it fails                  |
| **Called by** | api-gateway (proxies `/api/dashboard/*` to `/dashboard/*`, and `/` for the UI page) |

**Endpoints**

| Method | Path                                       | Purpose                                                     |
| ------ | ------------------------------------------ | ----------------------------------------------------------- |
| Any    | `/dashboard/summary`                       | Headline counts for orders, revenue, stock and shipments    |
| Any    | `/dashboard/orders/stats`                  | Orders and order value per day for the last 30 days         |
| Any    | `/dashboard/revenue`                       | Charges, refunds, net and daily revenue for the last 7 days |
| Any    | `/dashboard/inventory/alerts`              | Products with under 10 available                            |
| Any    | `/dashboard/shipping/overview`             | Shipments by status and carrier, and average delivery hours |
| GET    | `/`                                        | Static UI (`static/index.html`)                             |
| GET    | `/livez`, `/healthz`, `/dashboard/healthz` | Health                                                      |

**Environment variables**

| Variable       | Required | Default | Secret | Notes                                                                        |
| -------------- | -------- | ------- | ------ | ---------------------------------------------------------------------------- |
| `DATABASE_URL` | Yes      | none    | Yes    | Exits on startup if unset. Compose points it at the shared `orders` database |
| `PORT`         | No       | `8086`  | No     |                                                                              |

**Data:** creates and writes nothing. Reads `orders`, `payments`, `products` and `shipments`.

**Events:** none.

**Outbound calls:** none from the server. The UI calls its own origin (`window.location.origin`) for `/auth/login` and `/api/*`, including `/api/dashboard/*`, with the JWT from its login. With no saved admin token, the UI shows a login form for `admin@platform.local` and asks for the admin password. It keeps the token, not the password. On a 401 from `/api/*`, the UI drops its saved token, shows the form again and retries the call once after the login. On load, it also drops a saved token whose `role` claim is not `admin`, since the dashboard data would return 403.

**Notes:**

- The UI loads from api-gateway at `/`, so one origin serves the page, `/auth/*` and `/api/*`. The ingress or HTTPRoute sends every path to api-gateway and none to dashboard-api. Under compose, open the UI at `http://localhost:8080/`.
- The UI escapes every value from the server before it goes into the page. A stored value such as a `customer_id` that holds HTML shows as text. The page has no Content-Security-Policy, because its script and `onclick` handlers are inline and a policy that blocks inline script would break it.
- `/dashboard/*`, except `/dashboard/healthz`, returns 401 without `X-User-Email`, as on the other backends, and 403 unless `X-User-Role` is `admin`. Through the gateway that means a valid JWT from a login with an email in `ADMIN_EMAILS` and `ADMIN_PASSWORD`. Anything that reaches dashboard-api directly can forge the headers, so only the gateway should reach it (P6-08).
- It reads four tables that four other services own. A schema change there needs a dashboard check.
