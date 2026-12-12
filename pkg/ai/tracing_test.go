package ai

import (
	"context"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/genai"
)

// spanCatcher keeps the spans it is given (the SDK's tracetest package is
// not vendored).
type spanCatcher struct {
	mu    sync.Mutex
	spans []sdktrace.ReadOnlySpan
}

func (c *spanCatcher) ExportSpans(_ context.Context, s []sdktrace.ReadOnlySpan) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spans = append(c.spans, s...)
	return nil
}
func (c *spanCatcher) Shutdown(context.Context) error { return nil }

func (c *spanCatcher) take() []sdktrace.ReadOnlySpan {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.spans
	c.spans = nil
	return out
}

func attrs(s sdktrace.ReadOnlySpan) map[string]bool {
	out := map[string]bool{}
	for _, kv := range s.Attributes() {
		out[string(kv.Key)] = true
	}
	return out
}

func TestWithoutMessageTraceDropsMessagesAtAllThreeSites(t *testing.T) {
	catch := &spanCatcher{}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(catch))
	otel.SetTracerProvider(tp)
	// The global provider's first delegate is permanent, so shutting tp down
	// is what stops it recording once this test is over.
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	client := newTracing(&stubClient{model: "m", responses: []*genai.GenerateContentResponse{usageResponse(3, 4, 0, 7)}}, "p")
	calls := map[string]func(ctx context.Context){
		"Generate":     func(ctx context.Context) { _, _ = client.Generate(ctx, "hi", nil) },
		"GenerateText": func(ctx context.Context) { _, _ = client.GenerateText(ctx, "hi", nil) },
		"GenerateStream": func(ctx context.Context) {
			seq, err := client.GenerateStream(ctx, "hi", nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, rerr := range seq {
				if rerr != nil {
					t.Fatal(rerr)
				}
			}
		},
	}
	for name, call := range calls {
		call(context.Background())
		spans := catch.take()
		if len(spans) != 1 {
			t.Fatalf("%s: %d spans", name, len(spans))
		}
		a := attrs(spans[0])
		if !a["gen_ai.input.messages"] || !a["gen_ai.output.messages"] {
			t.Errorf("%s without the switch: input=%v output=%v, want both", name, a["gen_ai.input.messages"], a["gen_ai.output.messages"])
		}

		call(WithoutMessageTrace(context.Background()))
		spans = catch.take()
		if len(spans) != 1 {
			t.Fatalf("%s: %d spans with the switch", name, len(spans))
		}
		a = attrs(spans[0])
		if a["gen_ai.input.messages"] || a["gen_ai.output.messages"] {
			t.Errorf("%s with the switch still has messages: %v", name, a)
		}
		if !a["gen_ai.request.model"] {
			t.Errorf("%s lost gen_ai.request.model", name)
		}
		if name != "GenerateText" && (!a["gen_ai.usage.input_tokens"] || !a["gen_ai.usage.output_tokens"]) {
			t.Errorf("%s lost its token counts: %v", name, a)
		}
	}
}
