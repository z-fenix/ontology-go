package indexer

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/go-mysql-org/go-mysql/replication"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const mysqlGTIDSlotName = "mysql_gtid"

// ErrMySQLBinlogGTIDRequired is returned fail-closed when a datasource declares syncMode: mysql_binlog
// against a MySQL server that does not have gtid_mode=ON, binlog_format=ROW, and binlog_row_image=FULL.
// The indexer never silently degrades to polling.
var ErrMySQLBinlogGTIDRequired = errors.New("mysql binlog GTID CDC requires gtid_mode=ON, binlog_format=ROW, and binlog_row_image=FULL")

// MySQLBinlogPreflightResult captures the source server's binlog replication variables.
type MySQLBinlogPreflightResult struct {
	GTIDMode       string `json:"gtidMode"`
	BinlogFormat   string `json:"binlogFormat"`
	BinlogRowImage string `json:"binlogRowImage"`
}

// Validate returns ErrMySQLBinlogGTIDRequired if any mandatory MySQL CDC setting is not satisfied.
func (r MySQLBinlogPreflightResult) Validate() error {
	gm := strings.ToUpper(strings.TrimSpace(r.GTIDMode))
	bf := strings.ToUpper(strings.TrimSpace(r.BinlogFormat))
	bri := strings.ToUpper(strings.TrimSpace(r.BinlogRowImage))
	if gm != "ON" || bf != "ROW" || bri != "FULL" {
		return fmt.Errorf("%w: got gtid_mode=%q, binlog_format=%q, binlog_row_image=%q",
			ErrMySQLBinlogGTIDRequired, r.GTIDMode, r.BinlogFormat, r.BinlogRowImage)
	}
	return nil
}

func asMySQLSource(q RowSource) (*MySQLSource, bool) {
	if s, ok := q.(*MySQLSource); ok && s != nil {
		return s, true
	}
	return nil, false
}

// CheckMySQLBinlogGTIDPreflight verifies gtid_mode=ON, binlog_format=ROW, and binlog_row_image=FULL
// directly on the MySQL source database.
func CheckMySQLBinlogGTIDPreflight(ctx context.Context, db *sql.DB) (MySQLBinlogPreflightResult, error) {
	var res MySQLBinlogPreflightResult
	if db == nil {
		return res, fmt.Errorf("%w: nil mysql database handle", ErrMySQLBinlogGTIDRequired)
	}
	row := db.QueryRowContext(ctx, `SELECT @@GLOBAL.gtid_mode, @@GLOBAL.binlog_format, @@GLOBAL.binlog_row_image`)
	if err := row.Scan(&res.GTIDMode, &res.BinlogFormat, &res.BinlogRowImage); err != nil {
		return res, fmt.Errorf("mysql binlog preflight query failed: %w", err)
	}
	if err := res.Validate(); err != nil {
		return res, err
	}
	return res, nil
}

func queryMySQLGTIDExecuted(ctx context.Context, db *sql.DB) (string, error) {
	var raw sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT @@GLOBAL.gtid_executed`).Scan(&raw); err != nil {
		return "", fmt.Errorf("query @@GLOBAL.gtid_executed: %w", err)
	}
	return strings.TrimSpace(raw.String), nil
}

func queryMySQLTableColumns(ctx context.Context, db *sql.DB, tableSpec string) (schemaName, tableName string, cols []string, err error) {
	schemaName, tableName = splitMySQLSchemaTable(tableSpec)
	if schemaName == "" {
		var curDB sql.NullString
		if err := db.QueryRowContext(ctx, `SELECT DATABASE()`).Scan(&curDB); err != nil {
			return "", "", nil, fmt.Errorf("query mysql DATABASE(): %w", err)
		}
		schemaName = strings.TrimSpace(curDB.String)
	}
	rows, err := db.QueryContext(ctx, `
SELECT COLUMN_NAME
FROM INFORMATION_SCHEMA.COLUMNS
WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
ORDER BY ORDINAL_POSITION ASC`, schemaName, tableName)
	if err != nil {
		return "", "", nil, fmt.Errorf("query mysql columns for %s.%s: %w", schemaName, tableName, err)
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return "", "", nil, err
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		return "", "", nil, err
	}
	if len(cols) == 0 {
		return "", "", nil, fmt.Errorf("mysql table %s.%s has no visible columns in INFORMATION_SCHEMA.COLUMNS", schemaName, tableName)
	}
	return schemaName, tableName, cols, nil
}

func splitMySQLSchemaTable(name string) (schemaName, tableName string) {
	clean := strings.TrimSpace(name)
	clean = strings.ReplaceAll(clean, "`", "")
	if s, t, ok := strings.Cut(clean, "."); ok {
		if strings.EqualFold(strings.TrimSpace(s), "public") {
			return "", strings.TrimSpace(t)
		}
		return strings.TrimSpace(s), strings.TrimSpace(t)
	}
	return "", clean
}

func mysqlBinlogServerID(orgID, ontology, source string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(orgID + "|" + ontology + "|" + source))
	// Avoid server_id 0 and low common primary IDs (1..1000).
	id := binary.BigEndian.Uint32(h.Sum(nil))
	if id < 10000 {
		id += 10000
	}
	return id
}

func parseMySQLHostPort(addr string) (string, uint16, error) {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return strings.TrimSpace(addr), 3306, nil
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p <= 0 || p > 65535 {
		return "", 0, fmt.Errorf("invalid mysql port in %q", addr)
	}
	return host, uint16(p), nil
}

// recordMySQLCDCPreflightAlert emits a critical sync health alert when fail-closed GTID preflight fails.
func (ix *Indexer) recordMySQLCDCPreflightAlert(ctx context.Context, ont *spec.CompiledOntology, otName, msg string) {
	if ix == nil || ix.DB == nil || ont == nil {
		return
	}
	orgID := tenant.OrgFrom(ctx)
	alertID := fmt.Sprintf("hlth_mysql_cdc_%s_%s", ont.APIName, otName)
	_ = tenant.WithTx(ctx, ix.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO ops.health_alert
  (id, org_id, ontology, object_type, check_name, check_kind, severity, status, message, created_at, updated_at)
VALUES ($1, $2, $3, $4, 'mysql_binlog_gtid_preflight', 'SYNC_PREFLIGHT', 'CRITICAL', 'OPEN', $5, now(), now())
ON CONFLICT (id) DO UPDATE SET
  status = 'OPEN',
  message = EXCLUDED.message,
  updated_at = now(),
  resolved_at = NULL`,
			alertID, orgID, ont.APIName, otName, msg)
		return err
	})
}

// syncMySQLBinlog performs strict fail-closed pure-Go MySQL Binlog GTID CDC using go-mysql/replication.
// On first run (or forceFull / interrupted baseline), it anchors @@GLOBAL.gtid_executed and completes a
// chunked full snapshot before streaming incremental GTID transactions on subsequent rounds. Every
// incremental transaction atomically persists obj.*, edits.outbox, and the updated GTID set cursor in
// indexer.sync_state inside the same PostgreSQL transaction.
func (ix *Indexer) syncMySQLBinlog(
	ctx context.Context,
	ont *spec.CompiledOntology,
	p *sourcePlan,
	q RowSource,
	source string,
	cur cursor,
	forceFull bool,
	initialSync bool,
) (string, objstore.SyncStats, error) {
	mysqlSrc, ok := asMySQLSource(q)
	if !ok || mysqlSrc.DB == nil {
		return "mysql_binlog", objstore.SyncStats{}, fmt.Errorf("syncMode mysql_binlog requires a MySQL datasource connection")
	}

	// Strict fail-closed preflight: never silently degrade to polling.
	if _, err := CheckMySQLBinlogGTIDPreflight(ctx, mysqlSrc.DB); err != nil {
		ix.recordMySQLCDCPreflightAlert(ctx, ont, p.ot.APIName, err.Error())
		return "mysql_binlog", objstore.SyncStats{}, err
	}

	needBaseline := forceFull || cur.lastFull == nil || cur.fullAfterPK != "" || cur.cdcLSN == ""
	if needBaseline {
		baselineGTID, err := queryMySQLGTIDExecuted(ctx, mysqlSrc.DB)
		if err != nil {
			return "mysql_binlog", objstore.SyncStats{}, err
		}
		// Persist baseline GTID anchor before chunked fullSync so an interrupted snapshot keeps its anchor.
		if err := ix.write(ctx, func(tx pgx.Tx) error {
			return saveCDCCursor(ctx, tx, ont.APIName, source, baselineGTID, mysqlGTIDSlotName)
		}); err != nil {
			return "full", objstore.SyncStats{}, err
		}
		stats, err := ix.fullSync(ctx, ont, p, mysqlSrc, source, cur, objstore.SyncOptions{InitialSync: initialSync}, nil)
		if err != nil {
			return "full", stats, err
		}
		if err := ix.write(ctx, func(tx pgx.Tx) error {
			return saveCDCCursor(ctx, tx, ont.APIName, source, baselineGTID, mysqlGTIDSlotName)
		}); err != nil {
			return "full", stats, err
		}
		return "full", stats, nil
	}

	startGTID, err := mysql.ParseGTIDSet(mysql.MySQLFlavor, cur.cdcLSN)
	if err != nil {
		return "mysql_binlog", objstore.SyncStats{}, fmt.Errorf("invalid persisted mysql GTID set %q: %w", cur.cdcLSN, err)
	}
	targetGTIDStr, err := queryMySQLGTIDExecuted(ctx, mysqlSrc.DB)
	if err != nil {
		return "mysql_binlog", objstore.SyncStats{}, err
	}
	targetGTID, err := mysql.ParseGTIDSet(mysql.MySQLFlavor, targetGTIDStr)
	if err != nil {
		return "mysql_binlog", objstore.SyncStats{}, fmt.Errorf("parse server gtid_executed %q: %w", targetGTIDStr, err)
	}
	// Already caught up with server's executed GTID set.
	if startGTID.Contain(targetGTID) {
		return "mysql_binlog", objstore.SyncStats{}, nil
	}

	schemaName, tableName, colNames, err := queryMySQLTableColumns(ctx, mysqlSrc.DB, p.table)
	if err != nil {
		return "mysql_binlog", objstore.SyncStats{}, err
	}
	if strings.TrimSpace(mysqlSrc.DSN) == "" {
		return "mysql_binlog", objstore.SyncStats{}, fmt.Errorf("mysql binlog CDC requires source DSN on MySQLSource")
	}
	drvCfg, err := ParseMySQLDriverConfig(mysqlSrc.DSN)
	if err != nil {
		return "mysql_binlog", objstore.SyncStats{}, fmt.Errorf("parse mysql binlog DSN: %w", err)
	}
	host, port, err := parseMySQLHostPort(drvCfg.Addr)
	if err != nil {
		return "mysql_binlog", objstore.SyncStats{}, err
	}

	syncerCfg := replication.BinlogSyncerConfig{
		ServerID:                mysqlBinlogServerID(tenant.OrgFrom(ctx), ont.APIName, source),
		Flavor:                  mysql.MySQLFlavor,
		Host:                    host,
		Port:                    port,
		User:                    drvCfg.User,
		Password:                drvCfg.Passwd,
		ParseTime:               true,
		TimestampStringLocation: time.UTC,
		ReadTimeout:             10 * time.Second,
		HeartbeatPeriod:         2 * time.Second,
		TLSConfig:               mysqlSrc.TLS,
	}
	if mysqlSrc.Dial != nil {
		syncerCfg.Dialer = func(dctx context.Context, network, address string) (net.Conn, error) {
			return mysqlSrc.Dial(dctx, network, address)
		}
	}

	syncer := replication.NewBinlogSyncer(syncerCfg)
	defer syncer.Close()

	streamer, err := syncer.StartSyncGTID(startGTID.Clone())
	if err != nil {
		return "mysql_binlog", objstore.SyncStats{}, fmt.Errorf("start mysql GTID binlog stream: %w", err)
	}

	var total objstore.SyncStats
	opts := objstore.SyncOptions{EmitOutbox: true, InitialSync: false, SourceID: p.sourceID}
	persistedGTID := startGTID.Clone()
	var currentTxGTID string
	var txOps []cdcOp
	txCommitTS := time.Now().UTC()
	inTx := false
	appliedOps := 0
	limit := ix.cdcBatchLimit()
	idleTimeout := ix.cdcIdleTimeout()

	commitTx := func() error {
		nextGTID := persistedGTID.Clone()
		if currentTxGTID != "" {
			if uerr := nextGTID.Update(currentTxGTID); uerr != nil {
				return fmt.Errorf("update GTID set with %q: %w", currentTxGTID, uerr)
			}
		}
		var txStats objstore.SyncStats
		if len(txOps) > 0 || !nextGTID.Equal(persistedGTID) {
			if err := ix.write(ctx, func(tx pgx.Tx) error {
				st, err := ix.applyCDCOps(ctx, tx, ont, p, txOps, opts)
				if err != nil {
					return err
				}
				txStats = st
				return saveCDCCursor(ctx, tx, ont.APIName, source, nextGTID.String(), mysqlGTIDSlotName)
			}); err != nil {
				return err
			}
			total.Add(txStats)
			persistedGTID = nextGTID
		}
		appliedOps += len(txOps)
		txOps = txOps[:0]
		currentTxGTID = ""
		inTx = false
		return nil
	}

	for {
		if ctx.Err() != nil {
			return "mysql_binlog", total, ctx.Err()
		}
		waitTimeout := idleTimeout
		if inTx && waitTimeout < 5*time.Second {
			waitTimeout = 5 * time.Second
		}
		evCtx, cancel := context.WithTimeout(ctx, waitTimeout)
		ev, err := streamer.GetEvent(evCtx)
		cancel()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				if !inTx {
					break
				}
				if ctx.Err() != nil {
					return "mysql_binlog", total, ctx.Err()
				}
				return "mysql_binlog", total, fmt.Errorf("mysql binlog CDC stalled mid-transaction: %w", err)
			}
			return "mysql_binlog", total, fmt.Errorf("read mysql binlog event: %w", err)
		}
		if ev == nil || ev.Header == nil {
			continue
		}

		switch e := ev.Event.(type) {
		case *replication.GTIDEvent:
			if inTx {
				if err := commitTx(); err != nil {
					return "mysql_binlog", total, err
				}
			}
			gset, gerr := e.GTIDNext()
			if gerr != nil {
				return "mysql_binlog", total, fmt.Errorf("decode mysql GTIDEvent: %w", gerr)
			}
			currentTxGTID = gset.String()
			inTx = true
			txOps = txOps[:0]
			if ct := e.ImmediateCommitTime(); !ct.IsZero() {
				txCommitTS = ct.UTC()
			} else if ev.Header.Timestamp > 0 {
				txCommitTS = time.Unix(int64(ev.Header.Timestamp), 0).UTC()
			} else {
				txCommitTS = time.Now().UTC()
			}
		case *replication.RowsEvent:
			if e.Table == nil {
				continue
			}
			evSchema := string(e.Table.Schema)
			evTable := string(e.Table.Table)
			if !strings.EqualFold(evSchema, schemaName) || !strings.EqualFold(evTable, tableName) {
				continue
			}
			ops, derr := decodeMySQLRowsEventToCDCOps(ev.Header.EventType, e.Rows, colNames, p, txCommitTS)
			if derr != nil {
				return "mysql_binlog", total, fmt.Errorf("decode mysql RowsEvent on %s.%s: %w", evSchema, evTable, derr)
			}
			txOps = append(txOps, ops...)
		case *replication.XIDEvent:
			if err := commitTx(); err != nil {
				return "mysql_binlog", total, err
			}
			if persistedGTID.Contain(targetGTID) || appliedOps >= limit {
				return "mysql_binlog", total, nil
			}
		case *replication.QueryEvent:
			qStr := strings.TrimSpace(string(e.Query))
			if strings.EqualFold(qStr, "COMMIT") || (inTx && !strings.EqualFold(qStr, "BEGIN")) {
				// DDL or non-InnoDB autocommit statement carrying a GTID still advances the GTID set.
				if strings.EqualFold(qStr, "COMMIT") || (len(txOps) == 0 && currentTxGTID != "") {
					if err := commitTx(); err != nil {
						return "mysql_binlog", total, err
					}
					if persistedGTID.Contain(targetGTID) || appliedOps >= limit {
						return "mysql_binlog", total, nil
					}
				}
			}
		}
	}
	return "mysql_binlog", total, nil
}

// decodeMySQLRowsEventToCDCOps converts a MySQL binlog RowsEvent into normalized cdcOp items
// preserving MOST_RECENT_VALUE timestamp extraction and PK-change delete+upsert semantics.
func decodeMySQLRowsEventToCDCOps(
	evType replication.EventType,
	rows [][]any,
	colNames []string,
	p *sourcePlan,
	commitTS time.Time,
) ([]cdcOp, error) {
	if p == nil {
		return nil, fmt.Errorf("source plan is nil")
	}
	toColMap := func(vals []any) map[string]any {
		m := make(map[string]any, len(colNames))
		for i, name := range colNames {
			if i >= len(vals) {
				break
			}
			v := vals[i]
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			m[name] = v
		}
		return m
	}
	rowFromMap := func(m map[string]any) (objstore.SourceRow, error) {
		ts := commitTS
		if p.tsCol != "" && m[p.tsCol] != nil {
			tv, err := normalize(spec.TTimestamp, m[p.tsCol])
			if err != nil {
				return objstore.SourceRow{}, fmt.Errorf("mysql cdc timestamp column %s: %w", p.tsCol, err)
			}
			if parsed, ok := tv.(time.Time); ok {
				ts = parsed.UTC()
			}
		}
		return rowFromColumns(p, m, ts)
	}
	pkBase := spec.TString
	for _, c := range p.columns {
		if c.prop == p.ot.PrimaryKey {
			pkBase = c.base
			break
		}
	}
	if pkProp, ok := p.ot.Properties[p.ot.PrimaryKey]; ok && pkProp != nil && pkProp.Type.Base != "" {
		pkBase = pkProp.Type.Base
	}
	pkFromMap := func(m map[string]any) (string, error) {
		raw := m[p.pkCol]
		if raw == nil {
			return "", nil
		}
		norm, err := normalize(pkBase, raw)
		if err != nil {
			return "", err
		}
		return fmt.Sprint(norm), nil
	}

	var ops []cdcOp
	switch evType {
	case replication.WRITE_ROWS_EVENTv0, replication.WRITE_ROWS_EVENTv1, replication.WRITE_ROWS_EVENTv2:
		for _, r := range rows {
			sr, err := rowFromMap(toColMap(r))
			if err != nil {
				return nil, err
			}
			ops = append(ops, cdcOp{row: sr})
		}
	case replication.UPDATE_ROWS_EVENTv0, replication.UPDATE_ROWS_EVENTv1, replication.UPDATE_ROWS_EVENTv2:
		for i := 0; i+1 < len(rows); i += 2 {
			beforeMap := toColMap(rows[i])
			afterMap := toColMap(rows[i+1])
			sr, err := rowFromMap(afterMap)
			if err != nil {
				return nil, err
			}
			if oldPK, err := pkFromMap(beforeMap); err == nil && oldPK != "" && oldPK != sr.PK {
				ops = append(ops, cdcOp{delete: true, pk: oldPK})
			}
			ops = append(ops, cdcOp{row: sr})
		}
	case replication.DELETE_ROWS_EVENTv0, replication.DELETE_ROWS_EVENTv1, replication.DELETE_ROWS_EVENTv2:
		for _, r := range rows {
			pk, err := pkFromMap(toColMap(r))
			if err != nil {
				return nil, err
			}
			if pk != "" {
				ops = append(ops, cdcOp{delete: true, pk: pk})
			}
		}
	}
	return ops, nil
}
