package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// Test-only Store query and inspection helpers used by store tests to verify
// persisted rows without carrying unused read paths in the production binary.

func (s *Store) ConfigPath() string {
	if s == nil || s.config == nil {
		return ""
	}
	return s.config.path
}

func (s *Store) MetricsPath() string {
	if s == nil || s.metrics == nil {
		return ""
	}
	return s.metrics.path
}

func (s *Store) SetDeviceRole(ctx context.Context, mac, role string) error {
	if s == nil || s.config == nil {
		return nil
	}
	mac = normMAC(mac)
	if mac == "" {
		return nil
	}
	now := time.Now().Unix()
	return s.config.withTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO devices(mac, kind, role, updated_at) VALUES(?, 'lan', ?, ?)
			ON CONFLICT(mac) DO UPDATE SET role = excluded.role, updated_at = excluded.updated_at
		`, mac, strings.TrimSpace(role), now)
		return err
	})
}

func (s *Store) LoadDevicePolicies(ctx context.Context) ([]string, error) {
	if s == nil || s.config == nil || s.config.readDB == nil {
		return nil, nil
	}
	rows, err := s.config.readDB.QueryContext(ctx, `SELECT payload_json FROM device_policies LIMIT 512`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) LoadZoneRules(ctx context.Context) ([]string, error) {
	if s == nil || s.config == nil || s.config.readDB == nil {
		return nil, nil
	}
	rows, err := s.config.readDB.QueryContext(ctx, `SELECT payload_json FROM zone_firewall_rules ORDER BY sort_order ASC, id ASC LIMIT 512`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DeleteSpeedtest(ctx context.Context, id string) (bool, error) {
	if s == nil || s.config == nil {
		return false, nil
	}
	var deleted bool
	err := s.config.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM speedtests WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			deleted = true
		}
		return nil
	})
	return deleted, err
}

func (s *Store) ListSpeedtests(ctx context.Context, limit int) ([]string, error) {
	if s == nil || s.config == nil || s.config.readDB == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := s.config.readDB.QueryContext(ctx, `
		SELECT payload_json FROM speedtests ORDER BY ts_ms DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) RecordCollectionGap(ctx context.Context, granularity int, ts int64, reason string) error {
	if s == nil || s.metrics == nil || ts <= 0 {
		return nil
	}
	return s.metrics.withTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO collection_gaps(granularity, ts, reason) VALUES(?, ?, ?)
			ON CONFLICT(granularity, ts) DO UPDATE SET reason = excluded.reason
		`, granularity, ts, reason)
		return err
	})
}

func (s *Store) CountCollectionGaps(ctx context.Context, granularity int, sinceTs int64) (int, error) {
	if s == nil || s.metrics == nil || s.metrics.readDB == nil {
		return 0, nil
	}
	var n int
	err := s.metrics.readDB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM collection_gaps WHERE granularity = ? AND ts >= ?
	`, granularity, sinceTs).Scan(&n)
	return n, err
}

func (s *Store) LoadWANHealth(ctx context.Context, granularity int, sinceTs int64, limit int) ([]HealthRow, error) {
	if s == nil || s.metrics == nil || s.metrics.readDB == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 3000 {
		limit = 2160
	}
	rows, err := s.metrics.readDB.QueryContext(ctx, `
		SELECT granularity, ts, online_samples, total_samples, lat_sum, lat_count, payload_json
		FROM wan_health_series
		WHERE granularity = ? AND ts >= ?
		ORDER BY ts ASC
		LIMIT ?
	`, granularity, sinceTs, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HealthRow
	for rows.Next() {
		var r HealthRow
		if err := rows.Scan(&r.Granularity, &r.Ts, &r.OnlineSamples, &r.TotalSamples, &r.LatSum, &r.LatCount, &r.PayloadJSON); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) LoadPortMetrics(ctx context.Context, sinceTs int64, limit int) ([]PortMetricRow, error) {
	if s == nil || s.metrics == nil || s.metrics.readDB == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 4000 {
		limit = 2000
	}
	rows, err := s.metrics.readDB.QueryContext(ctx, `
		SELECT port_id, ts, rx_bytes, tx_bytes, peak_rx_mbps, peak_tx_mbps, crc_errors, crc_delta
		FROM port_metrics WHERE ts >= ? ORDER BY port_id ASC, ts ASC LIMIT ?
	`, sinceTs, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PortMetricRow
	for rows.Next() {
		var (
			r                  PortMetricRow
			rxb, txb, crc, crd int64
		)
		if err := rows.Scan(&r.PortID, &r.Ts, &rxb, &txb, &r.PeakRxMbps, &r.PeakTxMbps, &crc, &crd); err != nil {
			return nil, err
		}
		r.RxBytes, r.TxBytes, r.CRCErrors, r.CRCDelta = uint64(rxb), uint64(txb), uint64(crc), uint64(crd)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) LoadRadioMetrics(ctx context.Context, sinceTs int64, limit int) ([]RadioMetricRow, error) {
	if s == nil || s.metrics == nil || s.metrics.readDB == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	rows, err := s.metrics.readDB.QueryContext(ctx, `
		SELECT ts, payload_json FROM radio_metrics WHERE ts >= ? ORDER BY ts ASC LIMIT ?
	`, sinceTs, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RadioMetricRow
	for rows.Next() {
		var r RadioMetricRow
		if err := rows.Scan(&r.Ts, &r.PayloadJSON); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) LoadDockerMetrics(ctx context.Context, sinceTsMs int64, limit int) ([]DockerMetricRow, error) {
	if s == nil || s.metrics == nil || s.metrics.readDB == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 10000 {
		limit = 5000
	}
	rows, err := s.metrics.readDB.QueryContext(ctx, `
		SELECT container_name, ts_ms, cpu_pct, mem_mb, rx_bytes, tx_bytes
		FROM docker_metrics WHERE ts_ms >= ? ORDER BY container_name ASC, ts_ms ASC LIMIT ?
	`, sinceTsMs, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DockerMetricRow
	for rows.Next() {
		var (
			r      DockerMetricRow
			rx, tx sql.NullInt64
		)
		if err := rows.Scan(&r.ContainerName, &r.TsMs, &r.CPUPct, &r.MemMB, &rx, &tx); err != nil {
			return nil, err
		}
		if rx.Valid {
			v := rx.Int64
			r.RxBytes = &v
		}
		if tx.Valid {
			v := tx.Int64
			r.TxBytes = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
