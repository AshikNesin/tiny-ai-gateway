package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// RequestRow is one row of the request log.
type RequestRow struct {
	ID               string  `json:"id"`
	TS               string  `json:"ts"`
	KeyID            string  `json:"key_id"`
	Mode             string  `json:"mode"`
	Route            string  `json:"route"`
	Provider         string  `json:"provider"`
	UpstreamModel    string  `json:"upstream_model"`
	Path             string  `json:"path"`
	Stream           bool    `json:"stream"`
	Status           int     `json:"status"`
	Attempts         int     `json:"attempts"`
	TTFTms           *int64  `json:"ttft_ms"`
	TotalMs          int64   `json:"total_ms"`
	InputTokens      int     `json:"input_tokens"`
	OutputTokens     int     `json:"output_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	ReasoningTokens  int     `json:"reasoning_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	PriceSource      string  `json:"price_source"` // config | provider | models.dev | none
	UsageEstimated   bool    `json:"usage_estimated"`
	ErrorType        string  `json:"error_type"`
	ErrorMessage     string  `json:"error_message"`
	ClientCancelled  bool    `json:"client_cancelled"`
	StreamTruncated  bool    `json:"stream_truncated"`
	App              string  `json:"app"`    // X-App-Name, cleaned; "" when not sent
	Client           string  `json:"client"` // tailnet machine of a keyless request
	// HasBody is set when reading: a request_bodies row exists for it.
	HasBody bool `json:"has_body,omitempty"`
}

// BodyRow is one row of request_bodies: what a client sent and what the
// gateway sent back, for keys that opted in (ADR-0028). The request is
// whole, the response cut at a size limit if it passed it (ADR-0032); the
// Truncated flags say so. In the database both are gzip-compressed
// (ADR-0034); here they are always plain text.
type BodyRow struct {
	RequestID         string `json:"request_id"`
	TS                string `json:"ts"`
	KeyID             string `json:"key_id"`
	Request           string `json:"request"`
	Response          string `json:"response"`
	RequestTruncated  bool   `json:"request_truncated"`
	ResponseTruncated bool   `json:"response_truncated"`
}

const requestCols = `id, ts, key_id, mode, route, provider, upstream_model, path, stream, status, attempts,
	ttft_ms, total_ms, input_tokens, output_tokens, cached_tokens, cache_write_tokens, reasoning_tokens,
	cost_usd, usage_estimated, error_type, error_message, client_cancelled, stream_truncated, price_source, app, client`

// SpendRow is one key's total for one month.
type SpendRow struct {
	KeyID        string  `json:"key_id"`
	Month        string  `json:"month"`
	CostUSD      float64 `json:"cost_usd"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	Requests     int64   `json:"requests"`
}

// WriteBatch inserts request rows and bodies and replaces spend totals in
// one transaction. One transaction per batch is what makes SQLite fast
// here: the cost of a write is mostly the commit.
func (d *DB) WriteBatch(reqs []RequestRow, bodies []BodyRow, spend []SpendRow) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(reqs) > 0 {
		stmt, err := tx.Prepare(`INSERT OR IGNORE INTO requests (` + requestCols + `)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		for _, r := range reqs {
			if _, err := stmt.Exec(r.ID, r.TS, r.KeyID, r.Mode, r.Route, r.Provider, r.UpstreamModel, r.Path,
				r.Stream, r.Status, r.Attempts, r.TTFTms, r.TotalMs, r.InputTokens, r.OutputTokens,
				r.CachedTokens, r.CacheWriteTokens, r.ReasoningTokens, r.CostUSD, r.UsageEstimated,
				r.ErrorType, r.ErrorMessage, r.ClientCancelled, r.StreamTruncated, r.PriceSource, r.App, r.Client); err != nil {
				stmt.Close()
				return err
			}
		}
		stmt.Close()
	}
	for _, b := range bodies {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO request_bodies (request_id, ts, key_id, request, response,
			request_truncated, response_truncated, encoding) VALUES (?,?,?,?,?,?,?,?)`,
			b.RequestID, b.TS, b.KeyID, compress(b.Request), compress(b.Response),
			b.RequestTruncated, b.ResponseTruncated, encodingGzip); err != nil {
			return err
		}
	}
	for _, s := range spend {
		if _, err := tx.Exec(`INSERT INTO spend (key_id, month, cost_usd, input_tokens, output_tokens, requests)
			VALUES (?,?,?,?,?,?) ON CONFLICT (key_id, month) DO UPDATE SET cost_usd = excluded.cost_usd,
			input_tokens = excluded.input_tokens, output_tokens = excluded.output_tokens, requests = excluded.requests`,
			s.KeyID, s.Month, s.CostUSD, s.InputTokens, s.OutputTokens, s.Requests); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LoadSpend returns every key's totals for month.
func (d *DB) LoadSpend(month string) ([]SpendRow, error) {
	rows, err := d.Query(`SELECT key_id, month, cost_usd, input_tokens, output_tokens, requests FROM spend WHERE month = ?`, month)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SpendRow
	for rows.Next() {
		var s SpendRow
		if err := rows.Scan(&s.KeyID, &s.Month, &s.CostUSD, &s.InputTokens, &s.OutputTokens, &s.Requests); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// RequestFilter narrows RecentRequests. Empty fields match everything.
type RequestFilter struct {
	Key    string    // key id ("tailnet" for keyless tailnet requests)
	App    string    // exact X-App-Name
	Client string    // exact tailnet machine
	Since  time.Time // zero: all time
}

// RecentRequests returns the newest rows (at most limit) that match f.
func (d *DB) RecentRequests(limit int, f RequestFilter) ([]RequestRow, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	q := `SELECT ` + requestCols + `,
		EXISTS (SELECT 1 FROM request_bodies b WHERE b.request_id = requests.id) FROM requests`
	var where []string
	args := []any{}
	for _, c := range [][2]string{{"key_id", f.Key}, {"app", f.App}, {"client", f.Client}} {
		if c[1] != "" {
			where = append(where, c[0]+` = ?`)
			args = append(args, c[1])
		}
	}
	if !f.Since.IsZero() {
		where = append(where, `ts >= ?`)
		args = append(args, f.Since.UTC().Format(TimeFormat))
	}
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	q += ` ORDER BY ts DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RequestRow{} // an empty list, not null, when there are none
	for rows.Next() {
		var r RequestRow
		var ttft sql.NullInt64
		if err := rows.Scan(&r.ID, &r.TS, &r.KeyID, &r.Mode, &r.Route, &r.Provider, &r.UpstreamModel, &r.Path,
			&r.Stream, &r.Status, &r.Attempts, &ttft, &r.TotalMs, &r.InputTokens, &r.OutputTokens,
			&r.CachedTokens, &r.CacheWriteTokens, &r.ReasoningTokens, &r.CostUSD, &r.UsageEstimated,
			&r.ErrorType, &r.ErrorMessage, &r.ClientCancelled, &r.StreamTruncated, &r.PriceSource, &r.App, &r.Client, &r.HasBody); err != nil {
			return nil, err
		}
		if ttft.Valid {
			r.TTFTms = &ttft.Int64
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UsageGroup is one line of a usage summary.
type UsageGroup struct {
	Group        string  `json:"group"`
	Requests     int64   `json:"requests"`
	Errors       int64   `json:"errors"` // 5xx and broken streams; client 4xx excluded
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	AvgTTFTms    float64 `json:"avg_ttft_ms"`
}

// UsageSummary groups requests since a time by key, model, provider,
// route, day, app (X-App-Name) or machine (the tailnet client).
func (d *DB) UsageSummary(since time.Time, groupBy string) ([]UsageGroup, error) {
	col := map[string]string{"key": "key_id", "model": "upstream_model", "provider": "provider", "route": "route", "day": "substr(ts,1,10)",
		"app": "app", "machine": "client"}[strings.ToLower(groupBy)]
	if col == "" {
		col = "key_id"
	}
	// Errors are the gateway's and providers' failures (5xx), not the
	// client's own mistakes (4xx: a bad key, a spent budget, a typo in a
	// model name). A stream that broke after its first byte was answered 200
	// but did not finish: it counts as an error too.
	rows, err := d.Query(`SELECT `+col+`, COUNT(*), SUM(status >= 500 OR stream_truncated), SUM(input_tokens), SUM(output_tokens),
		SUM(cost_usd), COALESCE(AVG(ttft_ms), 0) FROM requests WHERE ts >= ? GROUP BY 1 ORDER BY 6 DESC`,
		since.UTC().Format(TimeFormat))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UsageGroup{}
	for rows.Next() {
		var g UsageGroup
		if err := rows.Scan(&g.Group, &g.Requests, &g.Errors, &g.InputTokens, &g.OutputTokens, &g.CostUSD, &g.AvgTTFTms); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Prune applies the retention periods: request rows older than
// retentionDays and stored bodies older than bodyDays are deleted. A body
// never outlives its request row, so bodyDays is capped at retentionDays.
func (d *DB) Prune(now time.Time, retentionDays, bodyDays int) (requests, bodies int64, err error) {
	if requests, err = d.PruneRequests(now.AddDate(0, 0, -retentionDays)); err != nil {
		return 0, 0, err
	}
	bodies, err = d.PruneBodies(now.AddDate(0, 0, -min(bodyDays, retentionDays)))
	return requests, bodies, err
}

// PruneRequests deletes request rows older than before.
func (d *DB) PruneRequests(before time.Time) (int64, error) {
	res, err := d.Exec(`DELETE FROM requests WHERE ts < ?`, before.UTC().Format(TimeFormat))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RequestBody returns the stored bodies of one request.
func (d *DB) RequestBody(requestID string) (BodyRow, error) {
	var b BodyRow
	var req, resp []byte
	var encoding string
	err := d.QueryRow(`SELECT request_id, ts, key_id, request, response, request_truncated, response_truncated,
		encoding FROM request_bodies WHERE request_id = ?`, requestID).Scan(
		&b.RequestID, &b.TS, &b.KeyID, &req, &resp, &b.RequestTruncated, &b.ResponseTruncated, &encoding)
	if errors.Is(err, sql.ErrNoRows) {
		return b, ErrNotFound
	}
	if err != nil {
		return b, err
	}
	if b.Request, err = decompress(req, encoding); err != nil {
		return b, err
	}
	b.Response, err = decompress(resp, encoding)
	return b, err
}

// PruneBodies deletes stored bodies older than before.
func (d *DB) PruneBodies(before time.Time) (int64, error) {
	res, err := d.Exec(`DELETE FROM request_bodies WHERE ts < ?`, before.UTC().Format(TimeFormat))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// SeenModel is one provider and upstream model that requests went to.
type SeenModel struct {
	Provider      string  `json:"provider"`
	UpstreamModel string  `json:"upstream_model"`
	Requests      int64   `json:"requests"`
	InputTokens   int64   `json:"input_tokens"`
	OutputTokens  int64   `json:"output_tokens"`
	CostUSD       float64 `json:"cost_usd"`
	LastSeen      string  `json:"last_seen"`
	// Unpriced counts requests that used tokens but found no price. Rows
	// from before price_source existed count when they used tokens.
	Unpriced int64 `json:"unpriced"`
}

// SeenModels lists every provider and upstream model used since a time,
// most used first. The admin page uses it to find models that are being
// paid for but have no price, so their cost is not tracked.
func (d *DB) SeenModels(since time.Time) ([]SeenModel, error) {
	rows, err := d.Query(`SELECT provider, upstream_model, COUNT(*), SUM(input_tokens), SUM(output_tokens),
		SUM(cost_usd), MAX(ts),
		SUM(price_source = 'none' OR (price_source = '' AND input_tokens + output_tokens > 0))
		FROM requests WHERE ts >= ? AND provider != '' AND upstream_model != ''
		GROUP BY 1, 2 ORDER BY 3 DESC LIMIT 200`, since.UTC().Format(TimeFormat))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SeenModel{}
	for rows.Next() {
		var m SeenModel
		if err := rows.Scan(&m.Provider, &m.UpstreamModel, &m.Requests, &m.InputTokens, &m.OutputTokens, &m.CostUSD, &m.LastSeen, &m.Unpriced); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
