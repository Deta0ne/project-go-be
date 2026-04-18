package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Deta0ne/project-go-be/internal/config"
	"github.com/Deta0ne/project-go-be/internal/handler"
	"github.com/Deta0ne/project-go-be/internal/middleware"
	"github.com/Deta0ne/project-go-be/internal/service"
	"github.com/Deta0ne/project-go-be/internal/storage"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("connect postgres: %v", err)
	}
	defer pool.Close()

	userRepo := storage.NewPostgresUserRepository(pool)
	if err := userRepo.Init(ctx); err != nil {
		log.Fatalf("init user repository: %v", err)
	}

	authService, err := service.NewAuthService(userRepo, cfg.JWTSecret, cfg.JWTIssuer, cfg.JWTTTL)
	if err != nil {
		log.Fatalf("create auth service: %v", err)
	}

	userService := service.NewUserService(userRepo)

	authHandler := handler.NewAuthHandler(authService, cfg.AuthCookieKey, cfg.JWTTTL, cfg.Env)
	userHandler := handler.NewUserHandler(userService)
	authMiddleware := middleware.AuthMiddleware(authService, cfg.AuthCookieKey)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	mux.HandleFunc("POST /auth/register", authHandler.Register)
	mux.HandleFunc("POST /auth/login", authHandler.Login)
	mux.Handle("POST /auth/logout", authMiddleware(http.HandlerFunc(authHandler.Logout)))

	mux.HandleFunc("GET /users/{id}", userHandler.GetProfile)

	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           middleware.Logger(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		log.Printf("server listening on :%s", cfg.Port)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server listen: %v", err)
		}
	}()

	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("server shutdown: %v", err)
		os.Exit(1)
	}
}
