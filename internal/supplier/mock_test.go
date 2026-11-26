package supplier

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

func TestScheduleIsDeterministic(t *testing.T) {
	q := domain.SearchQuery{From: "BOM", To: "DEL", Date: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), Adults: 1}
	a, b := Schedule(q), Schedule(q)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("the same route+date must always give the same flights")
	}
	if len(a) < 12 || len(a) > 20 {
		t.Fatalf("got %d flights, want 12-20", len(a))
	}
}

func TestMockRespectsContextCancel(t *testing.T) {
	m := NewMock(Profile{Name: "slow", MinLatency: time.Second, MaxLatency: time.Second, Coverage: 1})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := m.Search(ctx, domain.SearchQuery{From: "BOM", To: "DEL", Adults: 1})
	if err == nil || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("mock must stop waiting when the context ends (err=%v)", err)
	}
}
