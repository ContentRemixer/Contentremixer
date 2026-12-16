package substrate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// TestResultIngestionRecordsMediaRunTotal is the §4.4 acceptance check:
// media.run_total{model,outcome} increments once per ingested result, carrying
// the actor's image model and a success outcome.
func TestResultIngestionRecordsMediaRunTotal(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	m, err := New(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatalf("New metrics: %v", err)
	}

	srv, _ := newTestServer(&fakeRuntime{})
	srv.metrics = m
	srv.SetResultToken("tok")
	h := srv.Handler()

	// Spawn a graphic media actor so the ingested result carries a known model.
	id := spawnWithModel(t, h, "graphic-svg")
	if rec := postResult(h, id, "tok", `{"assetUrl":"https://cdn/x.png"}`); rec.Code != http.StatusOK {
		t.Fatalf("result: want 200, got %d (%s)", rec.Code, rec.Body)
	}

	model, outcome, value := mediaRunPoint(t, reader)
	if value != 1 {
		t.Fatalf("media.run_total: want 1, got %d", value)
	}
	if model != "graphic-svg" {
		t.Fatalf("media.run_total model label: want graphic-svg, got %q", model)
	}
	if outcome != string(RunSuccess) {
		t.Fatalf("media.run_total outcome label: want %q, got %q", RunSuccess, outcome)
	}
}

// TestMediaRunTotalModelDefaultsToNone verifies a media run with no image model
// (e.g. the demo-recorder PR path) is counted under the explicit "none" model.
func TestMediaRunTotalModelDefaultsToNone(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	m, err := New(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatalf("New metrics: %v", err)
	}
	srv, _ := newTestServer(&fakeRuntime{})
	srv.metrics = m
	srv.SetResultToken("tok")
	h := srv.Handler()

	id := spawnWithModel(t, h, "") // no image model
	if rec := postResult(h, id, "tok", `{"prUrl":"https://github.com/o/r/pull/9"}`); rec.Code != http.StatusOK {
		t.Fatalf("result: want 200, got %d (%s)", rec.Code, rec.Body)
	}

	model, _, value := mediaRunPoint(t, reader)
	if value != 1 || model != modelNone {
		t.Fatalf("media.run_total: want 1 under model %q, got %d under %q", modelNone, value, model)
	}
}

// spawnWithModel spawns one media actor carrying imageModel (omitted when empty)
// and returns its id.
func spawnWithModel(t *testing.T, h http.Handler, imageModel string) string {
	t.Helper()
	im := ""
	if imageModel != "" {
		im = `"imageModel":"` + imageModel + `",`
	}
	body := `{"actorTemplate":"media","image":"ghcr.io/x/media-actor:v1","skill":"graphic",` + im +
		`"workOrder":{"repo":"o/r","issueNumber":7,"inputs":{"outputFormat":"illustration"}}}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/actors", strings.NewReader(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("spawn: want 201, got %d (%s)", rec.Code, rec.Body)
	}
	var resp SpawnResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("spawn: decode: %v", err)
	}
	return resp.ActorID
}

// mediaRunPoint collects the single media.run_total data point and returns its
// model + outcome labels and value. It fails the test if the series is absent
// or has more than one point.
func mediaRunPoint(t *testing.T, reader sdkmetric.Reader) (model, outcome string, value int64) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, md := range sm.Metrics {
			if md.Name != MetricMediaRunTotal {
				continue
			}
			sum, ok := md.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("media.run_total: want Sum[int64], got %T", md.Data)
			}
			if len(sum.DataPoints) != 1 {
				t.Fatalf("media.run_total: want 1 data point, got %d", len(sum.DataPoints))
			}
			dp := sum.DataPoints[0]
			mv, _ := dp.Attributes.Value(attribute.Key(attrMediaModel))
			ov, _ := dp.Attributes.Value(attribute.Key(attrMediaOutcome))
			return mv.AsString(), ov.AsString(), dp.Value
		}
	}
	t.Fatal("media.run_total series not found")
	return "", "", 0
}
