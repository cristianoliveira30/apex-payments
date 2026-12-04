// Package config loads settings from environment variables only.
package config

import (
	"fmt"
	"os"
)

type Config struct {
	Port          string
	DatabaseURL   string
	Gateway       string // "fake" or "juntosefaz"
	WebhookSecret string
	JSFBaseURL    string
	JSFToken      string
}

func Load() (Config, error) {
	c := Config{
		Port:          env("PORT", "8080"),
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		Gateway:       env("PAYMENT_GATEWAY", "fake"),
		WebhookSecret: os.Getenv("WEBHOOK_SECRET"),
		JSFBaseURL:    env("JSF_BASE_URL", "https://www.juntosefaz.com.br/gateway/api/v1"),
		JSFToken:      os.Getenv("JSF_TOKEN"),
	}
	if c.Gateway == "juntosefaz" && c.JSFToken == "" {
		return c, fmt.Errorf("JSF_TOKEN is required when PAYMENT_GATEWAY=juntosefaz")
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
