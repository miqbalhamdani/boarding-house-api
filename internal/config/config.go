package config

import (
	"errors"
	"fmt"

	"github.com/spf13/viper"
)

// Config holds all application configuration, loaded from environment
// variables (and an optional .env file for local development).
type Config struct {
	Env         string `mapstructure:"ENV"`
	Port        string `mapstructure:"PORT"`
	DatabaseURL string `mapstructure:"DATABASE_URL"`
	LogLevel    string `mapstructure:"LOG_LEVEL"`

	JWTSecret           string `mapstructure:"JWT_SECRET"`
	JWTAccessTTLMinutes int    `mapstructure:"JWT_ACCESS_TTL_MINUTES"`
	JWTRefreshTTLHours  int    `mapstructure:"JWT_REFRESH_TTL_HOURS"`

	// Payment gateway. The MVP ships a self-contained sandbox provider so the
	// tenant Pay Now flow works without external credentials; real providers
	// replace it via PAYMENT_GATEWAY_PROVIDER.
	PaymentGatewayProvider         string `mapstructure:"PAYMENT_GATEWAY_PROVIDER"`
	PaymentGatewayCheckoutBaseURL  string `mapstructure:"PAYMENT_GATEWAY_CHECKOUT_BASE_URL"`
	PaymentGatewayReturnURL        string `mapstructure:"PAYMENT_GATEWAY_RETURN_URL"`
	PaymentGatewayCheckoutTTLHours int    `mapstructure:"PAYMENT_GATEWAY_CHECKOUT_TTL_HOURS"`

	// Object storage (Module 10). STORAGE_BUCKET is one shared, private
	// application bucket; each upload category lives in its own top-level folder
	// inside it (payment-proofs/, room-photos/, images/ — see internal/storage).
	StorageEndpoint               string `mapstructure:"STORAGE_ENDPOINT"`
	StorageAccessKey              string `mapstructure:"STORAGE_ACCESS_KEY"`
	StorageSecretKey              string `mapstructure:"STORAGE_SECRET_KEY"`
	StorageBucket                 string `mapstructure:"STORAGE_BUCKET"`
	StorageUseSSL                 bool   `mapstructure:"STORAGE_USE_SSL"`
	StorageProofPresignTTLMinutes int    `mapstructure:"STORAGE_PROOF_PRESIGN_TTL_MINUTES"`

	// Browser-facing object-storage endpoint. Presigned URLs are signed against
	// this host so frontends can reach the store directly (the docker-internal
	// STORAGE_ENDPOINT, e.g. minio:9000, is unreachable from a browser). When
	// left empty it falls back to STORAGE_ENDPOINT and STORAGE_USE_SSL.
	StoragePublicEndpoint          string `mapstructure:"STORAGE_PUBLIC_ENDPOINT"`
	StoragePublicUseSSL            bool   `mapstructure:"STORAGE_PUBLIC_USE_SSL"`
	StorageUploadPresignTTLMinutes int    `mapstructure:"STORAGE_UPLOAD_PRESIGN_TTL_MINUTES"`

	// Payment-proof AI scanning. PROOF_SCANNER selects the implementation;
	// "noop" (the default) extracts nothing and marks every proof for manual
	// review, so the feature is inert until a real scanner is configured.
	ProofScanner            string `mapstructure:"PROOF_SCANNER"`
	ProofScanIntervalSecond int    `mapstructure:"PROOF_SCAN_INTERVAL_SECONDS"`
	ProofScanBatch          int    `mapstructure:"PROOF_SCAN_BATCH"`
	ProofScanMaxAttempts    int    `mapstructure:"PROOF_SCAN_MAX_ATTEMPTS"`
	// ProofScanPaddleURL is the base URL of the PaddleOCR sidecar
	// (ocr-service/). Deliberately empty by default: PROOF_SCANNER=paddle
	// without a URL degrades to the noop scanner instead of failing startup.
	ProofScanPaddleURL string `mapstructure:"PADDLE_OCR_URL"`
}

// Load reads configuration from the environment, falling back to a local
// .env file and sane defaults.
func Load() (*Config, error) {
	v := viper.New()

	v.SetDefault("ENV", "development")
	v.SetDefault("PORT", "8080")
	v.SetDefault("LOG_LEVEL", "info")
	v.SetDefault("JWT_ACCESS_TTL_MINUTES", 60)
	v.SetDefault("JWT_REFRESH_TTL_HOURS", 720)
	v.SetDefault("PAYMENT_GATEWAY_PROVIDER", "sandbox")
	v.SetDefault("PAYMENT_GATEWAY_CHECKOUT_BASE_URL", "https://sandbox.pay.local/checkout")
	v.SetDefault("PAYMENT_GATEWAY_RETURN_URL", "https://app.example.com/tenant/payment-result")
	v.SetDefault("PAYMENT_GATEWAY_CHECKOUT_TTL_HOURS", 24)
	v.SetDefault("STORAGE_ENDPOINT", "localhost:9000")
	v.SetDefault("STORAGE_ACCESS_KEY", "minioadmin")
	v.SetDefault("STORAGE_SECRET_KEY", "minioadmin")
	v.SetDefault("STORAGE_BUCKET", "second-house")
	v.SetDefault("STORAGE_USE_SSL", false)
	v.SetDefault("STORAGE_PROOF_PRESIGN_TTL_MINUTES", 15)
	// Empty on purpose: an unset public endpoint falls back to STORAGE_ENDPOINT
	// (and its SSL setting) inside NewMinioStore. A hardcoded default such as
	// localhost:9000 would silently sign every presigned URL against localhost
	// when only STORAGE_ENDPOINT is configured.
	v.SetDefault("STORAGE_PUBLIC_ENDPOINT", "")
	v.SetDefault("STORAGE_PUBLIC_USE_SSL", false)
	v.SetDefault("STORAGE_UPLOAD_PRESIGN_TTL_MINUTES", 15)
	v.SetDefault("PROOF_SCANNER", "noop")
	v.SetDefault("PROOF_SCAN_INTERVAL_SECONDS", 30)
	v.SetDefault("PROOF_SCAN_BATCH", 5)
	v.SetDefault("PROOF_SCAN_MAX_ATTEMPTS", 3)
	v.SetDefault("PADDLE_OCR_URL", "")

	v.SetConfigName(".env")
	v.SetConfigType("env")
	v.AddConfigPath(".")
	v.AddConfigPath("./..")

	// Read .env if present; ignore if the file simply doesn't exist.
	if err := v.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if !errors.As(err, &notFound) {
			return nil, fmt.Errorf("read config: %w", err)
		}
	}

	v.AutomaticEnv()

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}

	if cfg.DatabaseURL == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}

	if cfg.JWTSecret == "" {
		return nil, fmt.Errorf("JWT_SECRET is required")
	}

	return &cfg, nil
}
