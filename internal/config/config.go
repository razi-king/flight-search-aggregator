// Package config reads settings from environment variables.
//
// WHY ENVIRONMENT VARIABLES? It is the "12-factor app" convention: the same
// built binary runs on your laptop, in Docker and on Render; only the
// environment differs. Secrets never live in the code.
package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds every setting with a sensible default.
type Config struct {
	Port            string
	RedisURL        string        // empty → in-memory LRU cache
	CacheTTL        time.Duration // how long a search result stays fresh
	CacheSize       int           // LRU capacity (number of searches remembered)
	SupplierTimeout time.Duration // per-supplier deadline
	FanoutLimit     time.Duration // hard cap for one fan-out, even if shared
	BreakerFailures int           // failures in a row that open a breaker
	BreakerCoolDown time.Duration // how long a breaker stays open
	RatePerMinute   int
	RateBurst       int
	AllowedOrigins  []string
	OptionTTL       time.Duration // how long a shown option can be revalidated
	OptionStoreSize int           // max options remembered
	MinConnection   time.Duration // shortest allowed layover between trip legs
}

// Load reads the environment and fills defaults.
func Load() Config {
	return Config{
		Port:            str("PORT", "8080"),
		RedisURL:        os.Getenv("REDIS_URL"),
		CacheTTL:        dur("CACHE_TTL", 60*time.Second),
		CacheSize:       num("CACHE_SIZE", 1000),
		SupplierTimeout: dur("SUPPLIER_TIMEOUT", 1200*time.Millisecond),
		FanoutLimit:     dur("FANOUT_LIMIT", 3*time.Second),
		BreakerFailures: num("BREAKER_FAILURES", 3),
		BreakerCoolDown: dur("BREAKER_COOLDOWN", 20*time.Second),
		RatePerMinute:   num("RATE_PER_MINUTE", 60),
		RateBurst:       num("RATE_BURST", 10),
		AllowedOrigins:  list("ALLOWED_ORIGINS", "*"),
		OptionTTL:       dur("OPTION_TTL", 15*time.Minute),
		OptionStoreSize: num("OPTION_STORE_SIZE", 50000),
		MinConnection:   dur("MIN_CONNECTION", 90*time.Minute),
	}
}

// The helpers below each read ONE kind of value. Small, reusable, DRY.

func str(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func num(key string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil && n > 0 {
		return n
	}
	return def
}

// dur parses values like "1500ms", "2s", "1m".
func dur(key string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(key)); err == nil && d > 0 {
		return d
	}
	return def
}

func list(key, def string) []string {
	var out []string
	for _, p := range strings.Split(str(key, def), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
