# Changelog

## v0.2.0

- Adds OTLP/gRPC and OTLP/HTTP protobuf protocol support through nested `OTLPConfig`.
- Refactors `Config`: `Endpoint` → `OTLP.Endpoint`, `Protocol` → `OTLP.Protocol`, `Headers` → `OTLP.Headers`, `Insecure` → `OTLP.Insecure`, `ExportTimeout` → `OTLP.ExportTimeout`, `Environment` → `DeploymentEnvironment`, `MetricInterval` → `MetricExportInterval`, and `RuntimeMetrics` → `RuntimeMetricsEnabled`; removes `Region` and its custom `region` resource attribute.
- Adds `Setup` options for resource attributes, text-map propagation, and trace sampling.

## v0.1.0

- Initial minimal OpenTelemetry helper package.
- Adds OTLP/HTTP trace and metric exporters.
- Adds runtime metrics toggle.
- Adds trace, meter, span, function tracing, and error-recording helpers.
- Adds inbound and outbound `net/http` helpers.
- Adds generic attribute helpers.
