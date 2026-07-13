package main

import (
	"testing"

	"github.com/gerinsp/cronium/internal/cronium"
)

func TestValidateProductionConfig(t *testing.T) {
	valid := cronium.DefaultServerOptions()
	valid.APIKey = "0123456789abcdef0123456789abcdef"
	valid.DashboardUsername = "operator"
	valid.DashboardPassword = "strong-password-123"
	valid.AllowedOrigins = []string{"https://app.example.com"}

	signingSecret := "abcdef0123456789abcdef0123456789"
	if err := validateProductionConfig("production", valid, signingSecret); err != nil {
		t.Fatalf("valid production config rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*cronium.ServerOptions)
	}{
		{"short api key", func(options *cronium.ServerOptions) { options.APIKey = "short" }},
		{"missing dashboard username", func(options *cronium.ServerOptions) { options.DashboardUsername = "" }},
		{"short dashboard password", func(options *cronium.ServerOptions) { options.DashboardPassword = "short" }},
		{"wildcard cors", func(options *cronium.ServerOptions) { options.AllowedOrigins = []string{"*"} }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			options := valid
			test.mutate(&options)
			if err := validateProductionConfig("production", options, signingSecret); err == nil {
				t.Fatal("invalid production config was accepted")
			}
		})
	}

	if err := validateProductionConfig("production", valid, "short"); err == nil {
		t.Fatal("short callback signing secret was accepted")
	}
}

func TestDevelopmentConfigAllowsLocalDefaults(t *testing.T) {
	if err := validateProductionConfig("development", cronium.DefaultServerOptions(), ""); err != nil {
		t.Fatalf("development defaults rejected: %v", err)
	}
}
