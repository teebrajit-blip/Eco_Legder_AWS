package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"ecoledger/backend/internal/allocation"
	"ecoledger/backend/internal/analytics"
	"ecoledger/backend/internal/auth"
	"ecoledger/backend/internal/footprint"
	"ecoledger/backend/internal/scheduler"
	"ecoledger/backend/internal/validate"
	"ecoledger/backend/migrations"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrUserNotFound    = errors.New("user not found")
	ErrEmailExists     = errors.New("email already registered")
	ErrSessionNotFound = errors.New("session not found or expired")
)

type User struct {
	ID           int    `json:"id"`
	Email        string `json:"email"`
	PasswordHash string `json:"-"`
}

type Store struct {
	Pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store {
	return &Store{Pool: pool}
}

func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.Pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			filename TEXT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	entries, err := migrations.FS.ReadDir(".")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && len(e.Name()) > 4 && e.Name()[len(e.Name())-4:] == ".sql" {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	for _, f := range files {
		var applied bool
		if err := s.Pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE filename = $1)`, f).Scan(&applied); err != nil {
			return fmt.Errorf("check migration %s: %w", f, err)
		}
		if applied {
			continue
		}
		sqlBytes, err := migrations.FS.ReadFile(f)
		if err != nil {
			return fmt.Errorf("read %s: %w", f, err)
		}
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", f, err)
		}
		if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("exec %s: %w", f, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (filename) VALUES ($1)`, f); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("record migration %s: %w", f, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit migration %s: %w", f, err)
		}
	}
	return nil
}

// EnsureSeedUser inserts the default account with a bcrypt hash if missing, and upgrades
// any legacy plaintext password rows in users to bcrypt hashes.
func (s *Store) EnsureSeedUser(ctx context.Context, email, password string) error {
	normEmail, err := auth.NormalizeEmail(email)
	if err != nil {
		return err
	}

	// Upgrade any legacy plaintext password_hash values already in the DB.
	rows, err := s.Pool.Query(ctx, `SELECT id, password_hash FROM users`)
	if err != nil {
		return err
	}
	type legacyRow struct {
		id  int
		raw string
	}
	var toUpgrade []legacyRow
	for rows.Next() {
		var r legacyRow
		if err := rows.Scan(&r.id, &r.raw); err != nil {
			rows.Close()
			return err
		}
		if !auth.IsBcryptHash(r.raw) {
			toUpgrade = append(toUpgrade, r)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range toUpgrade {
		// Legacy demo seed may be shorter than normal; hash directly if valid length or fallback to configured password.
		candidate := r.raw
		if len(candidate) < auth.MinPasswordLength {
			candidate = password
		}
		hashed, err := auth.HashPassword(candidate)
		if err != nil {
			return err
		}
		if _, err := s.Pool.Exec(ctx, `UPDATE users SET password_hash = $1 WHERE id = $2`, hashed, r.id); err != nil {
			return err
		}
	}

	// Insert default account if not present.
	var exists int
	err = s.Pool.QueryRow(ctx, `SELECT id FROM users WHERE LOWER(email) = $1`, normEmail).Scan(&exists)
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	hashed, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `
		INSERT INTO users (email, password_hash) VALUES ($1, $2)
		ON CONFLICT (email) DO NOTHING`, normEmail, hashed)
	return err
}

func (s *Store) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	var u User
	err := s.Pool.QueryRow(ctx, `SELECT id, email, password_hash FROM users WHERE LOWER(email) = LOWER($1)`, email).
		Scan(&u.ID, &u.Email, &u.PasswordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *Store) CreateUser(ctx context.Context, email, passwordHash string) (*User, error) {
	var u User
	err := s.Pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash)
		VALUES ($1, $2)
		RETURNING id, email, password_hash`, email, passwordHash).
		Scan(&u.ID, &u.Email, &u.PasswordHash)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrEmailExists
		}
		return nil, err
	}
	return &u, nil
}

func (s *Store) CreateSession(ctx context.Context, userID int, tokenHash string, expiresAt time.Time) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO sessions (token_hash, user_id, expires_at)
		VALUES ($1, $2, $3)`, tokenHash, userID, expiresAt)
	return err
}

func (s *Store) GetSessionUser(ctx context.Context, tokenHash string) (*User, time.Time, error) {
	var u User
	var expiresAt time.Time
	err := s.Pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.password_hash, s.expires_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.expires_at > now()`, tokenHash).
		Scan(&u.ID, &u.Email, &u.PasswordHash, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, time.Time{}, ErrSessionNotFound
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	return &u, expiresAt, nil
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}

func (s *Store) DeleteExpiredSessions(ctx context.Context) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= now()`)
	return err
}

func (s *Store) LoadMachines(ctx context.Context, factoryID int) (map[string]validate.MachineInfo, map[int]allocation.Machine, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT id, code, rated_kw, has_energy_meter, has_water_meter
		FROM machines WHERE factory_id = $1`, factoryID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	byCode := map[string]validate.MachineInfo{}
	byID := map[int]allocation.Machine{}
	for rows.Next() {
		var id int
		var code string
		var rated float64
		var hasE, hasW bool
		if err := rows.Scan(&id, &code, &rated, &hasE, &hasW); err != nil {
			return nil, nil, err
		}
		byCode[code] = validate.MachineInfo{ID: id, Code: code, RatedKW: rated}
		byID[id] = allocation.Machine{ID: id, Code: code, RatedKW: rated, HasEnergyMeter: hasE, HasWaterMeter: hasW}
	}
	return byCode, byID, rows.Err()
}

func (s *Store) LoadProducts(ctx context.Context) (map[string]int, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, code FROM products`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id int
		var code string
		if err := rows.Scan(&id, &code); err != nil {
			return nil, err
		}
		out[code] = id
	}
	return out, rows.Err()
}

func (s *Store) UpsertReadings(ctx context.Context, readings []validate.CleanReading) (int, error) {
	return s.UpsertReadingsWithFlags(ctx, readings, nil)
}

// UpsertReadingsWithFlags upserts readings and inserts their quality flags in one transaction.
func (s *Store) UpsertReadingsWithFlags(ctx context.Context, readings []validate.CleanReading, flags []validate.QualityFlag) (int, error) {
	if len(readings) == 0 && len(flags) == 0 {
		return 0, nil
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	batch := &pgx.Batch{}
	for _, r := range readings {
		batch.Queue(`
			INSERT INTO meter_readings (factory_id, machine_id, resource, ts, value, unit, quality)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (factory_id, machine_id, resource, ts)
			DO UPDATE SET value = EXCLUDED.value, unit = EXCLUDED.unit, quality = EXCLUDED.quality`,
			r.FactoryID, r.MachineID, r.Resource, r.TS, r.Value, r.Unit, r.Quality)
	}
	for _, f := range flags {
		batch.Queue(`
			INSERT INTO data_quality_flags (factory_id, machine_id, ts, kind, detail)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT DO NOTHING`,
			f.FactoryID, f.MachineID, f.TS, f.Kind, f.Detail)
	}
	br := tx.SendBatch(ctx, batch)
	for i := 0; i < len(readings)+len(flags); i++ {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return 0, err
		}
	}
	if err := br.Close(); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(readings), nil
}

func (s *Store) UpsertBatches(ctx context.Context, factoryID int, usages []validate.CleanBatchUsage) (int, error) {
	return s.UpsertBatchesWithFlags(ctx, factoryID, usages, nil)
}

// UpsertBatchesWithFlags upserts batches/usages and inserts their quality flags in one transaction.
// Existing machine-usage rows for each re-uploaded batch are replaced so stale usages do not linger.
func (s *Store) UpsertBatchesWithFlags(ctx context.Context, factoryID int, usages []validate.CleanBatchUsage, flags []validate.QualityFlag) (int, error) {
	if len(usages) == 0 && len(flags) == 0 {
		return 0, nil
	}
	// Group by batch_code to compute batch start/end and take quantity from first row
	type bAgg struct {
		first validate.CleanBatchUsage
		start time.Time
		end   time.Time
		rows  []validate.CleanBatchUsage
	}
	grouped := map[string]*bAgg{}
	var order []string
	for _, u := range usages {
		g, ok := grouped[u.BatchCode]
		if !ok {
			g = &bAgg{first: u, start: u.Start, end: u.End}
			grouped[u.BatchCode] = g
			order = append(order, u.BatchCode)
		}
		if u.Start.Before(g.start) {
			g.start = u.Start
		}
		if u.End.After(g.end) {
			g.end = u.End
		}
		g.rows = append(g.rows, u)
	}

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	for _, code := range order {
		g := grouped[code]
		var batchID int
		err := tx.QueryRow(ctx, `
			INSERT INTO production_batches (factory_id, batch_code, product_id, quantity, start_ts, end_ts, flexible, window_start, window_end)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (batch_code) DO UPDATE SET
				product_id = EXCLUDED.product_id,
				quantity = EXCLUDED.quantity,
				start_ts = EXCLUDED.start_ts,
				end_ts = EXCLUDED.end_ts,
				flexible = EXCLUDED.flexible,
				window_start = EXCLUDED.window_start,
				window_end = EXCLUDED.window_end
			RETURNING id`,
			factoryID, code, g.first.ProductID, g.first.Quantity, g.start, g.end,
			g.first.Flexible, g.first.WindowStart, g.first.WindowEnd,
		).Scan(&batchID)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM batch_machine_usage WHERE batch_id = $1`, batchID); err != nil {
			return 0, err
		}
		for _, r := range g.rows {
			if _, err := tx.Exec(ctx, `
				INSERT INTO batch_machine_usage (batch_id, machine_id, start_ts, end_ts, weight)
				VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (batch_id, machine_id, start_ts) DO UPDATE SET
					end_ts = EXCLUDED.end_ts,
					weight = EXCLUDED.weight`,
				batchID, r.MachineID, r.Start, r.End, r.Weight,
			); err != nil {
				return 0, err
			}
		}
	}
	for _, f := range flags {
		if _, err := tx.Exec(ctx, `
			INSERT INTO data_quality_flags (factory_id, machine_id, ts, kind, detail)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT DO NOTHING`,
			f.FactoryID, f.MachineID, f.TS, f.Kind, f.Detail); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(order), nil
}

func (s *Store) InsertQualityFlags(ctx context.Context, flags []validate.QualityFlag) error {
	if len(flags) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, f := range flags {
		batch.Queue(`
			INSERT INTO data_quality_flags (factory_id, machine_id, ts, kind, detail)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT DO NOTHING`,
			f.FactoryID, f.MachineID, f.TS, f.Kind, f.Detail)
	}
	br := s.Pool.SendBatch(ctx, batch)
	defer br.Close()
	for range flags {
		if _, err := br.Exec(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) LoadEmissionFactors(ctx context.Context) ([]footprint.EmissionFactor, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT id, resource, scope, region, value, unit, source, version, valid_from, valid_to
		FROM emission_factors ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []footprint.EmissionFactor
	for rows.Next() {
		var ef footprint.EmissionFactor
		if err := rows.Scan(&ef.ID, &ef.Resource, &ef.Scope, &ef.Region, &ef.Value, &ef.Unit, &ef.Source, &ef.Version, &ef.ValidFrom, &ef.ValidTo); err != nil {
			return nil, err
		}
		out = append(out, ef)
	}
	return out, rows.Err()
}

func (s *Store) LoadHourlyMultipliers(ctx context.Context) (map[int]float64, error) {
	rows, err := s.Pool.Query(ctx, `SELECT hour_of_day, multiplier FROM grid_intensity_profile`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]float64{}
	for rows.Next() {
		var h int
		var m float64
		if err := rows.Scan(&h, &m); err != nil {
			return nil, err
		}
		out[h] = m
	}
	return out, rows.Err()
}

func (s *Store) LoadDataRange(ctx context.Context) (time.Time, time.Time, error) {
	var minT, maxT *time.Time
	err := s.Pool.QueryRow(ctx, `SELECT MIN(start_ts), MAX(end_ts) FROM production_batches`).Scan(&minT, &maxT)
	if err != nil || minT == nil || maxT == nil {
		now := time.Now().UTC().Truncate(24 * time.Hour)
		return now.Add(-15 * 24 * time.Hour), now, err
	}
	return minT.UTC().Truncate(15 * time.Minute), maxT.UTC().Add(15 * time.Minute).Truncate(15 * time.Minute), nil
}

func (s *Store) LoadReadingsMap(ctx context.Context, factoryID int, from, to time.Time) (map[allocation.ReadingKey]float64, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT COALESCE(machine_id, 0), resource, ts, value
		FROM meter_readings
		WHERE factory_id = $1 AND ts > $2 AND ts <= $3`, factoryID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[allocation.ReadingKey]float64{}
	for rows.Next() {
		var mID int
		var res string
		var ts time.Time
		var val float64
		if err := rows.Scan(&mID, &res, &ts, &val); err != nil {
			return nil, err
		}
		out[allocation.ReadingKey{MachineID: mID, Resource: res, TS: ts.UTC()}] = val
	}
	return out, rows.Err()
}

type BatchDBRow struct {
	ID          int
	BatchCode   string
	ProductID   int
	ProductCode string
	Quantity    float64
	StartTS     time.Time
	EndTS       time.Time
	Flexible    bool
	WindowStart *time.Time
	WindowEnd   *time.Time
	PrimaryMach int
}

func (s *Store) LoadBatchesAndUsages(ctx context.Context, factoryID int, from, to time.Time) ([]BatchDBRow, []allocation.Usage, error) {
	bRows, err := s.Pool.Query(ctx, `
		SELECT pb.id, pb.batch_code, pb.product_id, p.code, pb.quantity, pb.start_ts, pb.end_ts, pb.flexible, pb.window_start, pb.window_end
		FROM production_batches pb
		JOIN products p ON p.id = pb.product_id
		WHERE pb.factory_id = $1 AND pb.end_ts > $2 AND pb.start_ts < $3
		ORDER BY pb.start_ts, pb.id`, factoryID, from, to)
	if err != nil {
		return nil, nil, err
	}
	defer bRows.Close()

	var batches []BatchDBRow
	batchIdx := map[int]int{}
	for bRows.Next() {
		var b BatchDBRow
		if err := bRows.Scan(&b.ID, &b.BatchCode, &b.ProductID, &b.ProductCode, &b.Quantity, &b.StartTS, &b.EndTS, &b.Flexible, &b.WindowStart, &b.WindowEnd); err != nil {
			return nil, nil, err
		}
		batchIdx[b.ID] = len(batches)
		batches = append(batches, b)
	}
	if err := bRows.Err(); err != nil {
		return nil, nil, err
	}

	uRows, err := s.Pool.Query(ctx, `
		SELECT bmu.batch_id, bmu.machine_id, bmu.start_ts, bmu.end_ts, bmu.weight
		FROM batch_machine_usage bmu
		JOIN production_batches pb ON pb.id = bmu.batch_id
		WHERE pb.factory_id = $1 AND bmu.end_ts > $2 AND bmu.start_ts < $3`, factoryID, from, to)
	if err != nil {
		return nil, nil, err
	}
	defer uRows.Close()

	var usages []allocation.Usage
	for uRows.Next() {
		var u allocation.Usage
		if err := uRows.Scan(&u.BatchID, &u.MachineID, &u.Start, &u.End, &u.Weight); err != nil {
			return nil, nil, err
		}
		usages = append(usages, u)
		if idx, ok := batchIdx[u.BatchID]; ok && batches[idx].PrimaryMach == 0 {
			batches[idx].PrimaryMach = u.MachineID
		}
	}
	return batches, usages, uRows.Err()
}

func (s *Store) GetLatestRunHash(ctx context.Context) (string, error) {
	var h *string
	err := s.Pool.QueryRow(ctx, `SELECT hash FROM calculation_runs WHERE status = 'completed' ORDER BY id DESC LIMIT 1`).Scan(&h)
	if err == pgx.ErrNoRows || h == nil {
		return "GENESIS", nil
	}
	return *h, err
}

func (s *Store) SaveRunResults(
	ctx context.Context,
	methodVersion string,
	params map[string]any,
	rangeStart, rangeEnd time.Time,
	prevHash, hash string,
	conservation allocation.ConservationResult,
	slices []allocation.Slice,
	footprints []footprint.BatchFootprint,
	anomalies []analytics.Anomaly,
	recs []scheduler.Recommendation,
) (int, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	paramsJSON, _ := json.Marshal(params)
	status := "completed"
	if !conservation.Passed {
		status = "failed"
	}

	var runID int
	err = tx.QueryRow(ctx, `
		INSERT INTO calculation_runs (method_version, params, range_start, range_end, prev_hash, hash, status, conservation_passed, conservation_max_diff)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id`,
		methodVersion, paramsJSON, rangeStart, rangeEnd, prevHash, hash, status, conservation.Passed, conservation.MaxDiff,
	).Scan(&runID)
	if err != nil {
		return 0, err
	}

	if !conservation.Passed {
		// Section 8: If conservation fails, mark run failed and publish nothing
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return runID, nil
	}

	// CopyFrom for allocation_slices (fast bulk insert)
	_, err = tx.CopyFrom(ctx,
		pgx.Identifier{"allocation_slices"},
		[]string{"run_id", "batch_id", "machine_id", "resource", "slice_start", "slice_end", "amount", "category", "level"},
		pgx.CopyFromSlice(len(slices), func(i int) ([]any, error) {
			sl := slices[i]
			return []any{runID, sl.BatchID, sl.MachineID, sl.Resource, sl.SliceStart, sl.SliceEnd, sl.Amount, sl.Category, sl.Level}, nil
		}),
	)
	if err != nil {
		return 0, err
	}

	for _, f := range footprints {
		if _, err := tx.Exec(ctx, `
			INSERT INTO batch_footprints (run_id, batch_id, energy_kwh, water_l, gas_m3, co2e_kg, energy_per_unit, water_per_unit, co2e_per_unit, measured_share, emission_factor_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			runID, f.BatchID, f.EnergyKWh, f.WaterL, f.GasM3, f.CO2eKG, f.EnergyPerUnit, f.WaterPerUnit, f.CO2ePerUnit, f.MeasuredShare, f.EmissionFactorID,
		); err != nil {
			return 0, err
		}
	}

	for _, a := range anomalies {
		expJSON, _ := json.Marshal(a.Explanation)
		if _, err := tx.Exec(ctx, `
			INSERT INTO anomaly_records (run_id, batch_id, metric, expected, actual, z_score, severity, explanation)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			runID, a.BatchID, a.Metric, a.Expected, a.Actual, a.ZScore, a.Severity, expJSON,
		); err != nil {
			return 0, err
		}
	}

	for _, r := range recs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO recommendations (run_id, batch_id, current_start, suggested_start, energy_kwh, saving_co2e_kg, saving_low, saving_high, note)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			runID, r.BatchID, r.CurrentStart, r.SuggestedStart, r.EnergyKWh, r.SavingCO2eKG, r.SavingLow, r.SavingHigh, r.Note,
		); err != nil {
			return 0, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return runID, nil
}
