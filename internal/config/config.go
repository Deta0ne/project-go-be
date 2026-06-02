package config

import (
	"fmt"
	"net/http"
	"os"
	"strings"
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

	// AllowedOrigins is the exact list of browser origins that may make
	// cross-origin requests against this API. Empty list = same-origin only
	// (CORS middleware becomes a no-op for browsers). Also reused as the WS
	// OriginPatterns list so the chat upgrade handshake stays in sync.
	AllowedOrigins []string

	// Cookie attributes for the auth cookie. Exposed as config so the cookie
	// can be tuned per deployment: cross-site browser FE needs SameSite=None
	// + Secure=true, same-origin setups keep the stricter Strict default.
	CookieSameSite http.SameSite
	CookieSecure   bool

	OpenAIAPIKey  string
	OpenAIModel   string
	OpenAITimeout time.Duration

	AgentEnabled   bool
	AgentHandle    string
	AgentModel     string
	AgentTimeout   time.Duration
	AgentUserID    string
	AgentUserEmail string
	AgentUsername  string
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
	agentTimeout, err := parseDurationEnv("AGENT_TIMEOUT", 60*time.Second)
	if err != nil {
		return Config{}, fmt.Errorf("config load: %w", err)
	}

	env := getEnvOrDefault("ENV", "development")

	sameSite, err := parseSameSite(os.Getenv("COOKIE_SAMESITE"), env)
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
		Env:           env,

		AllowedOrigins: parseCSV(os.Getenv("ALLOWED_ORIGINS")),
		CookieSameSite: sameSite,
		CookieSecure:   parseBoolEnv("COOKIE_SECURE", env == "production" || sameSite == http.SameSiteNoneMode),

		OpenAIAPIKey:  os.Getenv("OPENAI_API_KEY"),
		OpenAIModel:   getEnvOrDefault("OPENAI_MODEL", "gpt-5-nano"),
		OpenAITimeout: openAITimeout,

		AgentEnabled:   parseBoolEnv("AGENT_ENABLED", true),
		AgentHandle:    getEnvOrDefault("AGENT_HANDLE", "Samaritan"),
		AgentModel:     getEnvOrDefault("AGENT_MODEL", "gpt-4o-mini"),
		AgentTimeout:   agentTimeout,
		AgentUserID:    getEnvOrDefault("AGENT_USER_ID", "01J000000000000000SAMARIT"),
		AgentUserEmail: getEnvOrDefault("AGENT_USER_EMAIL", "samaritan@agent.local"),
		AgentUsername:  getEnvOrDefault("AGENT_USERNAME", "samaritan"),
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

// parseBoolEnv reads a "true"/"false" (case-insensitive) env variable,
// falling back to defaultVal when unset or unparseable.
func parseBoolEnv(key string, defaultVal bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "true", "1", "yes":
		return true
	case "false", "0", "no":
		return false
	default:
		return defaultVal
	}
}

// parseCSV splits a comma-separated env variable, trimming whitespace and
// dropping empty entries so trailing commas are forgiving.
func parseCSV(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseSameSite maps COOKIE_SAMESITE to http.SameSite. Defaults to Lax in
// development (cross-port localhost is same-site and Lax keeps fetch
// credentials working) and Strict in production.
func parseSameSite(raw, env string) (http.SameSite, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		if env == "production" {
			return http.SameSiteStrictMode, nil
		}
		return http.SameSiteLaxMode, nil
	case "strict":
		return http.SameSiteStrictMode, nil
	case "lax":
		return http.SameSiteLaxMode, nil
	case "none":
		return http.SameSiteNoneMode, nil
	default:
		return 0, fmt.Errorf("invalid COOKIE_SAMESITE %q (want strict|lax|none)", raw)
	}
}
