package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Deta0ne/project-go-be/internal/ai"
	"github.com/Deta0ne/project-go-be/internal/config"
	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/Deta0ne/project-go-be/internal/handler"
	"github.com/Deta0ne/project-go-be/internal/middleware"
	"github.com/Deta0ne/project-go-be/internal/realtime"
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

	// Development: text handler at Debug level so the per-attempt AI logs are
	// visible in the terminal. Production: JSON handler at Info level for
	// structured ingestion (Loki / Datadog / CloudWatch / etc.).
	logLevel := slog.LevelInfo
	var handlerOpts slog.Handler
	if cfg.Env == "development" {
		logLevel = slog.LevelDebug
		handlerOpts = slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel})
	} else {
		handlerOpts = slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel})
	}
	slog.SetDefault(slog.New(handlerOpts))
	slog.Info("logger configured", "env", cfg.Env, "level", logLevel.String())

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("connect postgres: %v", err)
	}
	defer pool.Close()

	userRepo := storage.NewPostgresUserRepository(pool)
	projectRepo := storage.NewPostgresProjectRepository(pool)
	memberRepo := storage.NewPostgresMembershipRepository(pool)
	taskRepo := storage.NewPostgresTaskRepository(pool)
	roadmapRepo := storage.NewPostgresRoadmapRepository(pool)
	messageRepo := storage.NewPostgresMessageRepository(pool)

	// Init order matters: project_members, tasks, project_roadmaps and
	// project_messages all have FKs into projects + users.
	inits := []struct {
		name string
		fn   func(context.Context) error
	}{
		{"users", userRepo.Init},
		{"projects", projectRepo.Init},
		{"project_members", memberRepo.Init},
		{"tasks", taskRepo.Init},
		{"project_roadmaps", roadmapRepo.Init},
		{"project_messages", messageRepo.Init},
	}
	for _, step := range inits {
		if err := step.fn(ctx); err != nil {
			log.Fatalf("init %s repository: %v", step.name, err)
		}
	}
	if err := userRepo.EnsureAgentUser(ctx, cfg.AgentUserID, cfg.AgentUserEmail, cfg.AgentUsername); err != nil {
		log.Fatalf("ensure agent user: %v", err)
	}

	authService, err := service.NewAuthService(userRepo, cfg.JWTSecret, cfg.JWTIssuer, cfg.JWTTTL)
	if err != nil {
		log.Fatalf("create auth service: %v", err)
	}

	aiClient := ai.NewOpenAIClient(cfg.OpenAIAPIKey, cfg.OpenAIModel, cfg.OpenAITimeout)
	agentClient := ai.NewAgentClient(cfg.OpenAIAPIKey, cfg.AgentModel, cfg.AgentTimeout)

	hub := realtime.NewHub()

	userService := service.NewUserService(userRepo)
	projectService := service.NewProjectService(projectRepo, memberRepo, roadmapRepo, aiClient)
	taskService := service.NewTaskService(taskRepo, memberRepo)
	var agentService domain.AgentServicer
	if cfg.AgentEnabled {
		agentService = service.NewAgentService(
			agentClient,
			taskService,
			projectService,
			memberRepo,
			messageRepo,
			hub,
			userService,
			cfg.AgentHandle,
			cfg.AgentUserID,
			cfg.AgentTimeout,
		)
	}
	chatService := service.NewChatService(messageRepo, memberRepo, userRepo, hub, agentService, cfg.AgentHandle, cfg.AgentUserID)

	authHandler := handler.NewAuthHandler(authService, cfg.AuthCookieKey, cfg.JWTTTL, cfg.CookieSameSite, cfg.CookieSecure)
	userHandler := handler.NewUserHandler(userService)
	projectHandler := handler.NewProjectHandler(projectService, userRepo)
	taskHandler := handler.NewTaskHandler(taskService)
	chatHandler := handler.NewChatHandler(chatService, cfg.AllowedOrigins)
	authMiddleware := middleware.AuthMiddleware(authService, cfg.AuthCookieKey)

	// protected wraps a handler func with the auth middleware so route registration stays terse.
	protected := func(h http.HandlerFunc) http.Handler {
		return authMiddleware(http.HandlerFunc(h))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	mux.HandleFunc("POST /auth/register", authHandler.Register)
	mux.HandleFunc("POST /auth/login", authHandler.Login)
	mux.Handle("POST /auth/logout", authMiddleware(http.HandlerFunc(authHandler.Logout)))

	mux.HandleFunc("GET /users/{id}", userHandler.GetProfile)

	mux.Handle("POST /projects", protected(projectHandler.Create))
	mux.Handle("GET /projects", protected(projectHandler.List))
	mux.Handle("GET /projects/{id}", protected(projectHandler.Get))
	mux.Handle("PATCH /projects/{id}", protected(projectHandler.Update))
	mux.Handle("DELETE /projects/{id}", protected(projectHandler.Delete))

	mux.Handle("GET /projects/{id}/members", protected(projectHandler.ListMembers))
	mux.Handle("POST /projects/{id}/members", protected(projectHandler.AddMember))
	mux.Handle("PATCH /projects/{id}/members/{userId}", protected(projectHandler.UpdateMemberRole))
	mux.Handle("DELETE /projects/{id}/members/{userId}", protected(projectHandler.RemoveMember))

	mux.Handle("GET /projects/{id}/roadmap", protected(projectHandler.GetRoadmap))
	mux.Handle("POST /projects/{id}/roadmap/regenerate", protected(projectHandler.RegenerateRoadmap))

	mux.Handle("GET /projects/{id}/tasks", protected(taskHandler.ListByProject))
	mux.Handle("POST /projects/{id}/tasks", protected(taskHandler.CreateInProject))
	mux.Handle("GET /tasks/me", protected(taskHandler.ListMine))
	mux.Handle("GET /tasks/{id}", protected(taskHandler.Get))
	mux.Handle("PATCH /tasks/{id}", protected(taskHandler.Update))
	mux.Handle("DELETE /tasks/{id}", protected(taskHandler.Delete))

	mux.Handle("GET /projects/{id}/messages", protected(chatHandler.List))
	mux.Handle("POST /projects/{id}/messages", protected(chatHandler.Send))
	mux.Handle("DELETE /messages/{messageId}", protected(chatHandler.Delete))
	mux.Handle("GET /projects/{id}/ws", protected(chatHandler.Subscribe))

	// WriteTimeout must comfortably exceed cfg.OpenAITimeout (default 20s) so
	// the AI-backed POST /projects flow can finish before the server cuts the
	// connection. 35s leaves a 15s safety buffer over the 20s OpenAI default.
	// CORS must wrap the Logger so preflight (OPTIONS) short-circuits BEFORE
	// it reaches the auth middleware attached to individual routes — OPTIONS
	// never carries the auth cookie and would otherwise 401.
	handlerChain := middleware.CORS(cfg.AllowedOrigins)(middleware.Logger(mux))

	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handlerChain,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      35 * time.Second,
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
