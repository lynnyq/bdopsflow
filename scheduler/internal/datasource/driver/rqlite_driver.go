package driver

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	rqlite "github.com/rqlite/gorqlite"
)

type RqliteDriver struct {
	conn   *rqlite.Connection
	config DatasourceConfig
}

func NewRqliteDriver() Driver {
	return &RqliteDriver{}
}

func (d *RqliteDriver) Connect(ctx context.Context, config DatasourceConfig) error {
	d.config = config

	scheme := "http"
	if ssl, ok := config.Config["ssl"]; ok {
		if sslBool, ok := ssl.(bool); ok && sslBool {
			scheme = "https"
		}
	}

	slog.Debug("rqlite connecting", "mode", config.ConnectionMode, "host", config.Host, "port", config.Port, "ssl", scheme == "https")

	var conn *rqlite.Connection
	var err error

	if config.ConnectionMode == "multi" && config.RqliteHosts != "" {
		slog.Debug("rqlite multi-node mode", "hosts", config.RqliteHosts)
		hosts := strings.Split(config.RqliteHosts, ",")
		urls := make([]string, 0, len(hosts))
		for i, host := range hosts {
			hosts[i] = strings.TrimSpace(host)
			if !strings.Contains(hosts[i], ":") {
				hosts[i] = hosts[i] + ":4001"
			}
			u := &url.URL{
				Scheme: scheme,
				Host:   hosts[i],
			}
			if config.Username != "" && config.Password != "" {
				u.User = url.UserPassword(config.Username, config.Password)
			}
			urls = append(urls, u.String())
		}

		for _, u := range urls {
			conn, err = rqlite.Open(u)
			if err != nil {
				slog.Debug("rqlite node connect failed, trying next", "url", u, "error", err)
				continue
			}
			stmt := rqlite.ParameterizedStatement{Query: "SELECT 1"}
			qr, testErr := conn.QueryOneParameterized(stmt)
			if testErr == nil && qr.Err == nil {
				slog.Debug("rqlite node connected successfully", "url", u)
				break
			}
			slog.Debug("rqlite node test failed, trying next", "url", u, "error", testErr)
			conn.Close()
			conn = nil
		}
		if conn == nil {
			slog.Error("rqlite failed to connect to any node", "hosts", config.RqliteHosts)
			return fmt.Errorf("failed to connect to any rqlite node")
		}
	} else {
		port := config.Port
		if port == 0 {
			port = 4001
		}

		u := &url.URL{
			Scheme: scheme,
			Host:   fmt.Sprintf("%s:%d", config.Host, port),
		}
		if config.Username != "" && config.Password != "" {
			u.User = url.UserPassword(config.Username, config.Password)
		}

		conn, err = rqlite.Open(u.String())
		if err != nil {
			slog.Error("rqlite connection failed", "host", config.Host, "port", port, "error", err)
			return fmt.Errorf("failed to connect to rqlite: %w", err)
		}
	}

	d.conn = conn
	slog.Info("rqlite connected", "mode", config.ConnectionMode, "host", config.Host, "port", config.Port)
	return nil
}

func (d *RqliteDriver) TestConnection(ctx context.Context) error {
	if d.conn == nil {
		return fmt.Errorf("rqlite connection not established")
	}
	rows, err := d.conn.QueryOneParameterizedContext(ctx, rqlite.ParameterizedStatement{Query: "SELECT 1"})
	if err != nil {
		return fmt.Errorf("rqlite test connection failed: %w", err)
	}
	if rows.Err != nil {
		return fmt.Errorf("rqlite test connection failed: %w", rows.Err)
	}
	return nil
}

func (d *RqliteDriver) Ping(ctx context.Context) error {
	if d.conn == nil {
		return fmt.Errorf("rqlite connection not established")
	}
	return nil
}

func (d *RqliteDriver) Close() error {
	if d.conn != nil {
		d.conn.Close()
	}
	return nil
}

func (d *RqliteDriver) Query(ctx context.Context, query string, args ...interface{}) (*QueryResult, error) {
	if d.conn == nil {
		return nil, &DatasourceError{
			Err:            fmt.Errorf("rqlite connection not established"),
			Category:       ErrCategoryConnection,
			DatasourceType: "rqlite",
			Retryable:      false,
		}
	}

	slog.Debug("rqlite executing query", "sql_preview", truncateSQL(query, 200))

	stmt := rqlite.ParameterizedStatement{Query: normalizeSQL(query)}
	if len(args) > 0 {
		stmt.Arguments = args
	}

	// rqlite 的读取接口（/db/query）只接受读语句，写入语句（INSERT/UPDATE/DELETE 等）
	// 必须走写入接口（/db/execute），否则会返回 read-only 相关错误。
	if !isRqliteReadStatement(stmt.Query) {
		return d.execWrite(ctx, stmt)
	}

	qr, err := d.conn.QueryOneParameterizedContext(ctx, stmt)
	if err != nil {
		slog.Error("rqlite query execution failed", "sql_preview", truncateSQL(query, 200), "error", err)
		return nil, ClassifyError(err, "rqlite")
	}
	if qr.Err != nil {
		slog.Error("rqlite query result error", "sql_preview", truncateSQL(query, 200), "error", qr.Err)
		return nil, ClassifyError(qr.Err, "rqlite")
	}

	columns := qr.Columns()
	var resultRows [][]interface{}
	for qr.Next() {
		slice, err := qr.Slice()
		if err != nil {
			return nil, ClassifyError(err, "rqlite")
		}
		row := make([]interface{}, len(slice))
		copy(row, slice)
		resultRows = append(resultRows, row)
	}

	return NormalizeQueryResult(&QueryResult{
		Columns:  columns,
		Rows:     resultRows,
		RowCount: int64(len(resultRows)),
	}), nil
}

// execWrite 通过 rqlite 写入接口（/db/execute）执行 DML/DDL 语句。
// 写入语句没有结果集，因此返回的 QueryResult 只带影响行数（RowCount）。
func (d *RqliteDriver) execWrite(ctx context.Context, stmt rqlite.ParameterizedStatement) (*QueryResult, error) {
	wr, err := d.conn.WriteOneParameterizedContext(ctx, stmt)
	if err != nil {
		slog.Error("rqlite write execution failed", "sql_preview", truncateSQL(stmt.Query, 200), "error", err)
		return nil, ClassifyError(err, "rqlite")
	}
	if wr.Err != nil {
		slog.Error("rqlite write result error", "sql_preview", truncateSQL(stmt.Query, 200), "error", wr.Err)
		return nil, ClassifyError(wr.Err, "rqlite")
	}

	slog.Debug("rqlite write executed", "sql_preview", truncateSQL(stmt.Query, 200), "rows_affected", wr.RowsAffected)
	return NormalizeQueryResult(&QueryResult{RowCount: wr.RowsAffected}), nil
}

// isRqliteReadStatement 判断 SQL 是否为只读语句，用于区分 rqlite 的读写接口。
// 除 SELECT/WITH/PRAGMA/EXPLAIN/SHOW 等只读语句外，其余语句（INSERT/UPDATE/DELETE/DDL 等）
// 均按写入语句处理，避免写入语句误发到只读接口导致报错。
func isRqliteReadStatement(sql string) bool {
	trimmed := skipLeadingSQLComments(strings.TrimSpace(sql))
	if trimmed == "" {
		return false
	}

	keyword := trimmed
	if idx := strings.IndexAny(keyword, " \t\r\n("); idx > 0 {
		keyword = keyword[:idx]
	}

	switch strings.ToUpper(keyword) {
	case "SELECT", "WITH", "PRAGMA", "EXPLAIN", "SHOW", "DESCRIBE", "DESC", "VALUES":
		return true
	default:
		return false
	}
}

// skipLeadingSQLComments 跳过 SQL 开头的空白与注释（-- 行注释、/* */ 块注释），
// 便于后续按首个关键字判断语句类型。
func skipLeadingSQLComments(sql string) string {
	for {
		switch {
		case strings.HasPrefix(sql, "--"):
			idx := strings.IndexByte(sql, '\n')
			if idx < 0 {
				return ""
			}
			sql = strings.TrimSpace(sql[idx+1:])
		case strings.HasPrefix(sql, "/*"):
			idx := strings.Index(sql, "*/")
			if idx < 0 {
				return ""
			}
			sql = strings.TrimSpace(sql[idx+2:])
		default:
			return sql
		}
	}
}

func (d *RqliteDriver) GetDatabases(ctx context.Context) ([]string, error) {
	return []string{"main"}, nil
}

func (d *RqliteDriver) GetTables(ctx context.Context, database string) ([]TableInfo, error) {
	result, err := d.Query(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return nil, err
	}
	var tables []TableInfo
	for _, row := range result.Rows {
		if len(row) > 0 {
			tables = append(tables, TableInfo{Name: fmt.Sprintf("%v", row[0])})
		}
	}
	return tables, nil
}

func (d *RqliteDriver) GetColumns(ctx context.Context, database, table string) ([]ColumnInfo, error) {
	result, err := d.Query(ctx, fmt.Sprintf("PRAGMA table_info(%s)", escapeRqliteIdentifier(table)))
	if err != nil {
		return nil, err
	}
	var columns []ColumnInfo
	for _, row := range result.Rows {
		if len(row) >= 6 {
			columns = append(columns, ColumnInfo{
				Name:     fmt.Sprintf("%v", row[1]),
				Type:     fmt.Sprintf("%v", row[2]),
				Nullable: fmt.Sprintf("%v", row[3]) == "0",
			})
		}
	}
	return columns, nil
}

func (d *RqliteDriver) SupportsCancel() bool {
	return false
}

func (d *RqliteDriver) QueryWithDB(ctx context.Context, query string, database string) (*QueryResult, error) {
	return d.Query(ctx, query)
}

// TryQueryWithDB 非阻塞版本的 QueryWithDB。rqlite 驱动不会长时间阻塞，直接委托给 QueryWithDB。
func (d *RqliteDriver) TryQueryWithDB(ctx context.Context, query string, database string) (*QueryResult, error) {
	return d.QueryWithDB(ctx, query, database)
}

func (d *RqliteDriver) UseDatabase(ctx context.Context, database string) error {
	return nil
}

func escapeRqliteIdentifier(name string) string {
	return strings.ReplaceAll(name, `"`, `""`)
}
