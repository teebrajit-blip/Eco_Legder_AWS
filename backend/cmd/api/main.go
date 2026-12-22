package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"ecoledger/backend/internal/advisor"
	"ecoledger/backend/internal/api"
	"ecoledger/backend/internal/cloudops"
	"ecoledger/backend/internal/store"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://ecoledger:ecoledger_dev_password@localhost:5432/ecoledger?sslmode=disable"
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	corsOriginEnv := os.Getenv("CORS_ORIGIN")
	if corsOriginEnv == "" {
		corsOriginEnv = "http://localhost:5173"
	}
	allowedOrigins := map[string]bool{}
	var singleOrigin string
	for _, o := range strings.Split(corsOriginEnv, ",") {
		if trimmed := strings.TrimSpace(o); trimmed != "" {
			allowedOrigins[trimmed] = true
			singleOrigin = trimmed
		}
	}
	cookieSecure := strings.EqualFold(os.Getenv("COOKIE_SECURE"), "true")

	seedEmail := os.Getenv("DEFAULT_USER_EMAIL")
	if seedEmail == "" {
		seedEmail = "demo@ecoledger.local"
	}
	seedPassword := os.Getenv("DEFAULT_USER_PASSWORD")
	if seedPassword == "" {
		seedPassword = "ecoledger2026"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		log.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	st := store.New(pool)
	if err := st.Migrate(ctx); err != nil {
		log.Fatalf("migrate db: %v", err)
	}
	if err := st.EnsureSeedUser(ctx, seedEmail, seedPassword); err != nil {
		log.Fatalf("seed default user: %v", err)
	}
	if err := st.DeleteExpiredSessions(ctx); err != nil {
		log.Printf("warn: cleanup expired sessions: %v", err)
	}

	r := gin.Default()
	if err := r.SetTrustedProxies(nil); err != nil {
		log.Fatalf("configure trusted proxies: %v", err)
	}
	r.Use(func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" && allowedOrigins[origin] {
			c.Writer.Header().Set("Access-Control-Allow-Origin", origin)
			c.Writer.Header().Set("Access-Control-Allow-Credentials", "true")
			c.Writer.Header().Set("Vary", "Origin")
		} else if len(allowedOrigins) == 1 && singleOrigin != "*" {
			c.Writer.Header().Set("Access-Control-Allow-Origin", singleOrigin)
			c.Writer.Header().Set("Access-Control-Allow-Credentials", "true")
		}
		c.Writer.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		c.Writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	})

	srv := api.NewServer(st)
	srv.CookieSecure = cookieSecure
	srv.Advisor = advisor.NewFromEnv(ctx)
	if srv.Advisor.Enabled() {
		log.Printf("advisor: Amazon Bedrock enabled (model %s, region %s)", srv.Advisor.ModelID, srv.Advisor.Region)
	} else {
		log.Printf("advisor: Amazon Bedrock not configured; using local snapshot briefing")
	}
	srv.Ops = cloudops.NewFromEnv(ctx)
	if srv.Ops.Enabled() {
		log.Printf("cloudops: optional AWS integrations active (region %s, s3_bucket %q, sns_topic %q, metrics_namespace %q)",
			srv.Ops.Region, srv.Ops.Bucket, srv.Ops.Topic, srv.Ops.NS)
	} else {
		log.Printf("cloudops: S3/SNS/CloudWatch disabled (optional env vars not set)")
	}
	srv.RegisterRoutes(r)

	// When WEB_DIST is set (single-container deployment), serve the built React SPA
	// from the same origin as the API so session cookies work without CORS.
	if webDist := strings.TrimSpace(os.Getenv("WEB_DIST")); webDist != "" {
		indexPath := filepath.Join(webDist, "index.html")
		r.NoRoute(func(c *gin.Context) {
			reqPath := c.Request.URL.Path
			if strings.HasPrefix(reqPath, "/api/") || reqPath == "/api" || reqPath == "/health" {
				c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
				return
			}
			rel := strings.TrimPrefix(path.Clean("/"+reqPath), "/")
			filePath := filepath.Join(webDist, filepath.FromSlash(rel))
			if info, err := os.Stat(filePath); err == nil && !info.IsDir() {
				c.File(filePath)
				return
			}
			c.File(indexPath)
		})
	}

	log.Printf("EcoLedger API listening on :%s", port)
	if err := r.Run(":" + port); err != nil {
		log.Fatalf("server: %v", err)
	}
}
