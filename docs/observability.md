# Observability stack comparison

**TL;DR:** The cluster sends about 97 MB of telemetry an hour, about 21 GB a month at its working hours, all of it metrics and traces. That fits the free tier of New Relic, the chosen stack, so it costs nothing for one engineer. At this volume the data is nearly free everywhere. What differs is the price per user, and with five users New Relic is the dearest listed option at $406 a month against $35 for Grafana Cloud and $92.50 for Azure Managed Prometheus with Managed Grafana. The Observability ADR picks Azure Managed Prometheus with Grafana for a real team: PromQL and Grafana dashboards carry over, metrics stay 18 months, and users cost $6 each. Grafana Cloud is cheaper still at this size and keeps the same query language. Every price below was checked on 6 December 2026.

## What we send

| Measure | Value | Source |
| --- | --- | --- |
| Ingest, whole account | About 97 MB an hour | Measured on 4 December 2026 with New Relic's `bytecountestimate()` over 10 steady minutes ([otel-collector](../k8s/otel-collector/README.md#keeping-ingest-small-o9)) |
| Data points | About 2,700 a minute, so about 2,700 active series at one point a minute | The same measurement |
| Working hours | 220 a month: 10 hours a day on 22 days | The collector README's assumption. The cluster is destroyed each evening |
| Ingest a month | About 21 GB (97 MB times 220 hours) | Arithmetic |
| Metric samples a month | About 35.6 million (2,700 a minute times 60 times 220) | Arithmetic |
| Logs | None. The collector sends no logs | [otel-collector](../k8s/otel-collector/README.md) |
| Nodes | Six, so six hosts for per-host pricing | The collector runs one agent a node ([Quotas](../k8s/apps/README.md#quotas)) |

## Cost at this scale

Monthly, in US dollars. "One engineer" is one user. "Team of five" is five people who build dashboards and alerts. Azure prices are for UK South.

| Option | One engineer | Team of five | How it is priced | Sources, accessed 6 December 2026 |
| --- | --- | --- | --- | --- |
| New Relic (chosen) | $0. 21 GB is inside the 100 GB free tier, with one free full user | $406: $10 for the first full user and $99 for each of four more, on Standard | 100 GB a month free, then $0.40 a GB (original data) or $0.60 (Data Plus), plus users | [New Relic pricing](https://newrelic.com/pricing) |
| Azure Managed Prometheus with Azure Managed Grafana | $68.50: $62.50 for a Standard X1 Grafana instance (two units at $0.042808 an hour), $6 for the user, and under $1 of samples | $92.50 | $0.16 per 10 million samples ingested on the `Metrics ingestion` meter, or $0.11 on the `Metric Samples Ingested` meter. Either is under $1 here. Grafana Standard by the hour plus $6 per active user. Grafana Essential (preview) has no instance charge, only $6 a user | [Retail Prices API: metric samples](https://prices.azure.com/api/retail/prices?$filter=armRegionName%20eq%20%27uksouth%27%20and%20contains%28meterName,%27samples%27%29), [Retail Prices API: Managed Grafana](https://prices.azure.com/api/retail/prices?$filter=armRegionName%20eq%20%27uksouth%27%20and%20contains%28productName,%27Grafana%27%29), [Managed Grafana pricing](https://azure.microsoft.com/en-gb/pricing/details/managed-grafana/) |
| Grafana Cloud | $0 on Free: 10,000 active series, 50 GB of traces and 3 users included | $35 on Pro: $19 with 3 users included, plus $8 for each of two more | Pro: $6.50 per 1,000 active series and $0.55 a GB for logs or traces (processing, write and retain) past the included amounts | [Grafana Cloud pricing](https://grafana.com/pricing/) |
| Datadog | $152 with annual billing, $180 on demand: six hosts of Infrastructure Pro at $15 ($18), and APM on the two nodes that run the services at $31 ($36). Custom metrics extra | As for one engineer. The page lists no per-user charge | Per host, counted hourly. The bill uses the highest count in the lower 99% of hours, so a cluster that runs 30% of the month still pays for its daytime host count. 100 custom metrics per host included. If all ~2,700 series count as custom metrics, about 2,100 are over the 600 included, and the page gives no price for them | [Datadog pricing](https://www.datadoghq.com/pricing/), [Datadog billing](https://docs.datadoghq.com/account_management/billing/pricing/) |
| Self-hosted Prometheus, Grafana, Loki and Tempo | $32.53: a `Standard_D2s_v6` node at $0.117 an hour for 220 hours ($25.74), a P4 disk ($6.39) and 21 GB of hot blob storage at $0.0192 a GB. $92.20 if it runs all month | As for one engineer | No licence. Node capacity, disk and blob storage, plus the people to run it | [Retail Prices API: D2s v6](https://prices.azure.com/api/retail/prices?$filter=armRegionName%20eq%20%27uksouth%27%20and%20armSkuName%20eq%20%27Standard_D2s_v6%27%20and%20priceType%20eq%20%27Consumption%27), [Retail Prices API: P4 disk](https://prices.azure.com/api/retail/prices?$filter=armRegionName%20eq%20%27uksouth%27%20and%20skuName%20eq%20%27P4%20LRS%27%20and%20productName%20eq%20%27Premium%20SSD%20Managed%20Disks%27), [Retail Prices API: blob storage](https://prices.azure.com/api/retail/prices?$filter=armRegionName%20eq%20%27uksouth%27%20and%20skuName%20eq%20%27Hot%20LRS%27%20and%20productName%20eq%20%27Blob%20Storage%27) |

The Azure figures come from the Retail Prices API. The pricing pages confirm that ingestion includes 18 months of retention and that a Standard X1 instance is two units ([Azure Monitor pricing](https://azure.microsoft.com/en-gb/pricing/details/monitor/)).

## Logs, if we sent them

The collector sends no logs today. If the nine services and the AKS control plane sent logs, they would be priced like this:

| Option | Log price | Source, accessed 6 December 2026 |
| --- | --- | --- |
| New Relic | Inside the same 100 GB free tier, then $0.40 a GB | [New Relic pricing](https://newrelic.com/pricing) |
| Azure Log Analytics | Analytics Logs: first 5 GB a month free, then $2.88 a GB, 31 days included. Basic Logs: $0.625 a GB | [Retail Prices API: Log Analytics](https://prices.azure.com/api/retail/prices?$filter=serviceName%20eq%20%27Log%20Analytics%27%20and%20armRegionName%20eq%20%27uksouth%27), [Retail Prices API: Basic Logs](https://prices.azure.com/api/retail/prices?$filter=serviceName%20eq%20%27Azure%20Monitor%27%20and%20armRegionName%20eq%20%27uksouth%27%20and%20skuName%20eq%20%27Basic%20Logs%27), [Azure Monitor pricing](https://azure.microsoft.com/en-gb/pricing/details/monitor/) |
| Grafana Cloud | 50 GB a month included, then $0.55 a GB | [Grafana Cloud pricing](https://grafana.com/pricing/) |
| Datadog | $0.10 a GB ingested, plus $1.70 per million events indexed for 15 days | [Datadog pricing](https://www.datadoghq.com/pricing/) |
| Self-hosted Loki | Blob storage at $0.0192 a GB a month | [Retail Prices API: blob storage](https://prices.azure.com/api/retail/prices?$filter=armRegionName%20eq%20%27uksouth%27%20and%20skuName%20eq%20%27Hot%20LRS%27%20and%20productName%20eq%20%27Blob%20Storage%27) |

## Retention, ops burden and lock-in

| Option | Retention | Ops burden | Lock-in |
| --- | --- | --- | --- |
| New Relic | Metrics: raw points 30 days, aggregates 13 months. Spans 8 days. Logs 30 days ([New Relic data retention](https://docs.newrelic.com/docs/data-apis/manage-data/manage-data-retention/)) | Low. We run only the OpenTelemetry Collector | High for dashboards and alerts, which are NRQL. Low for the data path: the services and collector speak OpenTelemetry, so only the exporter would change |
| Azure Managed Prometheus with Grafana | Metrics 18 months, included in the ingestion price | Low. Azure runs storage, scraping and Grafana | Medium. PromQL and Grafana dashboards move. The Azure Monitor workspace and its rules don't |
| Grafana Cloud | Free: 14 days. Pro: metrics 13 months, logs and traces 30 days | Low. Grafana Labs runs it | Low. PromQL, LogQL and Grafana dashboards are the same as self-hosted |
| Datadog | Metrics 15 months. Logs 15 days at the listed index price | Low. The Datadog Agent, or OpenTelemetry | High. Dashboards, monitors and queries are Datadog's own |
| Self-hosted | Limited by disk. Here the disk goes each evening unless it moves to the persistent root | High. We run upgrades, storage, HA, alert routing and four components | Low. All open source |

The retention figures come from the pages linked in the cost table, accessed 6 December 2026, apart from New Relic's, which links its own source. The ops burden and lock-in follow the [Observability](architecture-decisions.md#observability) ADR.

## The pick for a real team

For this one-engineer build, New Relic stays: it costs nothing at 21 GB a month and took one Helm chart for the collector ([Observability](architecture-decisions.md#observability)).

For a real team, the ADR picks Azure Managed Prometheus with Azure Managed Grafana. At five users it costs about $92.50 a month against New Relic's $406, and every extra person costs $6, not $99. Metrics stay 18 months. PromQL and Grafana dashboards move to any other Prometheus backend, and the services already export OpenTelemetry, so the switch changes the collector's exporter and the dashboards, not the code.

Grafana Cloud Pro would cost $35 for the same team, with the same query language and dashboards, and is the cheaper choice at this size. It puts the data with a third vendor rather than in the Azure subscription. Datadog costs $152 a month before its unpriced custom metrics, whether one person uses it or five, and its queries don't move. Self-hosting costs least in cash and most in time.
