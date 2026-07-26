package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/iqbal-hamdani/go-backend/internal/config"
	"github.com/iqbal-hamdani/go-backend/internal/database"
	"github.com/iqbal-hamdani/go-backend/internal/gateway"
	"github.com/iqbal-hamdani/go-backend/internal/handler"
	"github.com/iqbal-hamdani/go-backend/internal/proofscan"
	"github.com/iqbal-hamdani/go-backend/internal/repository"
	"github.com/iqbal-hamdani/go-backend/internal/server"
	"github.com/iqbal-hamdani/go-backend/internal/service"
	"github.com/iqbal-hamdani/go-backend/internal/storage"
	"github.com/iqbal-hamdani/go-backend/internal/worker"
	"github.com/iqbal-hamdani/go-backend/pkg/auth"
	"github.com/iqbal-hamdani/go-backend/pkg/logger"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal error", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	log := logger.New(cfg.Env)
	slog.SetDefault(log)

	// Root context cancelled on SIGINT/SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Database connection pool.
	pool, err := database.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	log.Info("connected to database")

	// Wire dependencies: repository -> service -> handler.
	userRepo := repository.NewUserRepository(pool)
	userSvc := service.NewUserService(userRepo)
	userHandler := handler.NewUserHandler(userSvc)
	healthHandler := handler.NewHealthHandler(pool)

	// Auth module.
	tokenManager := auth.NewManager(cfg.JWTSecret, cfg.JWTAccessTTLMinutes, cfg.JWTRefreshTTLHours)
	ownerRepo := repository.NewOwnerRepository(pool)
	tenantAuthRepo := repository.NewTenantAuthRepository(pool)
	authSvc := service.NewAuthService(ownerRepo, tenantAuthRepo, tokenManager)
	authHandler := handler.NewAuthHandler(authSvc, tokenManager)

	// Room management module.
	roomRepo := repository.NewRoomRepository(pool)
	billRepo := repository.NewBillRepository(pool)
	roomSvc := service.NewRoomService(roomRepo, billRepo)
	roomHandler := handler.NewRoomHandler(roomSvc, tokenManager)

	// Tenant management module.
	tenantRepo := repository.NewTenantRepository(pool)
	tenantSvc := service.NewTenantService(tenantRepo, billRepo)
	tenantHandler := handler.NewTenantHandler(tenantSvc, tokenManager)

	// Tenant onboarding module.
	onboardingRepo := repository.NewOnboardingRepository(pool)
	onboardingSvc := service.NewOnboardingService(onboardingRepo)
	onboardingHandler := handler.NewOnboardingHandler(onboardingSvc, tokenManager)

	// Monthly billing module.
	billSvc := service.NewBillService(billRepo)
	billHandler := handler.NewBillHandler(billSvc, tokenManager)

	// Object storage. Proof files live in a private MinIO bucket and are served
	// through short-lived presigned URLs; the API never proxies file bytes. It is
	// wired before the payment module because a payment can carry a proof.
	objectStore, err := storage.NewMinioStore(cfg.StorageEndpoint, cfg.StoragePublicEndpoint, cfg.StorageAccessKey, cfg.StorageSecretKey, cfg.StorageBucket, cfg.StorageUseSSL, cfg.StoragePublicUseSSL)
	if err != nil {
		return err
	}
	if err := objectStore.EnsureBucket(ctx); err != nil {
		return err
	}

	// Payment module: owner-recorded payments and tenant-submitted payment proofs
	// both land in `payments`, distinguished by status.
	paymentRepo := repository.NewPaymentRepository(pool)
	paymentProofRepo := repository.NewPaymentProofRepository(pool)
	paymentSvc := service.NewPaymentService(
		paymentRepo, paymentProofRepo, objectStore,
		time.Duration(cfg.StorageProofPresignTTLMinutes)*time.Minute,
	)
	paymentHandler := handler.NewPaymentHandler(paymentSvc, tokenManager)

	// Dashboard module.
	dashboardRepo := repository.NewDashboardRepository(pool)
	dashboardSvc := service.NewDashboardService(dashboardRepo, billRepo, paymentRepo)
	dashboardHandler := handler.NewDashboardHandler(dashboardSvc, tokenManager)

	// Tenant portal module. The MVP uses a self-contained sandbox gateway
	// provider so the Pay Now flow works without external credentials.
	gatewayProvider := gateway.NewSandboxProvider(
		cfg.PaymentGatewayProvider,
		cfg.PaymentGatewayCheckoutBaseURL,
		time.Duration(cfg.PaymentGatewayCheckoutTTLHours)*time.Hour,
	)
	tenantPortalRepo := repository.NewTenantPortalRepository(pool)
	gatewayRepo := repository.NewGatewayRepository(pool)
	tenantPortalSvc := service.NewTenantPortalService(tenantPortalRepo, gatewayRepo, gatewayProvider, cfg.PaymentGatewayReturnURL)
	tenantPortalHandler := handler.NewTenantPortalHandler(tenantPortalSvc, tokenManager)

	// Direct-upload module: presigned POST policies so frontends upload images
	// straight to the object store (the API never proxies file bytes).
	uploadSvc := service.NewUploadService(objectStore, time.Duration(cfg.StorageUploadPresignTTLMinutes)*time.Minute)
	uploadHandler := handler.NewUploadHandler(uploadSvc, tokenManager)

	// Background AI scan of submitted payment proofs. It only ever writes a
	// recommendation onto the proof row — verifying a payment stays a human action.
	proofScanWorker := worker.NewProofScanWorker(
		paymentProofRepo,
		proofscan.New(cfg.ProofScanner, proofscan.Deps{Objects: objectStore, PaddleURL: cfg.ProofScanPaddleURL}),
		time.Duration(cfg.ProofScanIntervalSecond)*time.Second,
		cfg.ProofScanBatch,
		cfg.ProofScanMaxAttempts,
	)
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		proofScanWorker.Run(ctx)
	}()

	router := server.NewRouter(cfg, healthHandler, userHandler, authHandler, roomHandler, tenantHandler, onboardingHandler, billHandler, paymentHandler, dashboardHandler, tenantPortalHandler, uploadHandler)

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Start server in the background.
	go func() {
		log.Info("server listening", "port", cfg.Port, "env", cfg.Env)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server error", "err", err)
			stop()
		}
	}()

	// Block until a shutdown signal arrives.
	<-ctx.Done()
	log.Info("shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	// ctx is already cancelled here, so the worker loop is on its way out; wait for
	// any in-flight scan to finish writing back before the pool closes.
	workers.Wait()
	return err
}
