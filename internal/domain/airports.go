package domain

// Airport is a tiny record of an airport we can search.
type Airport struct {
	Code string
	City string
}

// Airports is the list of airports the demo knows, keyed by IATA code.
//
// WHY A MAP KEYED BY CODE? Every request validates two codes. A map gives O(1)
// lookups by key. A slice would need a loop (O(n)) on every check.
// In a real system this would be loaded from a database or a data file; a map
// literal keeps the demo self-contained.
var Airports = map[string]Airport{
	"BOM": {"BOM", "Mumbai"},
	"DEL": {"DEL", "Delhi"},
	"BLR": {"BLR", "Bengaluru"},
	"MAA": {"MAA", "Chennai"},
	"HYD": {"HYD", "Hyderabad"},
	"CCU": {"CCU", "Kolkata"},
	"GOI": {"GOI", "Goa"},
	"AMD": {"AMD", "Ahmedabad"},
	"PNQ": {"PNQ", "Pune"},
	"COK": {"COK", "Kochi"},
	"DXB": {"DXB", "Dubai"},
	"MCT": {"MCT", "Muscat"},
	"SIN": {"SIN", "Singapore"},
	"LHR": {"LHR", "London Heathrow"},
}
