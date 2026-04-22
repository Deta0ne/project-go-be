package config

import (
	"fmt"
	"os"
	"time"

	"github.com/joho/godotenv"
)

type Config struct {
	Port          string
	DatabaseURL   string
	JWTSecret     string
	JWTIssuer     string
	JWTTTL        time.Duration
	AuthCookieKey string
	Env           string

	OpenAIAPIKey  string
	OpenAIModel   string
	OpenAITimeout time.Duration
}

func Load() (Config, error) {
	_ = godotenv.Load()

	jwtTTL, err := parseDurationEnv("JWT_TTL", 24*time.Hour)
	if err != nil {
		return Config{}, fmt.Errorf("config load: %w", err)
	}

	openAITimeout, err := parseDurationEnv("OPENAI_TIMEOUT", 20*time.Second)
	if err != nil {
		return Config{}, fmt.Errorf("config load: %w", err)
	}

	cfg := Config{
		Port:          getEnvOrDefault("PORT", "8080"),
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		JWTSecret:     os.Getenv("JWT_SECRET"),
		JWTIssuer:     getEnvOrDefault("JWT_ISSUER", "project-go-be"),
		JWTTTL:        jwtTTL,
		AuthCookieKey: getEnvOrDefault("AUTH_COOKIE_NAME", "auth_token"),
		Env:           getEnvOrDefault("ENV", "development"),

		OpenAIAPIKey:  os.Getenv("OPENAI_API_KEY"),
		OpenAIModel:   getEnvOrDefault("OPENAI_MODEL", "gpt-5-nano"),
		OpenAITimeout: openAITimeout,
	}

	if cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("config load: DATABASE_URL is required")
	}

	if cfg.JWTSecret == "" {
		return Config{}, fmt.Errorf("config load: JWT_SECRET is required")
	}

	if cfg.OpenAIAPIKey == "" {
		return Config{}, fmt.Errorf("config load: OPENAI_API_KEY is required")
	}

	return cfg, nil
}

func getEnvOrDefault(key string, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// parseDurationEnv reads an env variable as a time.Duration (e.g. "24h", "30m").
// Falls back to defaultVal when the variable is unset.
func parseDurationEnv(key string, defaultVal time.Duration) (time.Duration, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return defaultVal, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", key, raw, err)
	}
	return d, nil
}
