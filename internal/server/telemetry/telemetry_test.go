package telemetry_test

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/servertest"
	"github.com/coxess/forgecloud/internal/server/telemetry"
)

func TestRecordStoresOneRowPerMinute(t *testing.T) {
	store := servertest.NewMetrics()
	svc := telemetry.NewService(store, time.Now)
	id := uuid.New()
	start := time.Date(2026, 12, 23, 10, 0, 5, 0, time.UTC)

	// Heartbeats every 15 seconds for two minutes and a bit.
	for i := range 10 {
		sample := telemetry.Sample{SampledAt: start.Add(time.Duration(i) * 15 * time.Second), CPUPercent: float64(i)}
		if err := svc.Record(t.Context(), id, sample); err != nil {
			t.Fatal(err)
		}
	}
	rows := store.Rows(id)
	if len(rows) != 3 {
		t.Fatalf("%d rows, want 3", len(rows))
	}
	for i, r := range rows {
		if want := start.Truncate(time.Minute).Add(time.Duration(i) * time.Minute); !r.SampledAt.Equal(want) {
			t.Errorf("row %d at %v, want %v", i, r.SampledAt, want)
		}
	}
	latest, err := svc.Latest(t.Context(), id)
	if err != nil || latest.CPUPercent != 9 {
		t.Fatalf("latest %+v %v", latest, err)
	}
}

func TestRecordRetriesAFailedRow(t *testing.T) {
	store := servertest.NewMetrics()
	svc := telemetry.NewService(store, time.Now)
	id := uuid.New()
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	store.Fail(errors.New("down"))
	if err := svc.Record(t.Context(), id, telemetry.Sample{SampledAt: at}); err == nil {
		t.Fatal("a lost row was not reported")
	}
	if latest, err := svc.Latest(t.Context(), id); err != nil || latest == nil {
		t.Fatalf("the latest value must come from memory: %v %v", latest, err)
	}
	store.Fail(nil)
	if err := svc.Record(t.Context(), id, telemetry.Sample{SampledAt: at.Add(15 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if len(store.Rows(id)) != 1 {
		t.Fatalf("rows %v", store.Rows(id))
	}
}

func TestLatestFallsBackToStoredRow(t *testing.T) {
	store := servertest.NewMetrics()
	id := uuid.New()
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	if err := store.Insert(t.Context(), id, telemetry.Sample{SampledAt: at, CPUPercent: 7}); err != nil {
		t.Fatal(err)
	}
	restarted := telemetry.NewService(store, time.Now)
	latest, err := restarted.Latest(t.Context(), id)
	if err != nil || latest == nil || latest.CPUPercent != 7 {
		t.Fatalf("%+v %v", latest, err)
	}
	if none, err := restarted.Latest(t.Context(), uuid.New()); err != nil || none != nil {
		t.Fatalf("unknown server: %v %v", none, err)
	}
	restarted.Forget(id)
}

func TestValuesAreClamped(t *testing.T) {
	store := servertest.NewMetrics()
	svc := telemetry.NewService(store, time.Now)
	id := uuid.New()
	for _, c := range []struct{ in, want float64 }{{math.NaN(), 0}, {-5, 0}, {250, 100}, {math.Inf(1), 100}, {42.5, 42.5}} {
		if err := svc.Record(t.Context(), id, telemetry.Sample{SampledAt: time.Now(), CPUPercent: c.in, DiskUsedBytes: -1}); err != nil {
			t.Fatal(err)
		}
		latest, _ := svc.Latest(t.Context(), id)
		if latest.CPUPercent != c.want || latest.DiskUsedBytes != 0 {
			t.Errorf("%v became %v", c.in, latest.CPUPercent)
		}
	}
}

func TestPurgeKeepsSevenDays(t *testing.T) {
	store := servertest.NewMetrics()
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	svc := telemetry.NewService(store, func() time.Time { return now })
	id := uuid.New()
	for _, age := range []time.Duration{8 * 24 * time.Hour, 6 * 24 * time.Hour} {
		if err := store.Insert(t.Context(), id, telemetry.Sample{SampledAt: now.Add(-age)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(store.Rows(id)) != 1 {
		t.Fatalf("rows %v", store.Rows(id))
	}
}
