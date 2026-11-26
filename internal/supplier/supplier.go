// Package supplier defines what a flight supplier is, and provides fake
// ("mock") suppliers so the project runs without real airline API keys.
package supplier

import (
	"context"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// Supplier is anything that can search flights.
//
// WHY AN INTERFACE? (SOLID: Interface Segregation + Dependency Inversion)
//   - The aggregator depends on this small interface, not on a concrete airline.
//     Adding a real supplier (TripJack, Amadeus...) means writing one new type
//     with these two methods; the aggregator does not change. That is the
//     Open/Closed principle: open for extension, closed for modification.
//   - The interface has only the two methods the aggregator needs. A supplier
//     may also support booking, but searching code should not have to know.
//   - Tests can pass a fake Supplier that fails or panics on purpose.
type Supplier interface {
	// Name identifies the supplier in logs, metrics and API responses.
	Name() string
	// Search returns this supplier's offers for the query. It MUST respect
	// ctx: when ctx is cancelled or times out, return quickly with ctx.Err().
	Search(ctx context.Context, q domain.SearchQuery) ([]domain.Offer, error)
}
