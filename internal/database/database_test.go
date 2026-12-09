package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"gvboard/internal/config"
	"gvboard/internal/model"
)

type mariadbStubState struct {
	mu       sync.Mutex
	execSQLs []string
	qSQLs    []string
	affected int64
}

var (
	mariadbStubMu  sync.Mutex
	mariadbStubMap = map[string]*mariadbStubState{}
)

func init() {
	sql.Register("gvboard_mariadb_stub", mariadbStubDriver{})
}

type mariadbStubDriver struct{}

func (mariadbStubDriver) Open(name string) (driver.Conn, error) {
	mariadbStubMu.Lock()
	st := mariadbStubMap[name]
	mariadbStubMu.Unlock()
	return &mariadbStubConn{st: st}, nil
}

type mariadbStubConn struct{ st *mariadbStubState }

func (c *mariadbStubConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *mariadbStubConn) Close() error                        { return nil }
func (c *mariadbStubConn) Begin() (driver.Tx, error)           { return mariadbStubTx{}, nil }
func (c *mariadbStubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return mariadbStubTx{}, nil
}

func (c *mariadbStubConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.st.mu.Lock()
	c.st.execSQLs = append(c.st.execSQLs, query)
	aff := c.st.affected
	c.st.mu.Unlock()
	return mariadbStubResult{id: 101, rows: aff}, nil
}

func (c *mariadbStubConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.st.mu.Lock()
	c.st.qSQLs = append(c.st.qSQLs, query)
	c.st.mu.Unlock()
	if strings.Contains(strings.ToUpper(query), "SELECT VERSION()") {
		return &mariadbStubRows{cols: []string{"VERSION()"}, data: [][]driver.Value{{"11.8.9-MariaDB"}}}, nil
	}
	return &mariadbStubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(101)}}}, nil
}

type mariadbStubTx struct{}

func (mariadbStubTx) Commit() error   { return nil }
func (mariadbStubTx) Rollback() error { return nil }

type mariadbStubResult struct{ id, rows int64 }

func (r mariadbStubResult) LastInsertId() (int64, error) { return r.id, nil }
func (r mariadbStubResult) RowsAffected() (int64, error) { return r.rows, nil }

type mariadbStubRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *mariadbStubRows) Columns() []string { return r.cols }
func (r *mariadbStubRows) Close() error      { return nil }
func (r *mariadbStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func TestMySQLDSN(t *testing.T) {
	// utf8mb4 使用握手 collation=utf8mb4_unicode_ci 且不传 charset=utf8mb4，避免 MariaDB 11.5+ 切到 utf8mb4_uca1400_ai_ci。
	dsn, err := DSN(config.DatabaseConfig{
		Driver:   config.DriverMySQL,
		Host:     "127.0.0.1",
		Port:     3306,
		Name:     "gvboard",
		User:     "gvboard",
		Password: "p@ss/w?rd#&%",
		Charset:  "utf8mb4",
	})
	if err != nil {
		t.Fatalf("DSN 构造失败: %v", err)
	}
	if strings.Contains(dsn, "charset=") {
		t.Fatalf("utf8mb4 DSN 不应附带 charset= 参数以防覆盖 collation_connection: %s", dsn)
	}
	parsed, err := gomysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("生成的 DSN 无法解析: %v (dsn=%s)", err, dsn)
	}
	if parsed.User != "gvboard" || parsed.Passwd != "p@ss/w?rd#&%" || parsed.Addr != "127.0.0.1:3306" ||
		parsed.DBName != "gvboard" || parsed.Collation != defaultMySQLCollation ||
		!parsed.ParseTime || parsed.Loc != time.Local || parsed.Timeout != 10*time.Second {
		t.Fatalf("DSN 解析结果与预期不符: %+v", parsed)
	}

	// IPv6 主机地址与空 Charset 回落 utf8mb4_unicode_ci。
	dsn6, err := DSN(config.DatabaseConfig{
		Driver: config.DriverMySQL,
		Host:   "::1",
		Port:   3306,
		Name:   "gvboard",
		User:   "u",
	})
	if err != nil {
		t.Fatalf("IPv6 DSN 构造失败: %v", err)
	}
	parsed6, err := gomysql.ParseDSN(dsn6)
	if err != nil || parsed6.Addr != "[::1]:3306" || parsed6.Collation != defaultMySQLCollation {
		t.Fatalf("IPv6 DSN 解析异常: err=%v parsed=%+v", err, parsed6)
	}

	// 显式非 utf8mb4 字符集保留 charset 参数。
	dsnCustom, err := DSN(config.DatabaseConfig{
		Driver:  config.DriverMySQL,
		Host:    "127.0.0.1",
		Port:    3306,
		Name:    "legacy",
		User:    "u",
		Charset: "latin1",
	})
	if err != nil {
		t.Fatalf("自定义字符集 DSN 构造失败: %v", err)
	}
	if !strings.Contains(dsnCustom, "charset=latin1") {
		t.Errorf("非 utf8mb4 字符集应保留 charset=latin1: %s", dsnCustom)
	}
}

func TestMySQLDisableWithReturningOnMariaDB(t *testing.T) {
	if d, ok := mysqlDialector("u:p@tcp(127.0.0.1:3306)/db").(*mysql.Dialector); !ok || !d.Config.DisableWithReturning {
		t.Fatal("mysqlDialector 应启用 DisableWithReturning")
	}

	openStub := func(t *testing.T, name string, disableReturning bool, affected int64) (*gorm.DB, *mariadbStubState) {
		t.Helper()
		st := &mariadbStubState{affected: affected}
		mariadbStubMu.Lock()
		mariadbStubMap[name] = st
		mariadbStubMu.Unlock()
		t.Cleanup(func() {
			mariadbStubMu.Lock()
			delete(mariadbStubMap, name)
			mariadbStubMu.Unlock()
		})
		rawDB, err := sql.Open("gvboard_mariadb_stub", name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rawDB.Close() })
		db, err := gorm.Open(mysql.New(mysql.Config{
			Conn:                 rawDB,
			DisableWithReturning: disableReturning,
		}), &gorm.Config{})
		if err != nil {
			t.Fatalf("gorm.Open 失败: %v", err)
		}
		return db, st
	}

	// MariaDB 11.8 下 OnConflict{DoNothing: true} 发生冲突（affected=0）：
	// 禁用 RETURNING 后走 ExecContext，RowsAffected 保持为 0（与 MySQL 一致）。
	dbSafe, stSafe := openStub(t, t.Name()+"_safe", true, 0)
	res := dbSafe.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.PluginKV{
		PluginCode: "checkin", K: "lock:1", V: "1",
	})
	if res.Error != nil {
		t.Fatalf("OnConflict Create 失败: %v", res.Error)
	}
	if res.RowsAffected != 0 {
		t.Fatalf("冲突时 RowsAffected 应为 0，实际 %d", res.RowsAffected)
	}
	if len(stSafe.execSQLs) != 1 || strings.Contains(strings.ToUpper(stSafe.execSQLs[0]), "RETURNING") {
		t.Errorf("应通过 ExecContext 执行且不包含 RETURNING，实际 %q", stSafe.execSQLs)
	}

	// 对照：默认不禁用 RETURNING 时，MariaDB 11.8 会拼 RETURNING 并在冲突时误将 RowsAffected 置为 1。
	dbUnsafe, stUnsafe := openStub(t, t.Name()+"_unsafe", false, 0)
	resUnsafe := dbUnsafe.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.PluginKV{
		PluginCode: "checkin", K: "lock:1", V: "1",
	})
	if resUnsafe.Error != nil {
		t.Fatalf("对照测试失败: %v", resUnsafe.Error)
	}
	hasReturning := false
	for _, q := range stUnsafe.qSQLs {
		if strings.Contains(strings.ToUpper(q), "RETURNING") {
			hasReturning = true
			break
		}
	}
	if !hasReturning || resUnsafe.RowsAffected != 1 {
		t.Errorf("对照验证异常：期望默认模式触发 RETURNING 且 RowsAffected=1，实际 hasReturning=%v rows=%d", hasReturning, resUnsafe.RowsAffected)
	}
}
