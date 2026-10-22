# underdog

Self-hosted server monitoring that fits in one binary. You get host metrics, log search, dashboards and Slack alerts, with no sales calls.

- **Agent.** Reads CPU, memory, swap, load, disk space, disk I/O and network from `/proc` every 10 seconds. It buffers points while the server is unreachable. It also ships log files, the systemd journal and Kubernetes pod logs.
- **Server.** Stores points in one SQLite file and logs in one SQLite file per day. It serves the dashboard and a JSON API, and evaluates alert rules.
- **Dashboard.** Shows a host list with live meters, a page of charts per host, an Explore view for any metric, a Logs page with search and live tail, and an alerts page. Light and dark themes are included.
- **Structured logs.** JSON, logfmt, Laravel and access-log lines are split into fields you can search, such as `status:>=500` or `path:/api/*`. No parsing rules to write.
- **Secrets masked.** Passwords, tokens, card numbers and the like are masked on the host, before they leave it.
- **OpenTelemetry logs.** Apps that already export logs over OTLP can send them straight to the server.
- **Custom metrics.** Anything that can send an HTTP POST can push its own numbers, for example request rates or queue depth.

## Quick start

```sh
make build
UNDERDOG_API_KEY=dev ./bin/underdog server            # http://localhost:8080
./bin/underdog agent --server http://localhost:8080 --api-key dev
```

Your machine appears on the dashboard within 10 seconds. Its journal shows up under Logs; add `--logs '/var/log/nginx/*.log'` to tail files too. To see what the agent collects without a server, run `./bin/underdog agent --print`.

## Running it for real

| Where | How |
|---|---|
| Kubernetes | Apply `deploy/kubernetes/server.yaml` and `deploy/kubernetes/agent-daemonset.yaml`. Change the image and the API key first. The agent runs on every node, reads the node through a read-only mount of `/`, and ships every pod's logs. It runs as root with all capabilities dropped, because pod log files are readable only by root. |
| Plain Linux servers | Copy the binary to `/usr/local/bin/underdog` and install `deploy/systemd/underdog-agent.service`. Its header lists the env file to create. It ships the journal, plus any files you list in `UNDERDOG_LOGS`. |
| Docker | `make docker`. The image is distroless and runs as non-root. |

Run exactly one server per database, because SQLite has a single writer. One small instance handles dozens of hosts easily.

## Configuration

Copy `underdog.example.yaml` to `underdog.yaml`, then run `underdog server --config underdog.yaml`. Every option is commented in the example. The main ones:

- `api_keys` lists the keys agents may use. `UNDERDOG_API_KEY` is also accepted. The server refuses to start without a key.
- `retention` sets how long points are kept. The default is 7 days. Hosts that stay silent longer than this are forgotten.
- `logs.retention` sets how long log lines are kept. It defaults to `retention`. `logs.max_size`, such as `20GB`, caps disk use by deleting the oldest days first.
- `logs.redact` masks secrets in lines sent straight to the server, such as over OTLP. It is `on` by default. `logs.redact_keys` adds field names to mask, such as `email`. See [Masking secrets](#masking-secrets).
- `ui.username` and `ui.password` turn on basic auth for the dashboard. API keys also work on the read API.
- `alerts.slack_webhook` and `alerts.rules` control alerting. A rule matches a metric, with an optional host glob and tag filter. It must breach for its `for` duration before it fires. Each rule sends one message when it fires and one when it resolves. A built-in **Host down** rule fires when a host is silent longer than `host_down_after`.

`${VAR}` in the config file is filled from the environment, so secrets can stay out of the file.

The agent takes flags or env vars. Run `underdog agent -h` for the full list.

| Flag | Env | Default |
|---|---|---|
| `--server` | `UNDERDOG_SERVER` | required |
| `--api-key` | `UNDERDOG_API_KEY` | required |
| `--interval` | `UNDERDOG_INTERVAL` | `10s` |
| `--tags` | `UNDERDOG_TAGS` | none, e.g. `env=prod,role=web` |
| `--hostname` | `UNDERDOG_HOSTNAME` | detected |
| `--host-root` | `UNDERDOG_HOST_ROOT` | `/`, or `/host` in a container |
| `--logs` | `UNDERDOG_LOGS` | none, e.g. `/var/log/nginx/*.log,/var/www/app/storage/logs/*.log` |
| `--journal` | `UNDERDOG_JOURNAL` | `auto`: on when `journalctl` exists |
| `--pod-logs` | `UNDERDOG_POD_LOGS` | `auto`: on when `/var/log/pods` exists |
| `--state-dir` | `UNDERDOG_STATE_DIR` | `$STATE_DIRECTORY`, else `/var/lib/underdog-agent` |
| `--redact` | `UNDERDOG_REDACT` | `on`: mask secrets before shipping. `off` ships lines as written. |
| `--redact-keys` | `UNDERDOG_REDACT_KEYS` | none, e.g. `email,phone`: more field names to mask |

## Sending your own metrics

POST JSON to `/api/v1/ingest` with your API key. `ts` (unix seconds) is optional and defaults to now. `tags` are optional too.

```sh
curl -X POST https://underdog.internal/api/v1/ingest \
  -H "Authorization: Bearer $UNDERDOG_API_KEY" \
  -d '{"host":"web-1","points":[{"metric":"app.orders_created","value":3,"tags":{"app":"shop"}}]}'
```

From PHP:

```php
Http::withToken(config('services.underdog.key'))
    ->post(config('services.underdog.url').'/api/v1/ingest', [
        'host' => gethostname(),
        'points' => [['metric' => 'queue.depth', 'value' => Queue::size(), 'tags' => ['queue' => 'default']]],
    ]);
```

Metric names may use letters, digits, `.`, `_`, `-`, `/` and `:`. The suffix sets the units on charts:

| Suffix | Unit |
|---|---|
| `_pct` | percent |
| `_bytes` | bytes |
| `_bytes_per_s` | bytes per second |
| `_seconds` | duration |

## Logs

The Logs page searches every line from every host. It shows a volume chart split by level, and tails new lines live.

- **Filters.** Host and source take globs such as `web-*` or `*nginx*`. Levels are error, warn, info, debug, and "no level" for lines without one.
- **Fields.** Each line shows its key fields next to the message. Expanding a line lists all of them, each with Filter and Exclude buttons, plus the lines around it from the same file. Copy as JSON copies the whole line.
- **Calm live tail.** New lines wait while you read: when a line is open, the mouse is over the list, text is selected or you've scrolled down. A button shows how many are waiting.
- **Search bar stays put.** It stays pinned at the top as you scroll. On a phone, host, source and levels fold behind a Filters button.
- **Help.** The `?` button lists search examples and every field found in your logs.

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

The agent masks secrets before lines leave the host, and the server masks again for lines sent straight to it. A masked value reads `[redacted]`. It masks:

- Fields whose names say they hold a secret, such as `password`, `token`, `api_key`, `authorization`, `cookie`, `cvv` and `card_number`.
- The same names in text, as in `password=hunter2` or `"token": "abc"`.
- `Authorization`, `Cookie` and API key headers.
- Bearer and Basic tokens, passwords in URLs, JWTs, AWS access key IDs and private key blocks.
- Card numbers. A number must pass the card checksum and look like a real card, so order IDs and timestamps are left alone.

Add your own field names with `--redact-keys email,phone` on the agent, or `logs.redact_keys` on the server. Turn masking off with `--redact off` or `logs.redact: off`.

### How the agent reads logs

- On first start it begins at the end of each file, so it doesn't flood the server with history. Files that appear later are read from the start.
- It remembers its place in every file and in the journal. After a restart or a server outage it picks up where it left off, so nothing is missed. After a crash, the last few seconds of lines may be sent twice.
- It follows rotated and truncated files, and skips compressed ones.
- It joins stack traces and other multi-line entries into one line.
- It works out each line's level from fields, `[ERROR]`-style tags, PHP and Python errors, and HTTP status codes.
- Pod logs get the source `namespace/container` and the tags `namespace`, `pod` and `container`. Journal lines get the program name as their source and a `unit` tag.

### Sending your own logs

POST JSON to `/api/v1/logs`. Only `message` is required. `ts` may be in seconds, milliseconds, microseconds or nanoseconds, and defaults to now. Without a `level`, one is guessed from the message. A JSON or logfmt message is split into fields like any other line, and your `attrs` win over fields of the same name.

```sh
curl -X POST https://underdog.internal/api/v1/logs \
  -H "Authorization: Bearer $UNDERDOG_API_KEY" \
  -d '{"host":"web-1","lines":[{"source":"deploy","level":"info","message":"Deployed v1.4.2","attrs":{"sha":"9f3c1e2"}}]}'
```

### OpenTelemetry

Point an app's OTLP log exporter at the server. OpenTelemetry SDKs read these standard variables:

```sh
OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=https://underdog.internal/v1/logs
OTEL_EXPORTER_OTLP_LOGS_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_LOGS_HEADERS="Authorization=Bearer%20<your API key>"
```

Both protobuf and JSON are accepted, with or without gzip. gRPC isn't supported, so use the HTTP protocol. From an OpenTelemetry Collector or Grafana Alloy, add an `otlphttp` exporter with the server's URL and the same header, and route only logs to it.

The host comes from `host.name` or the Kubernetes node name, and is `otlp` when neither is set. The source is `service.name`. The service, its version, its environment and the Kubernetes namespace, pod and container become tags. Record attributes, trace IDs and span IDs are kept as attributes.

## API

All read endpoints accept the UI basic auth or an API key.

| Endpoint | What it returns |
|---|---|
| `GET /api/v1/hosts` | Every host with status, key stats and firing alert count. |
| `GET /api/v1/hosts/{name}` | One host. |
| `DELETE /api/v1/hosts/{name}` | Removes a decommissioned host, its points and its logs. |
| `GET /api/v1/metrics` | Metric names, series counts and tag keys. |
| `GET /api/v1/query` | Bucketed series. Takes `metric`, `host` (glob), `tag=key:value` (repeatable), `range=6h` or `from`/`to`, `step`, `agg` (avg, max, min, sum) and `by` (`host`, a tag key, or `all`). |
| `GET /api/v1/latest` | The newest value of each matching series. Takes the same filters as query. |
| `GET /api/v1/alerts` | Active alerts and the configured rules. |
| `GET /api/v1/logs` | Matching log lines, newest first. Takes `q` (search), `host` and `source` (globs), `level` (comma-separated), `tag=key:value`, `range` or `from`/`to`, and `limit` (at most 1000). Pass the returned `next` as `before` for the next page, or `head` as `after` to get only new lines. |
| `GET /api/v1/logs/histogram` | Line counts per time bucket and level. Takes the same filters, and an optional `step` in seconds. |
| `GET /api/v1/logs/context` | The lines around one line from the same source. Takes `id` and `n`. |
| `GET /api/v1/logs/facets` | Hosts and sources with recent logs, and how much disk logs use. |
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
make test     # go vet + go test -race
```

The code is laid out like this:

- `internal/agent` holds the collectors, the log tailers and the send loops.
- `internal/store` holds the metric storage and queries.
- `internal/logstore` holds the log storage and full-text search.
- `internal/logparse` cleans log lines, reads their level, time and fields, and masks secrets.
- `internal/otlp` decodes OpenTelemetry log exports.
- `internal/server` holds the HTTP API, config and alerting.
- `web/` holds the dashboard: plain JS and CSS with no build step, embedded into the binary.

## Not built yet

- Tracing, and metrics over OTLP.
- Alert rules on log searches, such as "any line matching `OutOfMemory`".
- Reading the journal from inside the container image, which has no `journalctl`.
- Downsampled rollups, so retention can stretch to months.
- More notification targets besides Slack.
- Process and container metrics.
