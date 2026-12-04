// Package config loads settings from environment variables only.
package config

import (
	"fmt"
	"os"
)

type Config struct {
	Port          string
	DatabaseURL   string
	Gateway       string // "fake" for now; real provider later
	WebhookSecret string
}

func Load() (Config, error) {
	c := Config{
		Port:          env("PORT", "8080"),
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		Gateway:       env("PAYMENT_GATEWAY", "fake"),
		WebhookSecret: os.Getenv("WEBHOOK_SECRET"),
	}
	if c.DatabaseURL == "" {
		return c, fmt.Errorf("DATABASE_URL is required")
	}
	if len(c.WebhookSecret) < 16 {
		return c, fmt.Errorf("WEBHOOK_SECRET is required (min 16 characters)")
	}
	return c, nil
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
