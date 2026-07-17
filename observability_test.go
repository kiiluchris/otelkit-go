package otelkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func TestSetupDisabled(t *testing.T) {
	shutdown, err := Setup(context.Background(), Config{Enabled: false})
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}
	if shutdown == nil {
		t.Fatal("expected shutdown function")
	}
	if err := shutdown(); err != nil {
		t.Fatalf("shutdown returned error: %v", err)
	}
}

func TestSetupRequiresServiceNameWhenEnabled(t *testing.T) {
	_, err := Setup(context.Background(), Config{Enabled: true, OTLP: OTLPConfig{Endpoint: "localhost:4318"}})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "service name") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSetupRequiresEndpointWhenEnabled(t *testing.T) {
	_, err := Setup(context.Background(), Config{Enabled: true, ServiceName: "test-service"})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "endpoint") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestNormalizeOTLPProtocol(t *testing.T) {
	tests := []struct {
		name     string
		protocol OTLPProtocol
		want     OTLPProtocol
	}{
		{name: "default", want: OTLPProtocolGRPC},
		{name: "grpc", protocol: OTLPProtocolGRPC, want: OTLPProtocolGRPC},
		{name: "http protobuf", protocol: OTLPProtocolHTTPProtobuf, want: OTLPProtocolHTTPProtobuf},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeOTLPProtocol(tt.protocol)
			if err != nil {
				t.Fatalf("normalizeOTLPProtocol returned error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("normalizeOTLPProtocol() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSetupRejectsInvalidOTLPProtocol(t *testing.T) {
	_, err := Setup(context.Background(), Config{
		Enabled:     true,
		ServiceName: "test-service",
		OTLP: OTLPConfig{
			Endpoint: "localhost:4317",
			Protocol: "invalid",
		},
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "unsupported OTLP protocol") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestTraceSampleRatioZeroDefaultsToOne(t *testing.T) {
	if got, want := defaultSampler(nil, 0).Description(), defaultSampler(nil, 1).Description(); got != want {
		t.Fatalf("default sampler for zero ratio = %q, want %q", got, want)
	}
}

func TestSetupRejectsInvalidTraceSampleRatio(t *testing.T) {
	for _, ratio := range []float64{-0.1, 1.1} {
		t.Run(fmt.Sprintf("%v", ratio), func(t *testing.T) {
			_, err := Setup(context.Background(), Config{
				Enabled:          true,
				ServiceName:      "test-service",
				TraceSampleRatio: ratio,
				OTLP:             OTLPConfig{Endpoint: "localhost:4317"},
			})
			if err == nil || !strings.Contains(err.Error(), "trace sample ratio") {
				t.Fatalf("Setup error = %v, want trace sample ratio validation error", err)
			}
		})
	}
}

func TestCustomSamplerOverridesInvalidTraceSampleRatio(t *testing.T) {
	_, err := Setup(context.Background(), Config{
		Enabled:          true,
		ServiceName:      "test-service",
		TraceSampleRatio: -0.1,
		OTLP: OTLPConfig{
			Endpoint: "localhost:4317",
			Protocol: "invalid",
		},
	}, WithSampler(testSampler{}))
	if err == nil || !strings.Contains(err.Error(), "unsupported OTLP protocol") {
		t.Fatalf("Setup error = %v, want OTLP protocol validation error", err)
	}
}

func TestSetupOptionsDefaultsAndOverrides(t *testing.T) {
	defaultOptions, err := applySetupOptions(nil)
	if err != nil {
		t.Fatalf("applySetupOptions returned error: %v", err)
	}
	defaultFields := defaultPropagator(defaultOptions.propagator).Fields()
	if !contains(defaultFields, "traceparent") || !contains(defaultFields, "tracestate") || !contains(defaultFields, "baggage") {
		t.Fatalf("default propagator fields = %v, want TraceContext and Baggage fields", defaultFields)
	}

	customPropagator := propagation.Baggage{}
	customSampler := testSampler{}
	overriddenOptions, err := applySetupOptions([]SetupOption{
		WithTextMapPropagator(customPropagator),
		WithSampler(customSampler),
	})
	if err != nil {
		t.Fatalf("applySetupOptions returned error: %v", err)
	}
	if got := defaultPropagator(overriddenOptions.propagator).Fields(); len(got) != 1 || got[0] != "baggage" {
		t.Fatalf("custom propagator fields = %v, want baggage", got)
	}
	if got := defaultSampler(overriddenOptions.sampler, 0.5).Description(); got != customSampler.Description() {
		t.Fatalf("custom sampler = %q, want %q", got, customSampler.Description())
	}
}

func TestSetupRejectsNilOptionsWhenEnabled(t *testing.T) {
	cfg := Config{Enabled: true, ServiceName: "test-service", OTLP: OTLPConfig{Endpoint: "localhost:4317"}}
	tests := []struct {
		name string
		opt  SetupOption
		want string
	}{
		{name: "option", opt: nil, want: "setup option"},
		{name: "propagator", opt: WithTextMapPropagator(nil), want: "text map propagator"},
		{name: "sampler", opt: WithSampler(nil), want: "sampler"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Setup(context.Background(), cfg, tt.opt)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Setup error = %v, want error containing %q", err, tt.want)
			}
		})
	}
}

func TestSetupDisabledDoesNotEvaluateOptions(t *testing.T) {
	shutdown, err := Setup(context.Background(), Config{}, nil, WithSampler(nil))
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}
	if err := shutdown(); err != nil {
		t.Fatalf("shutdown returned error: %v", err)
	}
}

func TestResourceAttributesConfigPrecedence(t *testing.T) {
	cfg := Config{
		ServiceName:           "configured-service",
		ServiceNamespace:      "configured-namespace",
		ServiceVersion:        "configured-version",
		ServiceInstanceID:     "configured-instance",
		DeploymentEnvironment: "configured-environment",
	}
	additional := []attribute.KeyValue{
		attribute.String("service.name", "additional-service"),
		attribute.String("service.namespace", "additional-namespace"),
		attribute.String("service.version", "additional-version"),
		attribute.String("service.instance.id", "additional-instance"),
		attribute.String("deployment.environment.name", "additional-environment"),
		attribute.String("custom.attribute", "custom-value"),
	}
	options, err := applySetupOptions([]SetupOption{WithResourceAttributes(additional...)})
	if err != nil {
		t.Fatalf("applySetupOptions returned error: %v", err)
	}
	res, err := resource.New(context.Background(), resource.WithAttributes(append(options.resourceAttributes, resourceAttrs(cfg)...)...))
	if err != nil {
		t.Fatalf("resource.New returned error: %v", err)
	}
	for key, want := range map[attribute.Key]string{
		"service.name":                "configured-service",
		"service.namespace":           "configured-namespace",
		"service.version":             "configured-version",
		"service.instance.id":         "configured-instance",
		"deployment.environment.name": "configured-environment",
		"custom.attribute":            "custom-value",
	} {
		got, ok := res.Set().Value(key)
		if !ok || got.AsString() != want {
			t.Fatalf("resource attribute %q = %q, want %q", key, got.AsString(), want)
		}
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

type testSampler struct{}

func (testSampler) ShouldSample(sdktrace.SamplingParameters) sdktrace.SamplingResult {
	return sdktrace.SamplingResult{Decision: sdktrace.Drop}
}

func (testSampler) Description() string {
	return "test sampler"
}

func TestDefaultDuration(t *testing.T) {
	fallback := 10 * time.Second
	if got := defaultDuration(0, fallback); got != fallback {
		t.Fatalf("expected fallback, got %v", got)
	}
	if got := defaultDuration(time.Second, fallback); got != time.Second {
		t.Fatalf("expected explicit value, got %v", got)
	}
}

func TestHTTPClientSpanNameFormatter(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://api.example.com/users/123", nil)
	if err != nil {
		t.Fatal(err)
	}

	got := httpClientSpanNameFormatter("", req)
	want := "GET api.example.com"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTraceFuncReturnsError(t *testing.T) {
	want := errors.New("boom")
	err := TraceFunc(context.Background(), "test", "operation", func(context.Context) error {
		return want
	})
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func TestAttributeHelpers(t *testing.T) {
	cases := map[attribute.Key]attribute.Key{
		TenantID("tenant-1").Key:       "tenant.id",
		EntityID("invoice", "123").Key: "invoice.id",
		ExternalSystem("provider").Key: "external.system",
		Operation("sync").Key:          "operation.name",
		QueueName("jobs").Key:          "queue.name",
		RetryAttempt(2).Key:            "retry.attempt",
	}

	for got, want := range cases {
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}
