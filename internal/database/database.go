// Package database 负责建立 MySQL / PostgreSQL 连接。
package database

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"go.uber.org/zap"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gvboard/internal/config"
)

const defaultMySQLCollation = "utf8mb4_unicode_ci"

// DSN 根据配置生成连接串。
func DSN(c config.DatabaseConfig) (string, error) {
	switch c.Driver {
	case config.DriverMySQL:
		// 使用 FormatDSN 安全转义密码特殊字符并兼容 IPv6；
		// utf8mb4 时在握手阶段直接指定 utf8mb4_unicode_ci（不附带 charset=utf8mb4），
		// 避免 MariaDB 11.5+ 执行 SET NAMES utf8mb4 后切换为 utf8mb4_uca1400_ai_ci，
		// 与 schema 中的 utf8mb4_unicode_ci 或存量表发生排序规则混用冲突（Error 1267）。
		// loc=Local 与原项目一致：时间字段均为 int 时间戳，此参数仅影响 DATETIME 类型。
		cfg := gomysql.NewConfig()
		cfg.User = c.User
		cfg.Passwd = c.Password
		cfg.Net = "tcp"
		cfg.Addr = net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
		cfg.DBName = c.Name
		cfg.ParseTime = true
		cfg.Loc = time.Local
		cfg.Timeout = 10 * time.Second
		if cs := strings.TrimSpace(c.Charset); cs == "" || strings.EqualFold(cs, "utf8mb4") {
			cfg.Collation = defaultMySQLCollation
		} else {
			cfg.Params = map[string]string{"charset": cs}
		}
		return cfg.FormatDSN(), nil
	case config.DriverPostgres:
		u := url.URL{
			Scheme:   "postgres",
			User:     url.UserPassword(c.User, c.Password),
			Host:     fmt.Sprintf("%s:%d", c.Host, c.Port),
			Path:     "/" + c.Name,
			RawQuery: url.Values{"sslmode": {c.SSLMode}, "connect_timeout": {"10"}}.Encode(),
		}
		return u.String(), nil
	}
	return "", fmt.Errorf("不支持的数据库驱动: %s", c.Driver)
}

func mysqlDialector(dsn string) gorm.Dialector {
	// 禁用 GORM 对 MariaDB >=10.5 自动启用的 RETURNING 子句：
	// OnConflict{DoNothing: true} 会被改写为 ON DUPLICATE KEY UPDATE id=id，
	// 附加 RETURNING 后 MariaDB 在冲突时仍返回旧行，导致 RowsAffected 为 1（MySQL 下为 0），
	// 破坏 PluginKV.SetNX 与插件注册等依赖 RowsAffected==1 判断插入成功的逻辑。
	return mysql.New(mysql.Config{
		DSN:                  dsn,
		DisableWithReturning: true,
	})
}

// Open 打开数据库连接并校验连通性。
func Open(c config.DatabaseConfig, log *zap.Logger, debug bool) (*gorm.DB, error) {
	dsn, err := DSN(c)
	if err != nil {
		return nil, err
	}
	var dialector gorm.Dialector
	if c.Driver == config.DriverPostgres {
		dialector = postgres.Open(dsn)
	} else {
		dialector = mysqlDialector(dsn)
	}

	level := gormlogger.Warn
	if debug {
		level = gormlogger.Info
	}
	db, err := gorm.Open(dialector, &gorm.Config{
		Logger:                                   newGormLogger(log, level, c.SlowThreshold),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		return nil, fmt.Errorf("连接数据库失败: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(c.MaxOpenConns)
	sqlDB.SetMaxIdleConns(c.MaxIdleConns)
	sqlDB.SetConnMaxLifetime(c.ConnMaxLifetime)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("数据库不可达: %w", err)
	}
	return db, nil
}

// Close 关闭数据库连接。
func Close(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}
