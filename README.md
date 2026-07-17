# otelkit-go

A small, generic OpenTelemetry helper package for Go services.

It is intentionally flat and minimal. The package initializes traces, metrics, runtime metrics, propagation, and common `net/http` instrumentation without forcing application code into a framework-specific abstraction.

## Install

```bash
go get github.com/kiiluchris/otelkit-go@v0.1.0
```

While developing locally:

```bash
go get github.com/kiiluchris/otelkit-go@latest
```

## Configuration

`otelkit.Config` intentionally does not include JSON, YAML, TOML, or environment variable tags.

Applications should load configuration using their own config system and map the resulting values into `otelkit.Config`. This keeps the package independent of any specific configuration format or framework.

## Basic usage

```go
shutdown, err := otelkit.Setup(ctx, otelkit.Config{
    Enabled:               true,
    ServiceName:           "orders-api",
    ServiceNamespace:      "backend",
    ServiceVersion:        "1.0.0",
    DeploymentEnvironment: "production",
    OTLP: otelkit.OTLPConfig{
        Endpoint: "otel-collector:4317",
        Protocol: otelkit.OTLPProtocolGRPC,
        Insecure: true,
    },
    TraceSampleRatio:      1.0,
    RuntimeMetricsEnabled: true,
})
if err != nil {
    return err
}
defer shutdown()
```

`OTLP.Endpoint` is always the collector host and port. `OTLP.Protocol` defaults
to `otelkit.OTLPProtocolGRPC` (`"grpc"`), which conventionally uses port
`4317`. To use OTLP/HTTP protobuf, select
`otelkit.OTLPProtocolHTTPProtobuf` (`"http/protobuf"`) and typically use port
`4318`; traces are sent to
`/v1/traces` and metrics are sent to `/v1/metrics`.

## Setup options

`Setup` accepts optional resource attributes, a text-map propagator, and a
sampler:

```go
shutdown, err := otelkit.Setup(ctx, cfg,
    otelkit.WithResourceAttributes(attribute.String("cloud.region", "us-east-1")),
    otelkit.WithTextMapPropagator(propagation.Baggage{}),
    otelkit.WithSampler(sdktrace.AlwaysSample()),
)
```

By default, propagation uses W3C TraceContext plus Baggage, and sampling uses a
parent-based sampler with `Config.TraceSampleRatio`; zero defaults to `1.0` and
configured nonzero values must be greater than zero and at most one. Custom
propagator and sampler options replace those defaults, so
`WithSampler(sdktrace.NeverSample())` explicitly disables sampling. Additional
resource attributes are merged, but configured service identity and
deployment-environment attributes take precedence when keys collide.

## HTTP server instrumentation

```go
mux := http.NewServeMux()
mux.Handle("/health", otelkit.NewHTTPHandler("GET /health", http.HandlerFunc(handler)))
```

Prefer route-like names such as `GET /users/{id}` instead of raw URLs with IDs.

## HTTP client instrumentation

```go
client := otelkit.NewHTTPClient(nil)
resp, err := client.Get("https://example.com")
```

The client span name deliberately avoids raw URL paths to reduce high-cardinality span names.

## Manual spans

```go
ctx, span := otelkit.StartSpan(ctx, "orders-api/worker", "ProcessOrder")
defer span.End()
```

## Function tracing

```go
err := otelkit.TraceFunc(ctx, "orders-api/worker", "ProcessOrder", func(ctx context.Context) error {
    return processOrder(ctx)
})
```

If the function returns an error, the span records it and marks the span status as error.

## Generic attributes

The package includes only generic helpers:

```go
otelkit.TenantID("tenant-1")
otelkit.EntityID("invoice", "inv-123")
otelkit.ExternalSystem("payment-provider")
otelkit.Operation("sync")
otelkit.QueueName("jobs")
otelkit.RetryAttempt(2)
```

Domain-specific attributes should live in application code or a private internal wrapper.
