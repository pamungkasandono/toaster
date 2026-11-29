# send-telemetry

Minimal zero-dependency Go CLI for sending JSON telemetry events over HTTP(S).

## Usage

```bash
go run . -endpoint https://example.com/telemetry -event deploy -payload '{"version":"1.0.0"}'
```

Or configure the endpoint via environment variable:

```bash
export TELEMETRY_ENDPOINT=https://example.com/telemetry
go run . -event ping
```

## Flags

- `-endpoint`: HTTP(S) telemetry endpoint (defaults to `TELEMETRY_ENDPOINT`)
- `-event`: telemetry event name (default `"ping"`)
- `-payload`: optional JSON payload string
- `-timeout`: HTTP request timeout (default `5s`)

## Build & Test

```bash
go build .
go test -race ./...
```
