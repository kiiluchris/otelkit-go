// Package otelkit provides a small, opinionated OpenTelemetry setup helper for Go services.
package otelkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	otelhttp "go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otlpmetrichttp "go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const (
	defaultSetupTimeout    = 15 * time.Second
	defaultShutdownTimeout = 10 * time.Second
	defaultExportTimeout   = 10 * time.Second
	defaultMetricInterval  = 30 * time.Second

	defaultTraceURLPath  = "/v1/traces"
	defaultMetricURLPath = "/v1/metrics"
)

// Config controls OpenTelemetry setup.
//
// Endpoint should usually be the OTLP/HTTP collector host:port, for example:
//
//	otel-collector:4318
//
// The package sends traces to /v1/traces and metrics to /v1/metrics.
// Set Insecure=true when using plain HTTP to the collector.
type Config struct {
	Enabled bool

	ServiceName       string
	ServiceNamespace  string
	ServiceVersion    string
	ServiceInstanceID string

	Environment string
	Region      string

	Endpoint string
	Headers  map[string]string
	Insecure bool

	TraceSampleRatio float64
	MetricInterval   time.Duration
	ExportTimeout    time.Duration
	SetupTimeout     time.Duration
	ShutdownTimeout  time.Duration

	RuntimeMetrics bool
}

// Setup initializes OpenTelemetry providers and returns a shutdown function.
//
// Call the returned shutdown function during graceful shutdown.
func Setup(ctx context.Context, cfg Config) (func() error, error) {
	if !cfg.Enabled {
		return func() error { return nil }, nil
	}

	if cfg.ServiceName == "" {
		return nil, fmt.Errorf("service name is required when observability is enabled")
	}

	if cfg.Endpoint == "" {
		return nil, fmt.Errorf("endpoint is required when observability is enabled")
	}

	setupCtx, cancel := context.WithTimeout(ctx, defaultDuration(cfg.SetupTimeout, defaultSetupTimeout))
	defer cancel()

	res, err := resource.New(setupCtx, resource.WithAttributes(resourceAttrs(cfg)...))
	if err != nil {
		return nil, fmt.Errorf("build resource: %w", err)
	}

	traceExporter, err := otlptracehttp.New(setupCtx, traceExporterOptions(cfg)...)
	if err != nil {
		return nil, fmt.Errorf("create trace exporter: %w", err)
	}

	metricExporter, err := otlpmetrichttp.New(setupCtx, metricExporterOptions(cfg)...)
	if err != nil {
		return nil, fmt.Errorf("create metric exporter: %w", err)
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithSampler(newSampler(cfg.TraceSampleRatio)),
		sdktrace.WithBatcher(traceExporter),
	)

	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(
			sdkmetric.NewPeriodicReader(
				metricExporter,
				sdkmetric.WithInterval(defaultDuration(cfg.MetricInterval, defaultMetricInterval)),
			),
		),
	)

	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	otel.SetTextMapPropagator(
		propagation.NewCompositeTextMapPropagator(
			propagation.TraceContext{},
			propagation.Baggage{},
		),
	)

	if cfg.RuntimeMetrics {
		if err := runtime.Start(runtime.WithMeterProvider(mp)); err != nil {
			return nil, fmt.Errorf("start runtime metrics: %w", err)
		}
	}

	return shutdownFunc(tp, mp, cfg.ShutdownTimeout), nil
}

func shutdownFunc(tp *sdktrace.TracerProvider, mp *sdkmetric.MeterProvider, timeout time.Duration) func() error {
	return func() error {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), defaultDuration(timeout, defaultShutdownTimeout))
		defer cancel()

		var wg sync.WaitGroup
		errCh := make(chan error, 2)

		wg.Add(2)

		go func() {
			defer wg.Done()
			if err := mp.Shutdown(shutdownCtx); err != nil {
				errCh <- fmt.Errorf("shutdown meter provider: %w", err)
			}
		}()

		go func() {
			defer wg.Done()
			if err := tp.Shutdown(shutdownCtx); err != nil {
				errCh <- fmt.Errorf("shutdown tracer provider: %w", err)
			}
		}()

		wg.Wait()
		close(errCh)

		var shutdownErr error
		for err := range errCh {
			shutdownErr = errors.Join(shutdownErr, err)
		}

		return shutdownErr
	}
}

func resourceAttrs(cfg Config) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.String("service.name", cfg.ServiceName),
	}

	if cfg.ServiceNamespace != "" {
		attrs = append(attrs, attribute.String("service.namespace", cfg.ServiceNamespace))
	}
	if cfg.ServiceVersion != "" {
		attrs = append(attrs, attribute.String("service.version", cfg.ServiceVersion))
	}
	if cfg.ServiceInstanceID != "" {
		attrs = append(attrs, attribute.String("service.instance.id", cfg.ServiceInstanceID))
	}
	if cfg.Environment != "" {
		attrs = append(attrs, attribute.String("deployment.environment.name", cfg.Environment))
	}
	if cfg.Region != "" {
		attrs = append(attrs, attribute.String("region", cfg.Region))
	}

	return attrs
}

func traceExporterOptions(cfg Config) []otlptracehttp.Option {
	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpoint(cfg.Endpoint),
		otlptracehttp.WithURLPath(defaultTraceURLPath),
		otlptracehttp.WithHeaders(cfg.Headers),
		otlptracehttp.WithTimeout(defaultDuration(cfg.ExportTimeout, defaultExportTimeout)),
		otlptracehttp.WithCompression(otlptracehttp.GzipCompression),
	}

	if cfg.Insecure {
		opts = append(opts, otlptracehttp.WithInsecure())
	}

	return opts
}

func metricExporterOptions(cfg Config) []otlpmetrichttp.Option {
	opts := []otlpmetrichttp.Option{
		otlpmetrichttp.WithEndpoint(cfg.Endpoint),
		otlpmetrichttp.WithURLPath(defaultMetricURLPath),
		otlpmetrichttp.WithHeaders(cfg.Headers),
		otlpmetrichttp.WithTimeout(defaultDuration(cfg.ExportTimeout, defaultExportTimeout)),
		otlpmetrichttp.WithCompression(otlpmetrichttp.GzipCompression),
	}

	if cfg.Insecure {
		opts = append(opts, otlpmetrichttp.WithInsecure())
	}

	return opts
}

func newSampler(ratio float64) sdktrace.Sampler {
	if ratio <= 0 || ratio > 1 {
		ratio = 1.0
	}

	return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))
}

func defaultDuration(value, fallback time.Duration) time.Duration {
	if value <= 0 {
		return fallback
	}

	return value
}

// Tracer returns a named OpenTelemetry tracer.
func Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	if name == "" {
		name = "application"
	}

	return otel.Tracer(name, opts...)
}

// Meter returns a named OpenTelemetry meter.
func Meter(name string, opts ...metric.MeterOption) metric.Meter {
	if name == "" {
		name = "application"
	}

	return otel.Meter(name, opts...)
}

// StartSpan starts a span using a named tracer.
func StartSpan(ctx context.Context, tracerName string, spanName string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	if spanName == "" {
		spanName = "operation"
	}

	return Tracer(tracerName).Start(ctx, spanName, opts...)
}

// TraceFunc wraps a function in a span and records the returned error, if any.
func TraceFunc(ctx context.Context, tracerName string, spanName string, fn func(context.Context) error, opts ...trace.SpanStartOption) error {
	ctx, span := StartSpan(ctx, tracerName, spanName, opts...)
	defer span.End()

	err := fn(ctx)
	if err != nil {
		RecordError(span, err)
	}

	return err
}

// RecordError records an error on a span and marks the span status as failed.
func RecordError(span trace.Span, err error) {
	if err == nil || span == nil {
		return
	}

	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

// NewHTTPTransport instruments outbound net/http requests.
func NewHTTPTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}

	return otelhttp.NewTransport(base, otelhttp.WithSpanNameFormatter(httpClientSpanNameFormatter))
}

// NewHTTPClient returns an HTTP client with an instrumented transport.
func NewHTTPClient(base http.RoundTripper) *http.Client {
	return &http.Client{Transport: NewHTTPTransport(base)}
}

// NewHTTPHandler instruments an inbound net/http handler.
//
// Prefer route-like names where possible, for example: "GET /users/{id}".
func NewHTTPHandler(name string, handler http.Handler) http.Handler {
	if name == "" {
		name = "HTTP"
	}

	return otelhttp.NewHandler(handler, name)
}

func httpClientSpanNameFormatter(operation string, r *http.Request) string {
	if r == nil {
		if operation != "" {
			return operation
		}
		return "HTTP"
	}

	method := r.Method
	if method == "" {
		method = "HTTP"
	}

	host := ""
	if r.URL != nil {
		host = r.URL.Host
	}
	if host == "" {
		host = r.Host
	}

	// Avoid raw client URL paths because they often contain high-cardinality IDs.
	if host == "" {
		return method
	}

	return fmt.Sprintf("%s %s", method, host)
}

// Common generic attribute helpers.

// TenantID identifies a logical tenant/customer/account in multi-tenant systems.
func TenantID(id string) attribute.KeyValue {
	return attribute.String("tenant.id", id)
}

// EntityID identifies a domain entity by kind and ID without baking domain-specific names into this package.
func EntityID(kind string, id string) attribute.KeyValue {
	return attribute.String(fmt.Sprintf("%s.id", kind), id)
}

// ExternalSystem identifies an external system, provider, or dependency.
func ExternalSystem(name string) attribute.KeyValue {
	return attribute.String("external.system", name)
}

// Operation identifies a logical operation name.
func Operation(name string) attribute.KeyValue {
	return attribute.String("operation.name", name)
}

// QueueName identifies a queue, stream, topic, or subject name.
func QueueName(name string) attribute.KeyValue {
	return attribute.String("queue.name", name)
}

// RetryAttempt identifies the current retry attempt number.
func RetryAttempt(attempt int) attribute.KeyValue {
	return attribute.Int("retry.attempt", attempt)
}
