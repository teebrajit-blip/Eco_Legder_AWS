package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ecoledger/backend/internal/advisor"
	"ecoledger/backend/internal/allocation"
	"ecoledger/backend/internal/analytics"
	"ecoledger/backend/internal/auth"
	"ecoledger/backend/internal/cloudops"
	"ecoledger/backend/internal/footprint"
	"ecoledger/backend/internal/ingest"
	"ecoledger/backend/internal/ledger"
	"ecoledger/backend/internal/report"
	"ecoledger/backend/internal/scheduler"
	"ecoledger/backend/internal/store"
	"ecoledger/backend/internal/validate"

	"github.com/gin-gonic/gin"
)

type AuthStore interface {
	GetUserByEmail(ctx context.Context, email string) (*store.User, error)
	CreateUser(ctx context.Context, email, passwordHash string) (*store.User, error)
	CreateSession(ctx context.Context, userID int, tokenHash string, expiresAt time.Time) error
	GetSessionUser(ctx context.Context, tokenHash string) (*store.User, time.Time, error)
	DeleteSession(ctx context.Context, tokenHash string) error
	DeleteExpiredSessions(ctx context.Context) error
}

type Server struct {
	Store        *store.Store
	Auth         AuthStore
	Advisor      *advisor.Advisor
	Ops          *cloudops.Ops
	CookieSecure bool
}

func NewServer(st *store.Store) *Server {
	var a AuthStore
	if st != nil {
		a = st
	}
	return &Server{Store: st, Auth: a}
}

func (s *Server) RegisterRoutes(r *gin.Engine) {
	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok", "service": "ecoledger-api"})
	})

	g := r.Group("/api")
	{
		// Public auth routes
		g.POST("/auth/register", s.handleRegister)
		g.POST("/auth/login", s.handleLogin)
		g.POST("/auth/logout", s.handleLogout)

		// Protected routes requiring a valid server-side session
		authed := g.Group("")
		authed.Use(s.requireAuth())
		{
			authed.GET("/auth/me", s.handleMe)
			authed.POST("/ingest/batches", s.handleIngestBatches)
			authed.POST("/ingest/readings", s.handleIngestReadings)
			authed.GET("/quality", s.handleQuality)
			authed.POST("/runs", s.handleCreateRun)
			authed.GET("/runs/latest", s.handleLatestRun)
			authed.GET("/summary", s.handleSummary)
			authed.GET("/batches", s.handleListBatches)
			authed.GET("/batches/:id", s.handleGetBatch)
			authed.GET("/batches/:id/explain", s.handleExplainBatch)
			authed.GET("/waterfall", s.handleWaterfall)
			authed.GET("/trends", s.handleTrends)
			authed.GET("/products/compare", s.handleProductsCompare)
			authed.GET("/anomalies", s.handleAnomalies)
			authed.GET("/recommendations", s.handleRecommendations)
			authed.POST("/whatif", s.handleWhatIf)
			authed.GET("/factors", s.handleFactors)
			authed.GET("/products", s.handleProducts)
			authed.POST("/advisor", s.handleAdvisor)
			authed.GET("/reports/batch/:id.csv", s.handleBatchReportCSV)
			authed.GET("/reports/summary.csv", s.handleSummaryReportCSV)
		}
	}
}

func (s *Server) extractSessionToken(c *gin.Context) string {
	if tok, err := c.Cookie(auth.SessionCookieName); err == nil && strings.TrimSpace(tok) != "" {
		return strings.TrimSpace(tok)
	}
	hdr := c.GetHeader("Authorization")
	if len(hdr) > 7 && strings.EqualFold(hdr[:7], "Bearer ") {
		return strings.TrimSpace(hdr[7:])
	}
	return ""
}

func (s *Server) setSessionCookie(c *gin.Context, rawToken string, maxAgeSec int) {
	secure := s.CookieSecure || c.Request.TLS != nil
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    rawToken,
		Path:     "/",
		MaxAge:   maxAgeSec,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) requireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		rawToken := s.extractSessionToken(c)
		if rawToken == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
			return
		}
		tokenHash := auth.HashToken(rawToken)
		user, expiresAt, err := s.Auth.GetSessionUser(c.Request.Context(), tokenHash)
		if err != nil {
			if errors.Is(err, store.ErrSessionNotFound) {
				s.setSessionCookie(c, "", -1)
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "session invalid or expired"})
				return
			}
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "failed to verify session"})
			return
		}
		c.Set("user", user)
		c.Set("session_expires_at", expiresAt)
		c.Next()
	}
}

func (s *Server) issueSession(c *gin.Context, user *store.User) (time.Time, error) {
	rawToken, tokenHash, err := auth.GenerateSessionToken()
	if err != nil {
		return time.Time{}, err
	}
	expiresAt := time.Now().UTC().Add(auth.SessionTTL)
	if err := s.Auth.CreateSession(c.Request.Context(), user.ID, tokenHash, expiresAt); err != nil {
		return time.Time{}, err
	}
	s.setSessionCookie(c, rawToken, int(auth.SessionTTL.Seconds()))
	return expiresAt, nil
}

func (s *Server) handleRegister(c *gin.Context) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	email, err := auth.NormalizeEmail(req.Email)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	user, err := s.Auth.CreateUser(c.Request.Context(), email, hash)
	if err != nil {
		if errors.Is(err, store.ErrEmailExists) {
			c.JSON(http.StatusConflict, gin.H{"error": "an account with that email already exists"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create account"})
		return
	}
	expiresAt, err := s.issueSession(c, user)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create session"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{
		"user":       gin.H{"id": user.ID, "email": user.Email},
		"expires_at": expiresAt,
	})
}

func (s *Server) handleLogin(c *gin.Context) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	email, err := auth.NormalizeEmail(req.Email)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credentials"})
		return
	}
	ctx := c.Request.Context()
	user, err := s.Auth.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, store.ErrUserNotFound) {
			auth.ConsumeDummyCompare(req.Password)
			c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credentials"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "login failed"})
		return
	}
	if !auth.VerifyPassword(user.PasswordHash, req.Password) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credentials"})
		return
	}
	_ = s.Auth.DeleteExpiredSessions(ctx)
	expiresAt, err := s.issueSession(c, user)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create session"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"user":       gin.H{"id": user.ID, "email": user.Email},
		"expires_at": expiresAt,
	})
}

func (s *Server) handleLogout(c *gin.Context) {
	if rawToken := s.extractSessionToken(c); rawToken != "" {
		_ = s.Auth.DeleteSession(c.Request.Context(), auth.HashToken(rawToken))
	}
	s.setSessionCookie(c, "", -1)
	c.JSON(http.StatusOK, gin.H{"status": "signed_out"})
}

func (s *Server) handleMe(c *gin.Context) {
	user := c.MustGet("user").(*store.User)
	expiresAt := c.MustGet("session_expires_at").(time.Time)
	c.JSON(http.StatusOK, gin.H{
		"user":       gin.H{"id": user.ID, "email": user.Email},
		"expires_at": expiresAt,
	})
}

func (s *Server) handleIngestBatches(c *gin.Context) {
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "missing multipart file"})
		return
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "could not read upload"})
		return
	}
	raw, err := ingest.ParseBatchesCSV(bytes.NewReader(data))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ctx := c.Request.Context()
	machines, _, err := s.Store.LoadMachines(ctx, 1)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	products, err := s.Store.LoadProducts(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	clean, flags, rejected := validate.ValidateBatches(1, raw, products, machines)
	upserted, err := s.Store.UpsertBatchesWithFlags(ctx, 1, clean, flags)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	s.archiveUpload(ctx, "batches", header.Filename, data)

	c.JSON(http.StatusOK, gin.H{
		"parsed_rows":      len(raw),
		"batches_upserted": upserted,
		"rejected_rows":    rejected,
		"flags_created":    len(flags),
		"flags":            flags,
	})
}

func (s *Server) handleIngestReadings(c *gin.Context) {
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "missing multipart file"})
		return
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "could not read upload"})
		return
	}
	raw, err := ingest.ParseReadingsCSV(bytes.NewReader(data))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ctx := c.Request.Context()
	machines, _, err := s.Store.LoadMachines(ctx, 1)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	clean, flags, rejected := validate.ValidateReadings(1, raw, machines)
	upserted, err := s.Store.UpsertReadingsWithFlags(ctx, clean, flags)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	s.archiveUpload(ctx, "readings", header.Filename, data)

	c.JSON(http.StatusOK, gin.H{
		"parsed_rows":       len(raw),
		"readings_upserted": upserted,
		"rejected_rows":     rejected,
		"flags_created":     len(flags),
		"flags":             flags,
	})
}

func (s *Server) handleQuality(c *gin.Context) {
	ctx := c.Request.Context()
	rows, err := s.Store.Pool.Query(ctx, `
		SELECT d.id, COALESCE(m.code, 'factory-meter'), d.ts, d.kind, d.detail, d.created_at
		FROM data_quality_flags d
		LEFT JOIN machines m ON m.id = d.machine_id
		ORDER BY d.id DESC LIMIT 200`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()

	type flagDTO struct {
		ID        int        `json:"id"`
		Meter     string     `json:"meter"`
		TS        *time.Time `json:"ts"`
		Kind      string     `json:"kind"`
		Detail    string     `json:"detail"`
		CreatedAt time.Time  `json:"created_at"`
	}
	var flags = make([]flagDTO, 0)
	for rows.Next() {
		var f flagDTO
		if err := rows.Scan(&f.ID, &f.Meter, &f.TS, &f.Kind, &f.Detail, &f.CreatedAt); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		flags = append(flags, f)
	}

	// Daily quality score = 1 - (flagged or estimated intervals / total intervals)
	dRows, err := s.Store.Pool.Query(ctx, `
		WITH daily_readings AS (
			SELECT date_trunc('day', ts)::date AS day,
			       COUNT(*) AS total,
			       COUNT(*) FILTER (WHERE quality = 'estimated') AS est
			FROM meter_readings
			GROUP BY 1
		),
		daily_flags AS (
			SELECT date_trunc('day', ts)::date AS day, COUNT(*) AS flag_cnt
			FROM data_quality_flags
			WHERE ts IS NOT NULL
			GROUP BY 1
		)
		SELECT r.day::text, r.total, r.est, COALESCE(f.flag_cnt, 0)
		FROM daily_readings r
		LEFT JOIN daily_flags f ON f.day = r.day
		ORDER BY r.day`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer dRows.Close()

	type dayScore struct {
		Day       string  `json:"day"`
		Total     int     `json:"total"`
		Estimated int     `json:"estimated"`
		Flagged   int     `json:"flagged"`
		Score     float64 `json:"score"`
	}
	var daily = make([]dayScore, 0)
	var sumScore float64
	for dRows.Next() {
		var d dayScore
		if err := dRows.Scan(&d.Day, &d.Total, &d.Estimated, &d.Flagged); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		bad := d.Estimated + d.Flagged
		if bad > d.Total {
			bad = d.Total
		}
		if d.Total > 0 {
			d.Score = math.Round((1.0-float64(bad)/float64(d.Total))*10000) / 10000
		} else {
			d.Score = 1.0
		}
		sumScore += d.Score
		daily = append(daily, d)
	}
	overall := 1.0
	if len(daily) > 0 {
		overall = math.Round((sumScore/float64(len(daily)))*10000) / 10000
	}

	c.JSON(http.StatusOK, gin.H{
		"overall_score": overall,
		"daily_scores":  daily,
		"flags":         flags,
	})
}

func (s *Server) handleCreateRun(c *gin.Context) {
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	_ = c.ShouldBindJSON(&req)

	ctx := c.Request.Context()

	// Serialize calculation runs so concurrent requests cannot fork the hash chain.
	const runLockKey int64 = 0x65636f6c65646772 // "ecoledgr"
	lockConn, err := s.Store.Pool.Acquire(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock($1)`, runLockKey); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer func() {
		_, _ = lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, runLockKey)
	}()

	from, to, err := s.Store.LoadDataRange(ctx)
	if err != nil && req.From == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "no production batches available to calculate"})
		return
	}
	if req.From != "" {
		t, err := time.Parse(time.RFC3339, req.From)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid from timestamp (RFC3339 required)"})
			return
		}
		from = t.UTC().Truncate(15 * time.Minute)
	}
	if req.To != "" {
		t, err := time.Parse(time.RFC3339, req.To)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid to timestamp (RFC3339 required)"})
			return
		}
		to = t.UTC().Truncate(15 * time.Minute)
	}
	if !to.After(from) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "calculation range must have to after from"})
		return
	}

	_, machines, err := s.Store.LoadMachines(ctx, 1)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	batches, usages, err := s.Store.LoadBatchesAndUsages(ctx, 1, from, to)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	readings, err := s.Store.LoadReadingsMap(ctx, 1, from, to)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	factors, err := s.Store.LoadEmissionFactors(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	mults, err := s.Store.LoadHourlyMultipliers(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 1. Allocation
	allocOut := allocation.Run(from, to, machines, usages, readings, allocation.DefaultLoadFactor)

	// 2. Footprint
	bMetas := make([]footprint.BatchMeta, len(batches))
	for i, b := range batches {
		bMetas[i] = footprint.BatchMeta{ID: b.ID, Quantity: b.Quantity}
	}
	footprints := footprint.Compute(bMetas, allocOut.Slices, factors, "IN-SOUTH", mults)
	fpByBatch := map[int]footprint.BatchFootprint{}
	for _, fp := range footprints {
		fpByBatch[fp.BatchID] = fp
	}

	// 3. Analytics (Baseline regression + anomalies + explanations)
	// Compute idle share around each batch (+/- 1h before batch on primary machine)
	samples := make([]analytics.BatchSample, 0, len(batches))
	for _, b := range batches {
		fp := fpByBatch[b.ID]
		durHrs := b.EndTS.Sub(b.StartTS).Hours()
		avgKW := 0.0
		if durHrs > 0 {
			avgKW = fp.EnergyKWh / durHrs
		}
		idleAround := computeIdleShareAround(allocOut.Slices, b.PrimaryMach, b.StartTS.Add(-time.Hour), b.EndTS)
		startMult := 1.0
		if m, ok := mults[b.StartTS.UTC().Hour()]; ok {
			startMult = m
		}
		samples = append(samples, analytics.BatchSample{
			BatchID:         b.ID,
			BatchCode:       b.BatchCode,
			ProductID:       b.ProductID,
			ProductCode:     b.ProductCode,
			Quantity:        b.Quantity,
			RuntimeHours:    durHrs,
			EnergyKWh:       fp.EnergyKWh,
			WaterL:          fp.WaterL,
			AvgPowerKW:      avgKW,
			IdleShareAround: idleAround,
			StartHourMult:   startMult,
		})
	}
	anaRes := analytics.Analyze(samples)

	// 4. Scheduler
	var flexBatches []scheduler.FlexibleBatch
	var bookings []scheduler.Booking
	for _, b := range batches {
		bookings = append(bookings, scheduler.Booking{
			BatchID:   b.ID,
			MachineID: b.PrimaryMach,
			Start:     b.StartTS,
			End:       b.EndTS,
		})
		if b.Flexible && b.WindowStart != nil && b.WindowEnd != nil {
			fp := fpByBatch[b.ID]
			flexBatches = append(flexBatches, scheduler.FlexibleBatch{
				BatchID:      b.ID,
				BatchCode:    b.BatchCode,
				MachineID:    b.PrimaryMach,
				CurrentStart: b.StartTS,
				CurrentEnd:   b.EndTS,
				WindowStart:  *b.WindowStart,
				WindowEnd:    *b.WindowEnd,
				EnergyKWh:    fp.EnergyKWh,
				CurrentCO2e:  fp.CO2eKG,
			})
		}
	}
	efGrid := 0.70
	for _, f := range factors {
		if f.Resource == "electricity" {
			efGrid = f.Value
			break
		}
	}
	recs := scheduler.Recommend(flexBatches, bookings, efGrid, mults)

	// 5. Hash chain
	prevHash, err := s.Store.GetLatestRunHash(ctx)
	if err != nil {
		prevHash = "GENESIS"
	}
	const methodVer = "v1.0.0"
	runHash := ledger.ComputeRunHash(prevHash, methodVer, from, to, allocOut.Conservation.Passed, footprints)

	runID, err := s.Store.SaveRunResults(
		ctx, methodVer,
		map[string]any{
			"load_factor":      allocation.DefaultLoadFactor,
			"regression_notes": anaRes.Notes,
			"scatter":          anaRes.Predictions,
		},
		from, to, prevHash, runHash,
		allocOut.Conservation, allocOut.Slices, footprints, anaRes.Anomalies, recs,
	)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	s.recordRunCloudOps(ctx, runID, methodVer, from, to, prevHash, runHash,
		allocOut.Conservation, footprints, anaRes.Anomalies, recs)

	c.JSON(http.StatusOK, gin.H{
		"run_id":           runID,
		"hash":             runHash,
		"prev_hash":        prevHash,
		"conservation":     allocOut.Conservation,
		"batches_computed": len(footprints),
		"anomalies_found":  len(anaRes.Anomalies),
		"recommendations":  len(recs),
		"regression_notes": anaRes.Notes,
	})
}

func computeIdleShareAround(slices []allocation.Slice, machineID int, winStart, winEnd time.Time) float64 {
	var idle, total float64
	for _, sl := range slices {
		if sl.Resource != "electricity" || sl.MachineID == nil || *sl.MachineID != machineID {
			continue
		}
		if sl.SliceEnd.After(winStart) && sl.SliceStart.Before(winEnd) {
			total += sl.Amount
			if sl.Category == "idle" {
				idle += sl.Amount
			}
		}
	}
	if total <= 0 {
		return 0
	}
	return idle / total
}

func (s *Server) latestRunID(ctx context.Context) (int, error) {
	var id int
	err := s.Store.Pool.QueryRow(ctx, `SELECT id FROM calculation_runs WHERE status = 'completed' ORDER BY id DESC LIMIT 1`).Scan(&id)
	return id, err
}

func (s *Server) handleLatestRun(c *gin.Context) {
	ctx := c.Request.Context()
	var id int
	var startedAt, rStart, rEnd time.Time
	var methodVer, prevHash, hash, status string
	var conserved bool
	var maxDiff float64
	var paramsJSON []byte
	err := s.Store.Pool.QueryRow(ctx, `
		SELECT id, started_at, method_version, params, range_start, range_end, prev_hash, hash, status, conservation_passed, conservation_max_diff
		FROM calculation_runs ORDER BY id DESC LIMIT 1`).Scan(
		&id, &startedAt, &methodVer, &paramsJSON, &rStart, &rEnd, &prevHash, &hash, &status, &conserved, &maxDiff,
	)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"exists": false})
		return
	}
	var params map[string]any
	_ = json.Unmarshal(paramsJSON, &params)
	c.JSON(http.StatusOK, gin.H{
		"exists":                true,
		"run_id":                id,
		"started_at":            startedAt,
		"method_version":        methodVer,
		"params":                params,
		"range_start":           rStart,
		"range_end":             rEnd,
		"prev_hash":             prevHash,
		"hash":                  hash,
		"status":                status,
		"conservation_passed":   conserved,
		"conservation_max_diff": maxDiff,
	})
}

func (s *Server) handleSummary(c *gin.Context) {
	ctx := c.Request.Context()
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"has_run": false})
		return
	}
	var totalE, totalW, totalG, totalC, totalUnits, avgMeasured float64
	var batchCount int
	err = s.Store.Pool.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(SUM(bf.energy_kwh),0), COALESCE(SUM(bf.water_l),0),
		       COALESCE(SUM(bf.gas_m3),0), COALESCE(SUM(bf.co2e_kg),0),
		       COALESCE(SUM(pb.quantity),0), COALESCE(AVG(bf.measured_share),0)
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		WHERE bf.run_id = $1`, runID).Scan(
		&batchCount, &totalE, &totalW, &totalG, &totalC, &totalUnits, &avgMeasured,
	)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var anomalyCount, recCount int
	_ = s.Store.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM anomaly_records WHERE run_id = $1`, runID).Scan(&anomalyCount)
	_ = s.Store.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM recommendations WHERE run_id = $1`, runID).Scan(&recCount)

	c.JSON(http.StatusOK, gin.H{
		"has_run":              true,
		"run_id":               runID,
		"batch_count":          batchCount,
		"total_energy_kwh":     totalE,
		"total_water_l":        totalW,
		"total_gas_m3":         totalG,
		"total_co2e_kg":        totalC,
		"total_units":          totalUnits,
		"avg_measured_share":   avgMeasured,
		"anomaly_count":        anomalyCount,
		"recommendation_count": recCount,
	})
}

func (s *Server) handleListBatches(c *gin.Context) {
	ctx := c.Request.Context()
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusOK, []any{})
		return
	}
	productFilter := strings.TrimSpace(c.Query("product"))
	anomOnly := c.Query("anomalous") == "true"

	query := `
		SELECT pb.id, pb.batch_code, p.code, pb.quantity, pb.start_ts, pb.end_ts, pb.flexible,
		       bf.energy_kwh, bf.water_l, bf.gas_m3, bf.co2e_kg,
		       bf.energy_per_unit, bf.water_per_unit, bf.co2e_per_unit, bf.measured_share,
		       COALESCE((SELECT severity FROM anomaly_records ar WHERE ar.run_id = bf.run_id AND ar.batch_id = pb.id ORDER BY ABS(ar.z_score) DESC LIMIT 1), '')
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		JOIN products p ON p.id = pb.product_id
		WHERE bf.run_id = $1`
	args := []any{runID}
	if productFilter != "" {
		args = append(args, productFilter)
		query += fmt.Sprintf(" AND p.code = $%d", len(args))
	}
	if anomOnly {
		query += " AND EXISTS (SELECT 1 FROM anomaly_records ar WHERE ar.run_id = bf.run_id AND ar.batch_id = pb.id)"
	}
	query += " ORDER BY pb.start_ts DESC"

	rows, err := s.Store.Pool.Query(ctx, query, args...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()

	type batchRow struct {
		ID            int       `json:"id"`
		BatchCode     string    `json:"batch_code"`
		ProductCode   string    `json:"product_code"`
		Quantity      float64   `json:"quantity"`
		StartTS       time.Time `json:"start_ts"`
		EndTS         time.Time `json:"end_ts"`
		Flexible      bool      `json:"flexible"`
		EnergyKWh     float64   `json:"energy_kwh"`
		WaterL        float64   `json:"water_l"`
		GasM3         float64   `json:"gas_m3"`
		CO2eKG        float64   `json:"co2e_kg"`
		EnergyPerUnit float64   `json:"energy_per_unit"`
		WaterPerUnit  float64   `json:"water_per_unit"`
		CO2ePerUnit   float64   `json:"co2e_per_unit"`
		MeasuredShare float64   `json:"measured_share"`
		AnomalySev    string    `json:"anomaly_severity"`
	}
	var out = make([]batchRow, 0)
	for rows.Next() {
		var r batchRow
		if err := rows.Scan(
			&r.ID, &r.BatchCode, &r.ProductCode, &r.Quantity, &r.StartTS, &r.EndTS, &r.Flexible,
			&r.EnergyKWh, &r.WaterL, &r.GasM3, &r.CO2eKG,
			&r.EnergyPerUnit, &r.WaterPerUnit, &r.CO2ePerUnit, &r.MeasuredShare, &r.AnomalySev,
		); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		out = append(out, r)
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) handleGetBatch(c *gin.Context) {
	ctx := c.Request.Context()
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid batch id"})
		return
	}
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "no calculation run"})
		return
	}
	var code, prod string
	var qty, e, w, g, co2, epu, wpu, cpu, ms float64
	var startTS, endTS time.Time
	err = s.Store.Pool.QueryRow(ctx, `
		SELECT pb.batch_code, p.code, pb.quantity, pb.start_ts, pb.end_ts,
		       bf.energy_kwh, bf.water_l, bf.gas_m3, bf.co2e_kg,
		       bf.energy_per_unit, bf.water_per_unit, bf.co2e_per_unit, bf.measured_share
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		JOIN products p ON p.id = pb.product_id
		WHERE bf.run_id = $1 AND pb.id = $2`, runID, id).Scan(
		&code, &prod, &qty, &startTS, &endTS, &e, &w, &g, &co2, &epu, &wpu, &cpu, &ms,
	)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "batch not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"id": id, "batch_code": code, "product_code": prod, "quantity": qty,
		"start_ts": startTS, "end_ts": endTS,
		"energy_kwh": e, "water_l": w, "gas_m3": g, "co2e_kg": co2,
		"energy_per_unit": epu, "water_per_unit": wpu, "co2e_per_unit": cpu,
		"measured_share": ms, "run_id": runID,
	})
}

func (s *Server) handleExplainBatch(c *gin.Context) {
	ctx := c.Request.Context()
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid batch id"})
		return
	}
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "no calculation run"})
		return
	}

	var batchCode, productCode, runHash string
	var qty, eKWh, wL, gM3, co2eKG, ms float64
	var startTS, endTS time.Time
	var efID *int
	err = s.Store.Pool.QueryRow(ctx, `
		SELECT pb.batch_code, p.code, pb.quantity, pb.start_ts, pb.end_ts,
		       bf.energy_kwh, bf.water_l, bf.gas_m3, bf.co2e_kg, bf.measured_share,
		       bf.emission_factor_id, cr.hash
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		JOIN products p ON p.id = pb.product_id
		JOIN calculation_runs cr ON cr.id = bf.run_id
		WHERE bf.run_id = $1 AND pb.id = $2`, runID, id).Scan(
		&batchCode, &productCode, &qty, &startTS, &endTS, &eKWh, &wL, &gM3, &co2eKG, &ms, &efID, &runHash,
	)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "batch not found"})
		return
	}

	// Slices used
	slRows, err := s.Store.Pool.Query(ctx, `
		SELECT COALESCE(m.code, 'factory-meter'), a.resource, a.slice_start, a.slice_end, a.amount, a.level
		FROM allocation_slices a
		LEFT JOIN machines m ON m.id = a.machine_id
		WHERE a.run_id = $1 AND a.batch_id = $2
		ORDER BY a.resource, a.slice_start`, runID, id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer slRows.Close()

	type sliceDTO struct {
		Machine    string    `json:"machine"`
		Resource   string    `json:"resource"`
		SliceStart time.Time `json:"slice_start"`
		SliceEnd   time.Time `json:"slice_end"`
		Amount     float64   `json:"amount"`
		Level      string    `json:"level"`
	}
	byRes := map[string][]sliceDTO{}
	hoursUsed := map[int]bool{}
	for slRows.Next() {
		var sl sliceDTO
		if err := slRows.Scan(&sl.Machine, &sl.Resource, &sl.SliceStart, &sl.SliceEnd, &sl.Amount, &sl.Level); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		byRes[sl.Resource] = append(byRes[sl.Resource], sl)
		hoursUsed[sl.SliceEnd.UTC().Hour()] = true
	}

	mults, _ := s.Store.LoadHourlyMultipliers(ctx)
	usedMults := map[int]float64{}
	for h := range hoursUsed {
		usedMults[h] = mults[h]
	}

	var efInfo any
	efVal := 0.70
	if efID != nil {
		var ef footprint.EmissionFactor
		err := s.Store.Pool.QueryRow(ctx, `
			SELECT id, resource, scope, region, value, unit, source, version, valid_from, valid_to
			FROM emission_factors WHERE id = $1`, *efID).Scan(
			&ef.ID, &ef.Resource, &ef.Scope, &ef.Region, &ef.Value, &ef.Unit, &ef.Source, &ef.Version, &ef.ValidFrom, &ef.ValidTo,
		)
		if err == nil {
			efVal = ef.Value
			efInfo = ef
		}
	}
	gasEF := 2.00
	if factors, err := s.Store.LoadEmissionFactors(ctx); err == nil {
		for _, f := range factors {
			if f.Resource == "gas" && f.Region == "IN-SOUTH" {
				gasEF = f.Value
				break
			}
		}
	}
	qtyDiv := qty
	if qtyDiv <= 0 {
		qtyDiv = 1
	}
	formula := fmt.Sprintf(
		"CO2e = sum(electricity_slice * %.2f kgCO2e/kWh * hourly_mult) + (%.3f m3 gas * %.2f kgCO2e/m3) = %.3f kgCO2e (%.4f kgCO2e/unit over %.0f units; water %.1f L has no carbon term in v1)",
		efVal, gM3, gasEF, co2eKG, co2eKG/qtyDiv, qtyDiv, wL,
	)

	c.JSON(http.StatusOK, gin.H{
		"batch": gin.H{
			"id": id, "batch_code": batchCode, "product_code": productCode,
			"quantity": qty, "start_ts": startTS, "end_ts": endTS,
		},
		"totals": gin.H{
			"energy_kwh": eKWh, "water_l": wL, "gas_m3": gM3, "co2e_kg": co2eKG, "measured_share": ms,
		},
		"slices_by_resource": byRes,
		"allocation_methods": gin.H{
			"measured":  "Level 1: direct machine sub-meter split by overlap fraction & weight",
			"allocated": "Level 2: factory residual pool split by rated_kw * overlap (electricity) or active time (water/gas)",
			"estimated": "Fallback: rated_kw * 0.70 load_factor * overlap * 0.25h",
		},
		"emission_factor":    efInfo,
		"hourly_multipliers": usedMults,
		"formula":            formula,
		"run_id":             runID,
		"run_hash":           runHash,
	})
}

func (s *Server) handleWaterfall(c *gin.Context) {
	ctx := c.Request.Context()
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"has_run": false})
		return
	}
	res := c.DefaultQuery("resource", "electricity")
	var batchSum, idleSum, overheadSum float64
	rows, err := s.Store.Pool.Query(ctx, `
		SELECT category, COALESCE(SUM(amount),0)
		FROM allocation_slices
		WHERE run_id = $1 AND resource = $2 AND level != 'estimated'
		GROUP BY category`, runID, res)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()
	for rows.Next() {
		var cat string
		var sum float64
		if err := rows.Scan(&cat, &sum); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		switch cat {
		case "batch":
			batchSum = sum
		case "idle":
			idleSum = sum
		case "overhead":
			overheadSum = sum
		}
	}
	var conserved bool
	var maxDiff float64
	_ = s.Store.Pool.QueryRow(ctx, `SELECT conservation_passed, conservation_max_diff FROM calculation_runs WHERE id = $1`, runID).Scan(&conserved, &maxDiff)

	c.JSON(http.StatusOK, gin.H{
		"has_run":               true,
		"resource":              res,
		"metered_total":         batchSum + idleSum + overheadSum,
		"batches_total":         batchSum,
		"idle_total":            idleSum,
		"overhead_total":        overheadSum,
		"conservation_passed":   conserved,
		"conservation_max_diff": maxDiff,
	})
}

func (s *Server) handleTrends(c *gin.Context) {
	ctx := c.Request.Context()
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusOK, []any{})
		return
	}
	rows, err := s.Store.Pool.Query(ctx, `
		SELECT date_trunc('day', pb.start_ts)::date::text AS day,
		       COALESCE(SUM(bf.energy_kwh),0),
		       COALESCE(SUM(bf.water_l),0),
		       COALESCE(SUM(bf.co2e_kg),0),
		       COALESCE(SUM(pb.quantity),0)
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		WHERE bf.run_id = $1
		GROUP BY 1
		ORDER BY 1`, runID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()
	type point struct {
		Day       string  `json:"day"`
		EnergyKWh float64 `json:"energy_kwh"`
		WaterL    float64 `json:"water_l"`
		CO2eKG    float64 `json:"co2e_kg"`
		Units     float64 `json:"units"`
	}
	var out = make([]point, 0)
	for rows.Next() {
		var p point
		if err := rows.Scan(&p.Day, &p.EnergyKWh, &p.WaterL, &p.CO2eKG, &p.Units); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		out = append(out, p)
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) handleProductsCompare(c *gin.Context) {
	ctx := c.Request.Context()
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusOK, []any{})
		return
	}
	rows, err := s.Store.Pool.Query(ctx, `
		SELECT p.code, p.name, COUNT(*),
		       COALESCE(AVG(bf.energy_per_unit),0),
		       COALESCE(AVG(bf.water_per_unit),0),
		       COALESCE(AVG(bf.co2e_per_unit),0),
		       COALESCE(SUM(bf.co2e_kg),0)
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		JOIN products p ON p.id = pb.product_id
		WHERE bf.run_id = $1
		GROUP BY p.code, p.name
		ORDER BY p.code`, runID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()
	type row struct {
		ProductCode   string  `json:"product_code"`
		ProductName   string  `json:"product_name"`
		BatchCount    int     `json:"batch_count"`
		EnergyPerUnit float64 `json:"energy_per_unit"`
		WaterPerUnit  float64 `json:"water_per_unit"`
		CO2ePerUnit   float64 `json:"co2e_per_unit"`
		TotalCO2eKG   float64 `json:"total_co2e_kg"`
	}
	var out = make([]row, 0)
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.ProductCode, &r.ProductName, &r.BatchCount, &r.EnergyPerUnit, &r.WaterPerUnit, &r.CO2ePerUnit, &r.TotalCO2eKG); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		out = append(out, r)
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) handleAnomalies(c *gin.Context) {
	ctx := c.Request.Context()
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"anomalies": []any{}, "idle_by_machine": []any{}})
		return
	}
	rows, err := s.Store.Pool.Query(ctx, `
		SELECT ar.id, ar.batch_id, pb.batch_code, p.code, ar.metric, ar.expected, ar.actual, ar.z_score, ar.severity, ar.explanation
		FROM anomaly_records ar
		JOIN production_batches pb ON pb.id = ar.batch_id
		JOIN products p ON p.id = pb.product_id
		WHERE ar.run_id = $1
		ORDER BY ABS(ar.z_score) DESC`, runID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()
	type anomDTO struct {
		ID          int                   `json:"id"`
		BatchID     int                   `json:"batch_id"`
		BatchCode   string                `json:"batch_code"`
		ProductCode string                `json:"product_code"`
		Metric      string                `json:"metric"`
		Expected    float64               `json:"expected"`
		Actual      float64               `json:"actual"`
		ZScore      float64               `json:"z_score"`
		Severity    string                `json:"severity"`
		Explanation analytics.Explanation `json:"explanation"`
	}
	var anoms = make([]anomDTO, 0)
	for rows.Next() {
		var a anomDTO
		var expBytes []byte
		if err := rows.Scan(&a.ID, &a.BatchID, &a.BatchCode, &a.ProductCode, &a.Metric, &a.Expected, &a.Actual, &a.ZScore, &a.Severity, &expBytes); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		_ = json.Unmarshal(expBytes, &a.Explanation)
		anoms = append(anoms, a)
	}

	// Machine-wise idle share
	mRows, err := s.Store.Pool.Query(ctx, `
		SELECT m.code,
		       COALESCE(SUM(amount) FILTER (WHERE category = 'idle'), 0) AS idle_kwh,
		       COALESCE(SUM(amount), 0) AS total_kwh
		FROM allocation_slices a
		JOIN machines m ON m.id = a.machine_id
		WHERE a.run_id = $1 AND a.resource = 'electricity'
		GROUP BY m.code
		ORDER BY m.code`, runID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer mRows.Close()
	type machIdle struct {
		Machine   string  `json:"machine"`
		IdleKWh   float64 `json:"idle_kwh"`
		TotalKWh  float64 `json:"total_kwh"`
		IdleShare float64 `json:"idle_share"`
	}
	var idleList = make([]machIdle, 0)
	for mRows.Next() {
		var mi machIdle
		if err := mRows.Scan(&mi.Machine, &mi.IdleKWh, &mi.TotalKWh); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if mi.TotalKWh > 0 {
			mi.IdleShare = mi.IdleKWh / mi.TotalKWh
		}
		idleList = append(idleList, mi)
	}

	var paramsBytes []byte
	_ = s.Store.Pool.QueryRow(ctx, `SELECT params FROM calculation_runs WHERE id = $1`, runID).Scan(&paramsBytes)
	var params map[string]any
	_ = json.Unmarshal(paramsBytes, &params)

	c.JSON(http.StatusOK, gin.H{
		"anomalies":       anoms,
		"idle_by_machine": idleList,
		"scatter":         params["scatter"],
	})
}

func (s *Server) handleRecommendations(c *gin.Context) {
	ctx := c.Request.Context()
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusOK, []any{})
		return
	}
	rows, err := s.Store.Pool.Query(ctx, `
		SELECT r.id, r.batch_id, pb.batch_code, p.code, pb.window_start, pb.window_end,
		       r.current_start, pb.end_ts, r.suggested_start, r.energy_kwh, r.saving_co2e_kg, r.saving_low, r.saving_high, r.note
		FROM recommendations r
		JOIN production_batches pb ON pb.id = r.batch_id
		JOIN products p ON p.id = pb.product_id
		WHERE r.run_id = $1
		ORDER BY r.saving_co2e_kg DESC`, runID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()
	type recDTO struct {
		ID             int        `json:"id"`
		BatchID        int        `json:"batch_id"`
		BatchCode      string     `json:"batch_code"`
		ProductCode    string     `json:"product_code"`
		WindowStart    *time.Time `json:"window_start"`
		WindowEnd      *time.Time `json:"window_end"`
		CurrentStart   time.Time  `json:"current_start"`
		CurrentEnd     time.Time  `json:"current_end"`
		SuggestedStart time.Time  `json:"suggested_start"`
		EnergyKWh      float64    `json:"energy_kwh"`
		SavingCO2eKG   float64    `json:"saving_co2e_kg"`
		SavingLow      float64    `json:"saving_low"`
		SavingHigh     float64    `json:"saving_high"`
		Note           string     `json:"note"`
	}
	var out = make([]recDTO, 0)
	for rows.Next() {
		var r recDTO
		if err := rows.Scan(&r.ID, &r.BatchID, &r.BatchCode, &r.ProductCode, &r.WindowStart, &r.WindowEnd,
			&r.CurrentStart, &r.CurrentEnd, &r.SuggestedStart, &r.EnergyKWh, &r.SavingCO2eKG, &r.SavingLow, &r.SavingHigh, &r.Note); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		out = append(out, r)
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) handleWhatIf(c *gin.Context) {
	var req struct {
		BatchID int    `json:"batch_id"`
		Start   string `json:"start"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	proposedStart, err := time.Parse(time.RFC3339, req.Start)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid start RFC3339 timestamp"})
		return
	}

	ctx := c.Request.Context()
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "no calculation run"})
		return
	}

	var curStart, curEnd time.Time
	var energyKWh float64
	var flexible bool
	var windowStart, windowEnd *time.Time
	err = s.Store.Pool.QueryRow(ctx, `
		SELECT pb.start_ts, pb.end_ts, bf.energy_kwh, pb.flexible, pb.window_start, pb.window_end
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		WHERE bf.run_id = $1 AND pb.id = $2`, runID, req.BatchID).Scan(&curStart, &curEnd, &energyKWh, &flexible, &windowStart, &windowEnd)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "batch not found"})
		return
	}

	mults, _ := s.Store.LoadHourlyMultipliers(ctx)
	factors, _ := s.Store.LoadEmissionFactors(ctx)
	efGrid := 0.70
	for _, f := range factors {
		if f.Resource == "electricity" {
			efGrid = f.Value
			break
		}
	}

	dur := curEnd.Sub(curStart)
	if dur <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "batch has non-positive duration"})
		return
	}
	avgPower := energyKWh / dur.Hours()
	curCO2 := scheduler.ComputeCO2eForStart(avgPower, dur, curStart, efGrid, mults, 1.0)
	propCO2 := scheduler.ComputeCO2eForStart(avgPower, dur, proposedStart.UTC(), efGrid, mults, 1.0)
	saving := curCO2 - propCO2
	pct := 0.0
	if curCO2 > 0 {
		pct = (saving / curCO2) * 100.0
	}

	proposedUTC := proposedStart.UTC()
	outsideWindow := false
	if flexible && windowStart != nil && windowEnd != nil {
		if proposedUTC.Before(*windowStart) || proposedUTC.Add(dur).After(*windowEnd) {
			outsideWindow = true
		}
	}

	// Check conflict
	var primaryMach int
	_ = s.Store.Pool.QueryRow(ctx, `SELECT machine_id FROM batch_machine_usage WHERE batch_id = $1 LIMIT 1`, req.BatchID).Scan(&primaryMach)
	_, usages, _ := s.Store.LoadBatchesAndUsages(ctx, 1, proposedUTC.Add(-24*time.Hour), proposedUTC.Add(dur+24*time.Hour))
	var bookings []scheduler.Booking
	for _, u := range usages {
		bookings = append(bookings, scheduler.Booking{BatchID: u.BatchID, MachineID: u.MachineID, Start: u.Start, End: u.End})
	}
	conflict := scheduler.HasConflict(req.BatchID, primaryMach, proposedUTC, proposedUTC.Add(dur), bookings)

	c.JSON(http.StatusOK, scheduler.WhatIfResult{
		BatchID:       req.BatchID,
		CurrentStart:  curStart.UTC().Format(time.RFC3339),
		ProposedStart: proposedUTC.Format(time.RFC3339),
		CurrentCO2e:   math.Round(curCO2*10000) / 10000,
		ProposedCO2e:  math.Round(propCO2*10000) / 10000,
		SavingCO2e:    math.Round(saving*10000) / 10000,
		SavingPct:     math.Round(pct*10) / 10,
		Conflict:      conflict,
		OutsideWindow: outsideWindow,
	})
}

func (s *Server) handleProducts(c *gin.Context) {
	rows, err := s.Store.Pool.Query(c.Request.Context(), `SELECT id, code, COALESCE(name, ''), COALESCE(unit, 'unit') FROM products ORDER BY code`)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()
	type productDTO struct {
		ID   int    `json:"id"`
		Code string `json:"code"`
		Name string `json:"name"`
		Unit string `json:"unit"`
	}
	out := make([]productDTO, 0)
	for rows.Next() {
		var p productDTO
		if err := rows.Scan(&p.ID, &p.Code, &p.Name, &p.Unit); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		out = append(out, p)
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) handleFactors(c *gin.Context) {
	ctx := c.Request.Context()
	factors, err := s.Store.LoadEmissionFactors(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	mults, err := s.Store.LoadHourlyMultipliers(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"emission_factors":       factors,
		"grid_intensity_profile": mults,
		"profile_note":           "Illustrative 24-hour grid intensity profile (averages ~1.0). Replace with official regional telemetry for production.",
	})
}

func (s *Server) handleBatchReportCSV(c *gin.Context) {
	ctx := c.Request.Context()
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid batch id"})
		return
	}
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "no calculation run"})
		return
	}
	var row report.BatchReportRow
	var startTS, endTS time.Time
	err = s.Store.Pool.QueryRow(ctx, `
		SELECT pb.batch_code, p.code, pb.quantity, pb.start_ts, pb.end_ts,
		       bf.energy_kwh, bf.water_l, bf.gas_m3, bf.co2e_kg,
		       bf.energy_per_unit, bf.water_per_unit, bf.co2e_per_unit, bf.measured_share,
		       bf.run_id, cr.hash
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		JOIN products p ON p.id = pb.product_id
		JOIN calculation_runs cr ON cr.id = bf.run_id
		WHERE bf.run_id = $1 AND pb.id = $2`, runID, id).Scan(
		&row.BatchCode, &row.ProductCode, &row.Quantity, &startTS, &endTS,
		&row.EnergyKWh, &row.WaterL, &row.GasM3, &row.CO2eKG,
		&row.EnergyPerUnit, &row.WaterPerUnit, &row.CO2ePerUnit, &row.MeasuredShare,
		&row.RunID, &row.RunHash,
	)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "batch not found"})
		return
	}
	row.StartTS = startTS.UTC().Format(time.RFC3339)
	row.EndTS = endTS.UTC().Format(time.RFC3339)

	c.Header("Content-Type", "text/csv")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=ecoledger_batch_%s.csv", row.BatchCode))
	_ = report.WriteBatchesCSV(c.Writer, []report.BatchReportRow{row})
}

func (s *Server) handleSummaryReportCSV(c *gin.Context) {
	ctx := c.Request.Context()
	runID, err := s.latestRunID(ctx)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "no calculation run"})
		return
	}
	rows, err := s.Store.Pool.Query(ctx, `
		SELECT pb.batch_code, p.code, pb.quantity, pb.start_ts, pb.end_ts,
		       bf.energy_kwh, bf.water_l, bf.gas_m3, bf.co2e_kg,
		       bf.energy_per_unit, bf.water_per_unit, bf.co2e_per_unit, bf.measured_share,
		       bf.run_id, cr.hash
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		JOIN products p ON p.id = pb.product_id
		JOIN calculation_runs cr ON cr.id = bf.run_id
		WHERE bf.run_id = $1
		ORDER BY pb.start_ts`, runID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()

	var out = make([]report.BatchReportRow, 0)
	for rows.Next() {
		var r report.BatchReportRow
		var startTS, endTS time.Time
		if err := rows.Scan(
			&r.BatchCode, &r.ProductCode, &r.Quantity, &startTS, &endTS,
			&r.EnergyKWh, &r.WaterL, &r.GasM3, &r.CO2eKG,
			&r.EnergyPerUnit, &r.WaterPerUnit, &r.CO2ePerUnit, &r.MeasuredShare,
			&r.RunID, &r.RunHash,
		); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		r.StartTS = startTS.UTC().Format(time.RFC3339)
		r.EndTS = endTS.UTC().Format(time.RFC3339)
		out = append(out, r)
	}

	c.Header("Content-Type", "text/csv")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=ecoledger_summary_run_%d.csv", runID))
	_ = report.WriteBatchesCSV(c.Writer, out)
}
