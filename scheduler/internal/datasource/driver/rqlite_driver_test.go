package driver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
)

func TestIsRqliteReadStatement(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want bool
	}{
		{"select", "SELECT * FROM users", true},
		{"select 换行", "\n  SELECT 1", true},
		{"with", "WITH t AS (SELECT 1) SELECT * FROM t", true},
		{"pragma", "PRAGMA table_info(users)", true},
		{"explain", "EXPLAIN SELECT 1", true},
		{"show", "SHOW TABLES", true},
		{"desc", "DESC users", true},
		{"行注释开头", "-- 注释\nSELECT 1", true},
		{"块注释开头", "/* 注释 */ SELECT 1", true},
		{"update", "UPDATE users SET name = 'a' WHERE id = 1", false},
		{"delete", "DELETE FROM users WHERE id = 1", false},
		{"insert", "INSERT INTO users(name) VALUES('a')", false},
		{"replace", "REPLACE INTO users(id) VALUES(1)", false},
		{"create", "CREATE TABLE t(id INTEGER)", false},
		{"drop", "DROP TABLE t", false},
		{"alter", "ALTER TABLE users ADD COLUMN age INTEGER", false},
		{"行注释开头 update", "-- 更新数据\nUPDATE users SET name = 'a'", false},
		{"空语句", "   ", false},
		{"仅注释", "-- 只有注释", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isRqliteReadStatement(tt.sql); got != tt.want {
				t.Errorf("isRqliteReadStatement(%q) = %v, want %v", tt.sql, got, tt.want)
			}
		})
	}
}

// newFakeRqliteServer 启动一个模拟 rqlite HTTP API 的服务，
// 记录请求路径并按路径返回 /status、/db/query、/db/execute 的响应。
func newFakeRqliteServer(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()

	var mu sync.Mutex
	var paths []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/status":
			// leader 与 metadata 用于 gorqlite 的集群信息发现，api_addr 使用本服务地址
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"store": map[string]interface{}{
					"leader": "1",
					"metadata": map[string]interface{}{
						"1": map[string]string{"api_addr": r.Host},
					},
				},
			})
		case "/db/query":
			_, _ = w.Write([]byte(`{"results":[{"columns":["id"],"types":["integer"],"values":[[1]]}]}`))
		case "/db/execute":
			_, _ = w.Write([]byte(`{"results":[{"rows_affected":3,"last_insert_id":0}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	snapshot := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := make([]string, len(paths))
		copy(out, paths)
		return out
	}
	return srv, snapshot
}

func TestRqliteDriverRoutesWriteToExecuteAPI(t *testing.T) {
	srv, paths := newFakeRqliteServer(t)
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("解析测试服务地址失败: %v", err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("解析测试服务端口失败: %v", err)
	}

	d := NewRqliteDriver().(*RqliteDriver)
	if err := d.Connect(context.Background(), DatasourceConfig{Host: u.Hostname(), Port: port}); err != nil {
		t.Fatalf("连接模拟 rqlite 失败: %v", err)
	}
	defer func() {
		if err := d.Close(); err != nil {
			t.Errorf("关闭连接失败: %v", err)
		}
	}()

	t.Run("update 走写入接口", func(t *testing.T) {
		result, err := d.Query(context.Background(), "UPDATE users SET name = 'a' WHERE id = 1;")
		if err != nil {
			t.Fatalf("执行 UPDATE 失败: %v", err)
		}
		if result.RowCount != 3 {
			t.Errorf("RowCount = %d, want 3", result.RowCount)
		}
		if len(result.Columns) != 0 || len(result.Rows) != 0 {
			t.Errorf("写入语句应返回空结果集, got columns=%v rows=%v", result.Columns, result.Rows)
		}
		want := "/db/execute"
		if got := paths()[len(paths())-1]; got != want {
			t.Errorf("请求路径 = %q, want %q", got, want)
		}
	})

	t.Run("select 仍走读取接口", func(t *testing.T) {
		result, err := d.Query(context.Background(), "SELECT id FROM users")
		if err != nil {
			t.Fatalf("执行 SELECT 失败: %v", err)
		}
		if result.RowCount != 1 {
			t.Errorf("RowCount = %d, want 1", result.RowCount)
		}
		want := "/db/query"
		if got := paths()[len(paths())-1]; got != want {
			t.Errorf("请求路径 = %q, want %q", got, want)
		}
	})
}
