# Logging Camp

Self-hosted monitoring in one binary, for teams with up to about 50 hosts. You get host metrics, log search, traces, uptime checks, dashboards and Slack alerts from one small server, with almost nothing to set up.

It's free for up to three hosts. Above that, companies pay [one flat price](#pricing), with no per-host bill and no sales calls.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/hosts-dark.png">
  <img src="docs/screenshots/hosts-light.png" alt="The Hosts page: six hosts with live CPU, memory, disk and load, one firing alert, and two pinned charts with deploy markers.">
</picture>

- **Agent.** Reads CPU, memory, swap, load, disk space, disk I/O and network from `/proc` every 10 seconds. It buffers points while the server is unreachable. It also ships log files, the systemd journal and Kubernetes pod logs.
- **Server.** Stores points in one SQLite file, and logs and traces in one SQLite file per day. It serves the dashboard and a JSON API, and evaluates alert rules.
- **Dashboard.** Shows a host list with live meters, a page of charts per host, an Explore view for any metric, a Logs page with search and live tail, a Traces page, an Uptime page, and an alerts page. Light and dark themes are included.
- **Pinned charts.** Any chart in Explore or Logs can be pinned to the Hosts page with one click, so the charts you check every day are on the first page you see. There is no dashboard editor to learn.
- **Structured logs.** JSON, logfmt, Laravel and access-log lines are split into fields you can search, such as `status:>=500` or `path:/api/*`. No parsing rules to write.
- **Charts from logs.** Any number in your logs can be charted, such as p95 of `duration_ms` split by route, so apps get latency charts without adding metrics.
- **Patterns.** Similar lines group together, so ten thousand near-identical lines become one row with a trend. Kinds of lines you haven't seen before are flagged as new.
- **Search that helps.** The search box suggests fields and their common values as you type. Searches can be saved and shared.
- **Uptime checks.** The server checks URLs and TCP ports on a schedule. It alerts when one fails twice in a row, or when an HTTPS certificate is about to expire.
- **Alerts on log searches.** Any search can page you in Slack when it matches too many lines, or too few.
- **Deploys on every chart.** A deploy script can mark a deploy with one curl command. Host restarts and new app versions are marked on their own, so a spike can be read against what changed just before it.
- **Everything linked.** A host's page shows its logs and marks errors on its charts. Clicking a chart opens the logs from that moment. A log line links to its host's metrics and to its trace.
- **Secrets masked.** Passwords, tokens, card numbers and the like are masked on the host, before they leave it.
- **OpenTelemetry.** Apps that export logs, metrics or traces over OTLP can send them straight to the server. Counters arrive as rates and histograms as percentiles, ready to chart.
- **Custom metrics.** Anything that can send an HTTP POST can push its own numbers, for example request rates or queue depth.

## Pricing

| | Up to 3 hosts | More than 3 hosts |
|---|---|---|
| Companies | Free | $490 a year, or about $41 a month, for any number of hosts. Renewing costs $245. |
| Personal use | Free | Free, with a key |
| Open source projects | Free | Free, with a key |

- **What a host is.** One machine that runs the agent: a server, a virtual machine or a Kubernetes node. How many sites or domains it serves makes no difference. Apps and scripts that send their own data don't count. A host that has been silent for an hour stops counting, so a replaced server makes room for the new one.
- **Every feature is free.** The number of hosts is the only difference.
- **A license doesn't switch off.** It includes every version released during its year, and you can run those for as long as you like, on any number of hosts. Renew it when you want newer versions. Security fixes go only into the newest version.
- **Free keys are for non-commercial use.** That means your own servers at home, or an open source project that isn't a company's product. There's no limit on hosts. A free key includes a year of updates like a paid one, and you can ask for another when it ends.
- **Refunds.** Ask within 30 days of buying and you get all of it back, for any reason.
- **Monitoring that works keeps working.** Without a license, a new host past the third is refused, and the Hosts page and the agent's log say so. Hosts the server already knows carry on.
- **One question, no tracking.** Without a key, the server never calls home. With one, it asks Polar, the payment service, whether the key is real: once when you add it, and once after each upgrade. It sends the key, and nothing about your hosts or data. If Polar can't be reached after an upgrade, the license keeps working. If your server has no internet access, ask for an offline key.

**[Buy a company license](https://buy.polar.sh/polar_cl_dUnh0NAYvuw4KQype0nUPZ146XdxS1j9LO7d22k13c1)** and you get your key as soon as you pay. Polar handles the payment and any sales tax. For a free key, an offline key or a question about licenses, email [hello@stravanlabs.com](mailto:hello@stravanlabs.com). Keep your key private: it works on any server, so don't post it in an issue.

To use a key, set `license_key` in the config file or `LOGGINGCAMP_LICENSE_KEY` in the server's environment, then restart the server. The Hosts page shows who it's licensed to and until when it includes updates.

## Quick start

Download the archive for your CPU from the [latest release](https://github.com/stravanlabs/logging-camp/releases/latest): `linux_amd64` for Intel and AMD, or `linux_arm64` for ARM. Unpack it and go into the folder it makes. Then start a server and an agent in two terminals:

```sh
LOGGINGCAMP_API_KEY=dev LOGGINGCAMP_UI_USERNAME=admin LOGGINGCAMP_UI_PASSWORD=dev \
  ./loggingcamp server   # http://localhost:8080, log in as admin / dev
./loggingcamp agent --server http://localhost:8080 --api-key dev
```

Your machine appears on the dashboard within 10 seconds. Its journal shows up under Logs; add `--logs '/var/log/nginx/*.log'` to tail files too. To see what the agent collects without a server, run `./loggingcamp agent --print`.

To build from source instead, install Go 1.27 or newer and run `make build`. The program lands in `bin/loggingcamp`.

## Running it for real

Run exactly one server per database, because SQLite has a single writer. One server is built for up to about 50 hosts. The release archive includes the `deploy/` folder used below.

### Kubernetes

Apply `deploy/kubernetes/server.yaml` and `deploy/kubernetes/agent-daemonset.yaml`. Fill in the API key and the dashboard password in the Secret first. The server won't start until you do.

The server's Service is reachable only inside the cluster. To open the dashboard, run `kubectl -n loggingcamp port-forward svc/loggingcamp 8080`, or put an Ingress with HTTPS in front of it.

The agent runs on every node, reads the node through a read-only mount of `/`, and ships every pod's logs. It runs as root with all capabilities dropped, because pod log files are readable only by root.

### Plain Linux servers

Copy `loggingcamp` from the release archive to `/usr/local/bin/loggingcamp`. Then install `deploy/systemd/loggingcamp-server.service` on the server machine and `deploy/systemd/loggingcamp-agent.service` on every machine you want to watch. The header of each file lists the config and env files to create.

The agent ships the journal, plus any files you list in `LOGGINGCAMP_LOGS`.

### Docker

The image works on Intel/AMD and ARM, has no shell, and runs as a non-root user. `make docker` builds it locally.

To run the server, mount a volume on `/data`, where it keeps its data:

```sh
docker run -d --name loggingcamp -p 8080:8080 -v loggingcamp:/data \
  -e LOGGINGCAMP_API_KEY=your-api-key \
  -e LOGGINGCAMP_UI_USERNAME=admin -e LOGGINGCAMP_UI_PASSWORD=your-password \
  ghcr.io/stravanlabs/logging-camp server
```

To run the agent, give it a read-only view of the host's `/` and the host's process and network namespaces, so it reports the host rather than its own container:

```sh
docker run -d --name loggingcamp-agent \
  --pid host --network host --user 0 \
  --read-only --cap-drop ALL --security-opt no-new-privileges \
  -v /:/host:ro,rslave -v loggingcamp-agent:/var/lib/loggingcamp-agent \
  -e LOGGINGCAMP_SERVER=https://loggingcamp.internal \
  -e LOGGINGCAMP_API_KEY=your-api-key \
  -e LOGGINGCAMP_HOST_ROOT=/host \
  -e LOGGINGCAMP_LOGS='/var/log/nginx/*.log' \
  ghcr.io/stravanlabs/logging-camp agent
```

It runs as root so it can read log files that only root may read, but with every capability dropped, so it can't change the host. Name log files by their path on the host. The volume keeps its place in each file across restarts. The image has no `journalctl`, so the journal isn't shipped from Docker.

## Configuration

Copy `loggingcamp.example.yaml` to `loggingcamp.yaml`, then run `loggingcamp server --config loggingcamp.yaml`. Every option is commented in the example. The main ones:

- `api_keys` lists the keys agents and apps use to send data. `LOGGINGCAMP_API_KEY` is also accepted. The server refuses to start without a key. A key can only send data in. It can't read data or change settings, because a copy sits on every host.
- `license_key` lifts the limit of three hosts. `LOGGINGCAMP_LICENSE_KEY` also works. See [Pricing](#pricing).
- `retention` sets how long points are kept. The default is 7 days. Hosts that stay silent longer than this are forgotten.
- `logs.retention` sets how long log lines are kept. It defaults to `retention`. `logs.max_size`, such as `20GB`, caps disk use by deleting the oldest days first.
- `logs.redact` masks secrets in lines sent straight to the server, such as over OTLP. It is `on` by default. `logs.redact_keys` adds field names to mask, such as `email`. The same setting masks span attributes. See [Masking secrets](#masking-secrets).
- `checks.private` lets uptime checks reach private and loopback addresses. It is `on` by default. Set it to `off` if people you don't fully trust can add checks.
- `traces.retention` and `traces.max_size` work like the logs settings. Retention defaults to `logs.retention`.
- `ui.username` and `ui.password` set the login for the dashboard and read API. The server refuses to start without them. `LOGGINGCAMP_UI_USERNAME` and `LOGGINGCAMP_UI_PASSWORD` also work. If a VPN or a login proxy already protects the server, set `ui.auth: off` instead. Scripts that read data or change settings use this login too, such as `curl -u admin:…`.
- `tls_cert` and `tls_key` point to PEM certificate and key files, so the server serves HTTPS itself. See [Keeping it secure](#keeping-it-secure).
- `trusted_proxies` lists the reverse proxies in front of the server, as addresses or networks such as `10.0.0.0/8`. The server then reads each visitor's address from the proxy's `X-Forwarded-For` header. Without it, every visitor seems to come from the proxy and shares one login wait, and the server logs a warning saying so.
- `alerts.rules` control alerting, and `alerts.slack_webhook` and `alerts.webhooks` say where alerts go. See [Alerts](#alerts). A rule matches a metric, with an optional host glob and tag filter. It must breach for its `for` duration before it fires. Each rule sends one message when it fires and one when it resolves. A built-in **Host down** rule fires when a host is silent longer than `host_down_after`.
- A rule with `logs` instead of `metric` counts the lines matching that search over its `window` (default 5m), such as `logs: 'level:error service:payments'`. Saved searches can carry the same kind of alert, set from the Logs page.

`${VAR}` in the config file is filled from the environment, so secrets can stay out of the file.

### Keeping it secure

- Use HTTPS on any server others can reach, because the browser sends the dashboard password with every request and agents send their key. Put a reverse proxy in front, or set `tls_cert` and `tls_key`. The server warns at startup when `public_url` starts with `http://`.
- Use a password of 12 characters or more. The server warns about shorter ones.
- After 10 wrong logins from one address, that address gets one more try every 6 seconds, which makes guessing the password slow. A browser that has already signed in skips the wait, so someone guessing can't lock you out.

### Agent options

The agent takes flags or env vars. Run `loggingcamp agent -h` for the full list.

| Flag | Env | Default |
|---|---|---|
| `--server` | `LOGGINGCAMP_SERVER` | required |
| `--api-key` | `LOGGINGCAMP_API_KEY` | required |
| `--interval` | `LOGGINGCAMP_INTERVAL` | `10s` |
| `--tags` | `LOGGINGCAMP_TAGS` | none, e.g. `env=prod,role=web` |
| `--hostname` | `LOGGINGCAMP_HOSTNAME` | detected |
| `--host-root` | `LOGGINGCAMP_HOST_ROOT` | `/`. In a container, set it to where the host's `/` is mounted, such as `/host`. |
| `--logs` | `LOGGINGCAMP_LOGS` | none, e.g. `/var/log/nginx/*.log,/var/www/app/storage/logs/*.log` |
| `--journal` | `LOGGINGCAMP_JOURNAL` | `auto`: on when `journalctl` exists |
| `--pod-logs` | `LOGGINGCAMP_POD_LOGS` | `auto`: on when `/var/log/pods` exists |
| `--state-dir` | `LOGGINGCAMP_STATE_DIR` | `$STATE_DIRECTORY`, else `/var/lib/loggingcamp-agent` as root, or `~/.local/state/loggingcamp-agent` for anyone else |
| `--redact` | `LOGGINGCAMP_REDACT` | `on`: mask secrets before shipping. `off` ships lines as written. |
| `--redact-keys` | `LOGGINGCAMP_REDACT_KEYS` | none, e.g. `email,phone`: more field names to mask |

## Sending data

The agent sends host metrics and logs on its own. Apps and scripts can send more with an API key, over plain HTTP or OpenTelemetry.

### Your own metrics

POST JSON to `/api/v1/ingest` with your API key. `ts` (unix seconds) is optional and defaults to now. `tags` are optional too.

```sh
curl -X POST https://loggingcamp.internal/api/v1/ingest \
  -H "Authorization: Bearer $LOGGINGCAMP_API_KEY" \
  -d '{"host":"web-1","points":[{"metric":"app.orders_created","value":3,"tags":{"app":"shop"}}]}'
```

Metric names may use letters, digits, `.`, `_`, `-`, `/` and `:`. The suffix sets the units on charts:

| Suffix | Unit |
|---|---|
| `_pct` | percent |
| `_bytes` | bytes |
| `_bytes_per_s` | bytes per second |
| `_seconds` | duration |

### Your own logs

POST JSON to `/api/v1/logs` with your API key. Only `message` is required. `ts` may be in seconds, milliseconds, microseconds or nanoseconds, and defaults to now. Without a `level`, one is guessed from the message. A JSON or logfmt message is split into fields like any other line, and your `attrs` win over fields of the same name.

```sh
curl -X POST https://loggingcamp.internal/api/v1/logs \
  -H "Authorization: Bearer $LOGGINGCAMP_API_KEY" \
  -d '{"host":"web-1","lines":[{"source":"deploy","level":"info","message":"Deployed v1.4.2","attrs":{"sha":"9f3c1e2"}}]}'
```

### Deploys and other events

Every chart draws a dashed line where something changed, and its tooltip names it. Some are noticed with no setup:

- **Restarts.** A host whose uptime goes back to zero is marked as restarted, on its own charts.
- **New versions.** An app that sends OpenTelemetry logs or traces with `service.version` is marked as deployed when the version changes, per service and environment. The first version seen is only recorded.

Send your own from a deploy script with your API key. Only `title` is required. `kind` is `deploy` (the default) or `note`. `ts` may be in seconds or milliseconds, and defaults to now. Set `host` to show the event only on that host's charts; without one, it shows on every chart. An event that names a `service` but no `host` is left off charts for one host, such as a host's page, and shows everywhere else.

```sh
curl -X POST https://loggingcamp.internal/api/v1/events \
  -H "Authorization: Bearer $LOGGINGCAMP_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"title":"api '"$GIT_SHA"' deployed","tags":{"by":"'"$USER"'"}}'
```

Events are kept as long as metrics.

### OpenTelemetry

OpenTelemetry SDKs can send logs, metrics and traces straight to the server. They read these standard variables, and add `/v1/logs`, `/v1/metrics` and `/v1/traces` themselves:

```sh
OTEL_EXPORTER_OTLP_ENDPOINT=https://loggingcamp.internal
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer%20<your API key>"
```

From an OpenTelemetry Collector, add an `otlphttp` exporter and list it in your pipelines. Grafana Alloy's `otlphttp` exporter takes the same URL and header.

```yaml
exporters:
  otlphttp:
    endpoint: https://loggingcamp.internal
    headers:
      Authorization: Bearer <your API key>
```

Both protobuf and JSON are accepted, with or without gzip. gRPC isn't supported, so use the HTTP protocol. The paths also work under `/otlp`, such as `/otlp/v1/logs`.

One request may hold up to 500,000 protobuf fields, or about 10,000 typical log records, which is more than OpenTelemetry's default batches. The server reads 4 requests at a time. Others wait up to 10 seconds, then get a "busy" answer that senders retry.

For logs, the host comes from `host.name` or the Kubernetes node name, and is `otlp` when neither is set. The source is `service.name`. The service, its version, its environment and the Kubernetes namespace, pod and container become tags. Record attributes, trace IDs and span IDs are kept as attributes.

Metrics are turned into what you'd want to chart:

| OpenTelemetry metric | Stored as |
|---|---|
| Gauge, or a sum that can go down | its value |
| Counter (a sum that only goes up) | a per-second rate, named `<name>_per_s` |
| Histogram | `<name>.count_per_s`, `.avg`, `.p50`, `.p95` and `.p99` for each interval |
| Summary | its quantiles, plus `.count_per_s` and `.avg` |

Durations in `s`, `ms`, `us` or `ns` become seconds with a `_seconds` suffix, sizes in `By` become `_bytes`, and a `utilization` in `1` becomes `_pct`. So `http.server.request.duration` gives `http.server.request.duration.p95_seconds`, which charts as a duration and can drive an alert. Point attributes become tags, along with the resource's service, environment and namespace. Percentiles come from the histogram's buckets, narrowed by the smallest and largest values the SDK reports.

## Logs

The Logs page searches every line from every host. It shows a volume chart split by level, and tails new lines live.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/logs-dark.png">
  <img src="docs/screenshots/logs-light.png" alt="The Logs page showing errors and warnings grouped into patterns, with a burst of new checkout errors between two deploys.">
</picture>

- **Filters.** Host and source take globs such as `web-*` or `*nginx*`. Levels are error, warn, info, debug, and "no level" for lines without one.
- **Fields.** Each line shows its key fields next to the message. Expanding a line lists all of them, each with **Filter** and **Exclude** buttons, plus the lines around it from the same file. **Copy as JSON** copies the whole line.
- **Calm live tail.** New lines wait while you read: when a line is open, the mouse is over the list, text is selected or you've scrolled down. A button shows how many are waiting.
- **Search bar stays put.** It stays pinned at the top as you scroll. On a phone, host, source and levels fold behind a **Filters** button.
- **Suggestions.** The search box suggests field names as you type, then the most common values of that field among the lines you're looking at. With the box empty, it lists saved and recent searches.
- **Saved searches.** The star saves the search, filters and view under a name everyone can see. A saved search can also alert: tick the box and say how many lines in how long should page you.
- **Help.** The `?` button lists search examples and every field found in your logs.

### Charts from fields

Any field that holds a number can be charted, with no setup. Open a line and click **Chart** next to a field such as `duration_ms`. The Logs page then charts its p95 over time. For numbers that aren't times, it charts the average. You can pick another stat (average, sum, min, max, p50, p90, p95 or p99) and split the chart by any field, such as `route`. **Count by** next to a field like `status_code` charts how many lines have each value. Fields with names ending in `_ms`, `_seconds` or `_bytes` are shown in those units.

Clicking the chart zooms the lines to that moment. The chart follows the search and filters, and its link can be shared.

### Patterns

The Patterns view groups lines that differ only in numbers, IDs, times, addresses and quoted values. `user 42 logged in from 10.0.0.7` and `user 7 logged in from 10.0.0.9` both become `user <num> logged in from <ip>`. Access-log lines group by method, path and status class, such as `"GET /api/offers/<num>" 2xx`. Lines whose fields describe a request group the same way. For example, a JSON `request completed` line with `method`, `path` and `status` fields becomes `request completed "GET /api/offers/<num>" 5xx`. Failed requests then get their own row.

Each pattern shows how many lines it covers, how many are errors, a trend across the range, and its newest line. A pattern is marked **new** when none of its lines came before the range, so a fresh kind of error stands out. Click a pattern to see its lines, or hide it to see what's left. In the search box, `pattern:<id>` and `-pattern:<id>` do the same.

Saved searches, alerts and pinned charts can name a pattern, and they keep working when an upgrade changes how lines group:

- When the server starts on new grouping rules, it adds the new pattern IDs to every saved search and pin that names a pattern. It keeps the old ID too, so older lines still match.
- Sometimes an upgrade splits one pattern into several, for example when request lines began grouping by route and status. The saved search then names every new pattern its recent lines fell into. A line it hasn't seen yet, such as one for a new route, won't match any of them. So the Alerts and Logs pages flag the search until someone checks it and saves it again.
- When a saved search's pattern has had no lines for a day, the Alerts and Logs pages say so. The app may have changed how it writes the line; pick the pattern again from a recent line.

### Logs and metrics together

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/host-dark.png">
  <img src="docs/screenshots/host-light.png" alt="A host's page: its log volume and most common errors above its CPU and load charts, with deploys and error marks on each chart.">
</picture>

- A host's page has a Logs panel with its log volume and its most common problems.
- Error and warning lines show as marks along the bottom of every chart on that page.
- Clicking a chart opens the logs from that moment.
- An open log line links to its host's metrics at that time, and to its trace when it has a `trace_id`.

### Searching

Words match as prefixes, so `time` finds `timeout`. Fields work too:

| Search | Finds lines where |
|---|---|
| `"connection refused"` | this exact phrase appears |
| `-healthz` | this word does not appear |
| `status:500` | a field equals a value, ignoring case |
| `status:500,502` | a field is any of these values |
| `path:/api/*` | a field matches a pattern; `*` matches anything |
| `status:>=500` | a field compares as a number; `>`, `<` and `<=` work too |
| `duration_ms:100..500` | a number is in a range, ends included |
| `user_id:*` | a field is present |
| `-path:/health*` | a field does not match |
| `level:error,warn host:web-* source:*nginx*` | level, host and source, typed in the box |
| `pattern:1a2b3c4d` | the line has this pattern; see [Patterns](#patterns) |

A tag such as `env:prod` works the same way. `key:value` only counts as a field when some line has that field. Otherwise it is searched as text, so `localhost:8080` still works.

Short names find nested fields, so `click_id` also finds `body.click_id`. `status`, `method` and `path` also look at the names other apps use for them, such as `status_code`, `http.method` and `uri`.

### Structured lines

Fields are pulled out of these lines, by the agent and by the server:

- JSON lines, including Docker's JSON log files and JSON spread over several lines.
- logfmt lines, such as `level=info msg="saved" user_id=7`.
- Laravel and Monolog lines, with their `{context}` and `{extra}`.
- nginx and Apache access logs, which give `ip`, `method`, `path`, `query`, `status`, `bytes`, `referer`, `user_agent` and `request_time`.
- Any text line that ends in a JSON object.

The message, level and time come from the usual field names, such as `msg`, `level` and `timestamp`. A stack trace in a field moves into the message, where it's easy to read. A 5xx status marks a line as an error and a 4xx as a warning, unless the line says otherwise. Nested fields are flattened to dotted names, such as `body.click_id`. Each line keeps at most 100 fields of at most 2 KB each.

### Line times

Each line is placed at the time written in it, not the time it was read. This keeps a backlog in its real place on the chart. The agent reads ISO 8601, access-log, syslog, Apache error log and Kubernetes times.

Many apps write times without a zone. The agent works out each file's zone by comparing its newest line with the time the file last changed. Until it knows, it tries the host's zone, then UTC, and never puts a line in the future.

### Masking secrets

The agent masks secrets before lines leave the host, and the server masks again for lines sent straight to it. Span names and attributes are masked the same way. A masked value reads `[redacted]`. It masks:

- Fields whose names say they hold a secret, such as `password`, `token`, `api_key`, `authorization`, `cookie`, `cvv` and `card_number`.
- The same names in text, as in `password=hunter2`, `password: hunter2`, `aws_secret_access_key = …`, `"token": "abc"`, `'password': 'abc'` and `--password abc`.
- `Authorization`, `Cookie` and API key headers.
- Bearer and Basic tokens, passwords in URLs, JWTs, AWS access key IDs, URL signatures and private key blocks.
- Tokens with a known shape, even with no name in front: GitHub, GitLab, Slack, Stripe, Google API and AI provider keys, and Slack webhook URLs.
- Card numbers. A number must pass the card checksum and look like a real card, so order IDs and timestamps are left alone.

Add your own field names with `--redact-keys email,phone` on the agent, or `logs.redact_keys` on the server. Turn masking off with `--redact off` or `logs.redact: off`.

Masking is a safety net, not a guarantee. It can't catch a secret written as plain prose, such as `the secret is "hunter2"`, so keep secrets out of log messages where you can.

### How the agent reads logs

- On first start it begins at the end of each file, so it doesn't flood the server with history. Files that appear later are read from the start.
- It remembers its place in every file and in the journal. After a restart or a server outage it picks up where it left off, so nothing is missed. After a crash, the last few seconds of lines may be sent twice.
- It follows rotated and truncated files, and skips compressed ones.
- It warns once in its own output when it can't open a log file or folder, such as a folder inside a home folder that only its owner may open. It ships the file once it can read it.
- It joins stack traces and other multi-line entries into one line.
- It works out each line's level from fields, `[ERROR]`-style tags, PHP and Python errors, and HTTP status codes.
- Pod logs get the source `namespace/container` and the tags `namespace`, `pod` and `container`. Journal lines get the program name as their source and a `unit` tag.

## Traces

The Traces page lists services and the requests they handled. Send traces over [OpenTelemetry](#opentelemetry).

- **Services.** Each service shows its requests, error rate and p50, p95 and p99 durations, with a trend. Expanding a service breaks it down by operation, such as `POST /checkout`.
- **Requests.** The newest or slowest requests, each listed once by where it entered your system. Each row shows its duration, its HTTP status, and how many spans and services it touched.
- **Waterfall.** A trace shows every span on one timeline, colored by service. Open a span to see its attributes, its events and any exception with its stack trace.
- **Logs in place.** Log lines that carry the trace ID show below the waterfall, and as ticks on the span that wrote them. Clicking a line opens its span.

The search box works like the logs one:

| Search | Finds requests where |
|---|---|
| `status:error` | the request failed; `status:ok` for the rest |
| `duration:>500ms` | it took longer than this; `>=`, `<` and `<=` work too |
| `service:checkout name:"POST /checkout"` | the service or operation matches; `*` matches anything |
| `http.route:/api/*` | an attribute matches |
| `http.response.status_code:>=500` | an attribute compares as a number |
| `user.id:*` | an attribute is present |
| `-name:"GET /health"` | leave these out |
| `timeout` | the name, the error or an attribute contains this text |

## Uptime checks

The Uptime page lists each check with its status, one bar per stretch of time, the share of runs that passed, and the average response time. A chart below compares response times, with deploys marked.

Add a check from the page, or with the API. A check needs a name and a URL:

- **`https://` and `http://`.** The server sends a GET. Any status below 400 passes, unless you set the exact status to expect. You can also require some text in the response.
- **`tcp://host:port`.** The check passes when a connection opens, such as `tcp://db-1:5432`.

```sh
curl -X POST https://loggingcamp.internal/api/v1/checks \
  -u "admin:$LOGGINGCAMP_UI_PASSWORD" \
  -H "Content-Type: application/json" \
  -d '{"name":"Shop","url":"https://shop.example/health","every":60,"contains":"ok"}'
```

Checks run from the server, every minute by default. The page offers 30 seconds to 15 minutes, and the API's `every` takes 10 to 3600 seconds. A check times out after 10 seconds. Two failures in a row fire the built-in **Check failing** alert. An HTTPS certificate that expires within 14 days fires **Certificate expiring**. Results are kept as long as metrics.

Checks can't reach cloud metadata services, such as `169.254.169.254`, or other link-local addresses, even through a redirect. Those services hand out cloud credentials, and no real check needs them. Private and loopback addresses work, so you can check internal services. Set `checks.private: off` to block those too. Checks connect directly, not through `HTTP_PROXY`.

## Alerts

The Alerts page lists what is firing, every rule, and what fired in the last 7 days.

Rules live in the config file under `alerts.rules`. A metric rule fires once its condition has held for `for`. A log rule counts the lines matching a search over its `window`. `loggingcamp.example.yaml` has more examples.

```yaml
alerts:
  slack_webhook: ${LOGGINGCAMP_SLACK_WEBHOOK}
  rules:
    - name: High CPU
      metric: cpu.usage_pct
      op: ">"
      threshold: 90
      for: 10m
    - name: Database disk almost full
      metric: disk.used_pct
      host: "db-*"
      tags: { mount: / }
      op: ">"
      threshold: 75
    - name: Payments declining
      logs: 'service:payments "declined"'
      window: 5m
      op: ">"
      threshold: 20
```

- **Mute.** A rule, or one alert on one host, can be muted for an hour up to a week. A muted alert still shows on the page but sends nothing. If it is still firing when the mute ends, it is sent then.
- **History.** Each alert that fired is kept with when it started and how long it lasted, as long as metrics are kept. Restarting the server doesn't send alerts again that already went out.
- **Where alerts go.** `alerts.slack_webhook` posts to Slack. `alerts.webhooks` lists URLs that each get every alert as JSON. A failed send is tried twice more. **Send a test** on the Alerts page checks them all.

A webhook gets a body like this:

```json
{"status": "firing", "rule": "High CPU", "host": "web-1", "metric": "cpu.usage_pct",
 "value": 97, "op": ">", "threshold": 90, "since": 1700000000, "at": 1700000060,
 "url": "https://loggingcamp.internal/#/host/web-1", "text": ":rotating_light: *High CPU* is firing on web-1: …"}
```

`status` is `firing`, `resolved` or `test`. A log alert has `query` in place of `metric`. An uptime check alert has `target`, the URL checked, and `error`, with the check's name in `host`. `text` is a ready-made chat message, so chat apps that accept Slack-style webhooks can show it as is.

## API

Endpoints that read data or change settings need the dashboard login, sent as HTTP basic auth. Endpoints that send data in need an API key instead.

```sh
curl -u "admin:$LOGGINGCAMP_UI_PASSWORD" \
  'https://loggingcamp.internal/api/v1/query?metric=cpu.usage_pct&host=web-*&range=6h'
```

| Endpoint | What it returns |
|---|---|
| `GET /api/v1/hosts` | Every host with status, key stats and firing alert count. |
| `GET /api/v1/hosts/{name}` | One host. |
| `DELETE /api/v1/hosts/{name}` | Removes a decommissioned host, its points and its logs. |
| `GET /api/v1/metrics` | Metric names, series counts and tag keys. |
| `GET /api/v1/query` | Bucketed series. Takes `metric`, `host` (glob), `tag=key:value` (repeatable), `range=6h` or `from`/`to`, `step`, `agg` (avg, max, min, sum) and `by` (`host`, a tag key, or `all`). |
| `GET /api/v1/latest` | The newest value of each matching series. Takes the same filters as query. |
| `GET /api/v1/alerts` | Active alerts, the configured rules, current mutes and where alerts go. |
| `GET /api/v1/alerts/history` | Alerts that fired in `range` (default `168h`), and any still firing, newest first. Takes `limit` (at most 1000). |
| `POST /api/v1/alerts/test` | Sends a test message everywhere alerts go, and reports how each went. |
| `POST /api/v1/silences` | Mutes a rule: `rule`, optional `host`, and `for`, such as `4h` (at most `720h`). Needs `Content-Type: application/json`. |
| `DELETE /api/v1/silences/{id}` | Ends a mute early. |
| `GET /api/v1/logs` | Matching log lines, newest first. Takes `q` (search), `host` and `source` (globs), `level` (comma-separated), `tag=key:value`, `range` or `from`/`to`, and `limit` (at most 1000). Pass the returned `next` as `before` for the next page, or `head` as `after` to get only new lines. |
| `GET /api/v1/logs/histogram` | Line counts per time bucket and level. Takes the same filters, and an optional `step` in seconds. |
| `GET /api/v1/logs/context` | The lines around one line from the same source. Takes `id` and `n`. |
| `GET /api/v1/logs/facets` | Hosts and sources with recent logs, and how much disk logs use. |
| `GET /api/v1/logs/patterns` | Matching lines grouped by pattern, most common first, with trends. Takes the log filters and `limit`. |
| `GET /api/v1/logs/patterns/{ids}` | Look up patterns by ID, such as `1a2b3c4d,5e6f7a8b`: their text and newest line, across all stored logs. |
| `GET /api/v1/logs/values` | The most common values of one field or tag. Takes `key`, the log filters and `limit`. |
| `GET /api/v1/logs/stats` | Charts a field from matching lines. Takes the log search parameters, plus `fn` (`count`, `avg`, `sum`, `min`, `max`, `p50`, `p90`, `p95` or `p99`), `field`, `by` and `step`. Returns the 8 busiest series. |
| `GET /api/v1/searches` | Saved searches. `split` is set when an upgrade split a search's pattern; `quiet` is set when its patterns have had no lines for a day. |
| `POST /api/v1/searches`, `PUT /api/v1/searches/{id}` | Saves a search: `name`, `q`, optional `host`, `source`, `level`, `view` and `alert` (`op`, `threshold`, `window`). Needs `Content-Type: application/json`. |
| `DELETE /api/v1/searches/{id}` | Deletes a saved search. |
| `GET /api/v1/events` | Deploys, restarts and notes, oldest first. Takes `range` or `from`/`to`, and `host` for the events on that host's charts. |
| `POST /api/v1/events` | Adds an event, with an API key: `title`, optional `kind`, `ts`, `host`, `service` and `tags`. Needs `Content-Type: application/json`. |
| `DELETE /api/v1/events/{id}` | Deletes an event sent by mistake. |
| `GET /api/v1/checks` | Uptime checks with their newest run, uptime, average response time and 60 bars of history. Takes `range` (default `24h`). |
| `POST /api/v1/checks`, `PUT /api/v1/checks/{id}` | Saves a check: `name`, `url`, `every` in seconds (default 60), and optional `expect` (an HTTP status) and `contains`. Needs `Content-Type: application/json`. |
| `DELETE /api/v1/checks/{id}` | Deletes a check and its results. |
| `GET /api/v1/pins` | Charts pinned to the Hosts page. |
| `POST /api/v1/pins` | Pins a chart: `title`, `kind` (`metric`, `logstat` or `logs`) and `params`, the URL parameters of the Explore or Logs page it came from. Pinning the same chart twice returns the first pin. At most 24. Needs `Content-Type: application/json`. |
| `DELETE /api/v1/pins/{id}` | Unpins a chart. |
| `GET /api/v1/services` | Each service's requests, errors, percentiles and trend. Takes `q` (trace search), `range` or `from`/`to`, and `buckets`. |
| `GET /api/v1/traces` | Matching requests. Takes `q`, `range` or `from`/`to`, `sort=slowest` and `limit` (at most 500). |
| `GET /api/v1/traces/{id}` | Every span in one trace. |
| `POST /api/v1/ingest` | Takes metric points, with an API key. See [Your own metrics](#your-own-metrics). |
| `POST /api/v1/logs` | Takes log lines, with an API key. See [Your own logs](#your-own-logs). |
| `POST /v1/logs`, `/v1/metrics`, `/v1/traces` | OpenTelemetry exports, with an API key. The same paths also work under `/otlp`. |
| `GET /api/v1/license` | Who the server is licensed to, how many hosts count toward the free limit, and any hosts it refused. |
| `GET /api/v1/version` | The server's version. |
| `GET /healthz` | Liveness, with no auth. |

## Metrics the agent collects

| Metric | Tags |
|---|---|
| `cpu.usage_pct`, `cpu.user_pct`, `cpu.system_pct`, `cpu.iowait_pct`, `cpu.steal_pct` | none |
| `load.1`, `load.5`, `load.15`, `procs.running`, `procs.total` | none |
| `mem.total_bytes`, `mem.used_bytes`, `mem.available_bytes`, `mem.used_pct` | none |
| `swap.used_bytes`, `swap.used_pct` (only when swap exists) | none |
| `disk.total_bytes`, `disk.used_bytes`, `disk.used_pct`, `disk.inodes_used_pct` | `mount`, `device` |
| `diskio.read_bytes_per_s`, `diskio.write_bytes_per_s` | `device` |
| `net.rx_bytes_per_s`, `net.tx_bytes_per_s` | `iface` |
| `logs.lines_per_min` (only when shipping logs) | `level` |

`logs.lines_per_min` counts the lines shipped in the last minute. Lines whose own time is more than 2 minutes old don't count, so a backlog sent after an outage can't look like a spike. Lines with no time in them count when they're read. Alert on it with `tags: { level: error }` to hear about bursts of errors.

The agent skips noise you'd otherwise filter by hand:

- It ignores tmpfs, overlay and other pseudo filesystems.
- It counts a disk mounted in several places once.
- It skips stacked block devices such as LUKS, LVM and md, so I/O isn't double counted.
- It skips container and CNI network interfaces.

## Development

```sh
make test      # go vet + go test -race
make notices   # rebuild THIRD_PARTY_NOTICES.txt after changing dependencies
make dist      # build the release archives into dist/
```

Library updates wait a set time after each release, and versions are pinned exactly. See "Updating libraries" in [CONTRIBUTING.md](CONTRIBUTING.md).

To publish a release, push a version tag such as `v1.0.0`. The Release workflow tests the code, then publishes the archives on the Releases page and the Docker image on ghcr.io. A tag with a dash, such as `v1.1.0-rc.1`, becomes a pre-release.

The code is laid out like this:

- `cmd/loggingcamp` holds the `loggingcamp` command, which starts the server or the agent.
- `internal/agent` holds the collectors, the log tailers and the send loops.
- `internal/store` holds the metric storage and queries.
- `internal/logstore` holds the log storage, full-text search, patterns and running totals.
- `internal/tracestore` holds span storage, trace search and service stats.
- `internal/logparse` cleans log lines, reads their level, time and fields, and masks secrets.
- `internal/otlp` decodes OpenTelemetry log, metric and trace exports.
- `internal/server` holds the HTTP API, config and alerting.
- `internal/license` checks license keys. `cmd/licensekey` makes offline ones, and only works with the maintainer's private key.
- `web/` holds the dashboard: plain JS and CSS with no build step, embedded into the binary.

## Not built yet

- OTLP over gRPC.
- Alerts on trace stats, such as a service's error rate.
- Reading the journal from inside the container image, which has no `journalctl`.
- Downsampled rollups, so retention can stretch to months.
- Process and container metrics.
- User accounts. Everyone shares one dashboard login.

## How AI was used

Logging Camp is directed by a senior developer with decades of experience, and most of the code was written by AI. I'm that developer. I decide what gets built and test it by using it. I read some of the code, mainly the parts that affect security, but not every line. The AI is Claude, made by Anthropic.

These checks run on the code:

- Every change runs the full test suite with Go's race detector, plus `go vet` and a formatting check.
- Every change, and a weekly run, checks Go and the libraries for known security holes.
- A release is published only if the tests and the security check pass.
- A security review before the first release found four holes, which were fixed before it went out.

## Support

One person maintains Logging Camp, in their spare time.

- **Bugs and ideas.** [Open an issue](https://github.com/stravanlabs/logging-camp/issues). There's no promise of an answer or a fix by a certain date.
- **What comes first.** Security problems do, then issues from companies with a license.
- **What isn't covered.** Help with your own setup, such as your proxy, cluster or network.
- **Which version.** Fixes go into the newest release only.

## Contributing

Bug reports, ideas and code changes are welcome. Report security problems privately, as [SECURITY.md](SECURITY.md) explains. Code changes need a one-time contributor agreement, so they can be part of the licensed versions too. See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

Logging Camp is source-available under the [Elastic License 2.0](LICENSE). It is not open source, because it limits some kinds of use. In short:

- You may use it for free, at work or at home, on up to three hosts. More hosts need a license key. See [Pricing](#pricing).
- You may change your copy and share it. Keep the license and copyright notices, and mark what you changed.
- You may not remove or get around the license key or the host limit.
- You may not offer Logging Camp to others as a hosted or managed service.

This summary is not the license. The [LICENSE](LICENSE) file is what counts.
