// Package otelkit provides a small, opinionated OpenTelemetry setup helper for Go services.
package otelkit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"sync"
	"time"

	otelhttp "go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otlpmetricgrpc "go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	otlpmetrichttp "go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	otlptracegrpc "go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// OTLPProtocol identifies the OTLP transport protocol used for traces and metrics.
type OTLPProtocol string

const (
	// OTLPProtocolGRPC sends telemetry using OTLP/gRPC.
	OTLPProtocolGRPC OTLPProtocol = "grpc"
	// OTLPProtocolHTTPProtobuf sends telemetry using OTLP/HTTP with protobuf encoding.
	OTLPProtocolHTTPProtobuf OTLPProtocol = "http/protobuf"
)

const (
	defaultSetupTimeout    = 15 * time.Second
	defaultShutdownTimeout = 10 * time.Second
	defaultExportTimeout   = 10 * time.Second
	defaultMetricInterval  = 30 * time.Second

	defaultTraceURLPath  = "/v1/traces"
	defaultMetricURLPath = "/v1/metrics"
)

// OTLPConfig controls the OTLP exporters used for traces and metrics.
//
// Endpoint should be the OTLP collector host:port. Protocol defaults to gRPC;
// use OTLPProtocolHTTPProtobuf for OTLP/HTTP. OTLP/HTTP sends traces to
// /v1/traces and metrics to /v1/metrics. Set Insecure=true when using an
// unencrypted connection to the collector.
type OTLPConfig struct {
	Protocol      OTLPProtocol
	Endpoint      string
	Headers       map[string]string
	Insecure      bool
	ExportTimeout time.Duration
}

// Config controls OpenTelemetry setup.
//
// Configure OTLP using the nested OTLP field. For example:
//
//	OTLP: OTLPConfig{Endpoint: "otel-collector:4317"}
type Config struct {
	Enabled bool

	ServiceName       string
	ServiceNamespace  string
	ServiceVersion    string
	ServiceInstanceID string

	DeploymentEnvironment string

	OTLP OTLPConfig

	// TraceSampleRatio is the default trace sampling ratio. Zero defaults to
	// 1.0; configured nonzero values must be greater than zero and at most one.
	// WithSampler overrides this value. Use WithSampler(sdktrace.NeverSample())
	// to explicitly disable sampling.
	TraceSampleRatio     float64
	MetricExportInterval time.Duration
	SetupTimeout         time.Duration
	ShutdownTimeout      time.Duration

	RuntimeMetricsEnabled bool
}

// SetupOption configures Setup. Implementations are provided by this package
// through constructors.
type SetupOption interface {
	apply(*setupOptions) error
}

type setupOptions struct {
	resourceAttributes []attribute.KeyValue
	propagator         propagation.TextMapPropagator
	sampler            sdktrace.Sampler
}

type setupOptionFunc func(*setupOptions) error

func (f setupOptionFunc) apply(options *setupOptions) error {
	return f(options)
}

// WithResourceAttributes adds resource attributes. Config-managed semantic
// attributes take precedence over attributes supplied by this option.
func WithResourceAttributes(attrs ...attribute.KeyValue) SetupOption {
	return setupOptionFunc(func(options *setupOptions) error {
		options.resourceAttributes = append(options.resourceAttributes, attrs...)
		return nil
	})
}

// WithTextMapPropagator replaces the default W3C TraceContext and Baggage propagator.
func WithTextMapPropagator(propagator propagation.TextMapPropagator) SetupOption {
	return setupOptionFunc(func(options *setupOptions) error {
		if isNil(propagator) {
			return errors.New("text map propagator must not be nil")
		}
		options.propagator = propagator
		return nil
	})
}

// WithSampler replaces the default parent-based trace-ratio sampler. Use
// WithSampler(sdktrace.NeverSample()) to explicitly disable sampling.
func WithSampler(sampler sdktrace.Sampler) SetupOption {
	return setupOptionFunc(func(options *setupOptions) error {
		if isNil(sampler) {
			return errors.New("sampler must not be nil")
		}
		options.sampler = sampler
		return nil
	})
}

// Setup initializes OpenTelemetry providers and returns a shutdown function.
//
// Call the returned shutdown function during graceful shutdown.
func Setup(ctx context.Context, cfg Config, opts ...SetupOption) (func() error, error) {
	if !cfg.Enabled {
		return func() error { return nil }, nil
	}

	options, err := applySetupOptions(opts)
	if err != nil {
		return nil, err
	}
	if options.sampler == nil {
		if err := validateTraceSampleRatio(cfg.TraceSampleRatio); err != nil {
			return nil, err
		}
	}

	if cfg.ServiceName == "" {
		return nil, fmt.Errorf("service name is required when observability is enabled")
	}

	if cfg.OTLP.Endpoint == "" {
		return nil, fmt.Errorf("endpoint is required when observability is enabled")
	}

	protocol, err := normalizeOTLPProtocol(cfg.OTLP.Protocol)
	if err != nil {
		return nil, err
	}
	cfg.OTLP.Protocol = protocol

	setupCtx, cancel := context.WithTimeout(ctx, defaultDuration(cfg.SetupTimeout, defaultSetupTimeout))
	defer cancel()

	// Config-managed attributes are appended last so they win on duplicate keys.
	res, err := resource.New(setupCtx, resource.WithAttributes(append(options.resourceAttributes, resourceAttrs(cfg)...)...))
	if err != nil {
		return nil, fmt.Errorf("build resource: %w", err)
	}

	traceExporter, err := newTraceExporter(setupCtx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create trace exporter: %w", err)
	}

	metricExporter, err := newMetricExporter(setupCtx, cfg)
	if err != nil {
		creationErr := fmt.Errorf("create metric exporter: %w", err)
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), defaultDuration(cfg.ShutdownTimeout, defaultShutdownTimeout))
		defer cleanupCancel()
		if cleanupErr := traceExporter.Shutdown(cleanupCtx); cleanupErr != nil {
			return nil, errors.Join(creationErr, fmt.Errorf("shutdown trace exporter after metric exporter creation failed: %w", cleanupErr))
		}
		return nil, creationErr
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithSampler(defaultSampler(options.sampler, cfg.TraceSampleRatio)),
		sdktrace.WithBatcher(traceExporter),
	)

	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(
			sdkmetric.NewPeriodicReader(
				metricExporter,
				sdkmetric.WithInterval(defaultDuration(cfg.MetricExportInterval, defaultMetricInterval)),
			),
		),
	)

	if cfg.RuntimeMetricsEnabled {
		if err := runtime.Start(runtime.WithMeterProvider(mp)); err != nil {
			startupErr := fmt.Errorf("start runtime metrics: %w", err)
			return nil, errors.Join(startupErr, shutdownFunc(tp, mp, cfg.ShutdownTimeout)())
		}
	}

	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	otel.SetTextMapPropagator(defaultPropagator(options.propagator))

	return shutdownFunc(tp, mp, cfg.ShutdownTimeout), nil
}

func applySetupOptions(opts []SetupOption) (setupOptions, error) {
	var options setupOptions
	for _, opt := range opts {
		if isNil(opt) {
			return setupOptions{}, errors.New("setup option must not be nil")
		}
		if err := opt.apply(&options); err != nil {
			return setupOptions{}, err
		}
	}
	return options, nil
}

func isNil(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

func defaultPropagator(propagator propagation.TextMapPropagator) propagation.TextMapPropagator {
	if propagator != nil {
		return propagator
	}
	return propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})
}

func defaultSampler(sampler sdktrace.Sampler, ratio float64) sdktrace.Sampler {
	if sampler != nil {
		return sampler
	}
	return newSampler(ratio)
}

func validateTraceSampleRatio(ratio float64) error {
	if math.IsNaN(ratio) || ratio < 0 || ratio > 1 {
		return fmt.Errorf("trace sample ratio must be zero (defaults to 1.0) or greater than zero and at most one")
	}

	return nil
}

func normalizeOTLPProtocol(protocol OTLPProtocol) (OTLPProtocol, error) {
	switch protocol {
	case "", OTLPProtocolGRPC:
		return OTLPProtocolGRPC, nil
	case OTLPProtocolHTTPProtobuf:
		return OTLPProtocolHTTPProtobuf, nil
	default:
		return "", fmt.Errorf("unsupported OTLP protocol %q; supported protocols are %q and %q", protocol, OTLPProtocolGRPC, OTLPProtocolHTTPProtobuf)
	}
}

func newTraceExporter(ctx context.Context, cfg Config) (sdktrace.SpanExporter, error) {
	switch cfg.OTLP.Protocol {
	case OTLPProtocolGRPC:
		return otlptracegrpc.New(ctx, traceGRPCExporterOptions(cfg)...)
	case OTLPProtocolHTTPProtobuf:
		return otlptracehttp.New(ctx, traceExporterOptions(cfg)...)
	default:
		return nil, fmt.Errorf("unsupported OTLP protocol %q", cfg.OTLP.Protocol)
	}
}

func newMetricExporter(ctx context.Context, cfg Config) (sdkmetric.Exporter, error) {
	switch cfg.OTLP.Protocol {
	case OTLPProtocolGRPC:
		return otlpmetricgrpc.New(ctx, metricGRPCExporterOptions(cfg)...)
	case OTLPProtocolHTTPProtobuf:
		return otlpmetrichttp.New(ctx, metricExporterOptions(cfg)...)
	default:
		return nil, fmt.Errorf("unsupported OTLP protocol %q", cfg.OTLP.Protocol)
	}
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
	if cfg.DeploymentEnvironment != "" {
		attrs = append(attrs, attribute.String("deployment.environment.name", cfg.DeploymentEnvironment))
	}

	return attrs
}

func traceExporterOptions(cfg Config) []otlptracehttp.Option {
	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpoint(cfg.OTLP.Endpoint),
		otlptracehttp.WithURLPath(defaultTraceURLPath),
		otlptracehttp.WithHeaders(cfg.OTLP.Headers),
		otlptracehttp.WithTimeout(defaultDuration(cfg.OTLP.ExportTimeout, defaultExportTimeout)),
		otlptracehttp.WithCompression(otlptracehttp.GzipCompression),
	}

	if cfg.OTLP.Insecure {
		opts = append(opts, otlptracehttp.WithInsecure())
	}

	return opts
}

func traceGRPCExporterOptions(cfg Config) []otlptracegrpc.Option {
	opts := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpoint(cfg.OTLP.Endpoint),
		otlptracegrpc.WithHeaders(cfg.OTLP.Headers),
		otlptracegrpc.WithTimeout(defaultDuration(cfg.OTLP.ExportTimeout, defaultExportTimeout)),
		otlptracegrpc.WithCompressor("gzip"),
	}

	if cfg.OTLP.Insecure {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}

	return opts
}

func metricExporterOptions(cfg Config) []otlpmetrichttp.Option {
	opts := []otlpmetrichttp.Option{
		otlpmetrichttp.WithEndpoint(cfg.OTLP.Endpoint),
		otlpmetrichttp.WithURLPath(defaultMetricURLPath),
		otlpmetrichttp.WithHeaders(cfg.OTLP.Headers),
		otlpmetrichttp.WithTimeout(defaultDuration(cfg.OTLP.ExportTimeout, defaultExportTimeout)),
		otlpmetrichttp.WithCompression(otlpmetrichttp.GzipCompression),
	}

	if cfg.OTLP.Insecure {
		opts = append(opts, otlpmetrichttp.WithInsecure())
	}

	return opts
}

func metricGRPCExporterOptions(cfg Config) []otlpmetricgrpc.Option {
	opts := []otlpmetricgrpc.Option{
		otlpmetricgrpc.WithEndpoint(cfg.OTLP.Endpoint),
		otlpmetricgrpc.WithHeaders(cfg.OTLP.Headers),
		otlpmetricgrpc.WithTimeout(defaultDuration(cfg.OTLP.ExportTimeout, defaultExportTimeout)),
		otlpmetricgrpc.WithCompressor("gzip"),
	}

	if cfg.OTLP.Insecure {
		opts = append(opts, otlpmetricgrpc.WithInsecure())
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
