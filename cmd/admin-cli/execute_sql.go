package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sqlscript"
)

func executeSQL(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("execute-sql", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("file", "", "SQL file")
	count := flags.Bool("count", false, "count statements without connecting")
	if err := flags.Parse(args); err != nil || *path == "" || flags.NArg() != 0 {
		return errors.New("usage: admin-cli execute-sql --file PATH [--count]")
	}
	raw, err := os.ReadFile(*path) // #nosec G304 -- 运维显式指定本地 SQL 文件
	if err != nil {
		return fmt.Errorf("读取 SQL 文件: %w", err)
	}
	statements, err := sqlscript.Split(raw)
	if err != nil {
		return err
	}
	if *count {
		_, err = fmt.Fprintln(out, len(statements))
		return err
	}
	cfg, err := config.LoadDatabase()
	if err != nil {
		return err
	}
	db, err := database.Open(ctx, cfg)
	if err != nil {
		return errors.New("无法连接发布 SQL 的目标数据库")
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // CLI 随后退出
	summary, err := sqlscript.Execute(ctx, db, cfg.Name, statements, out)
	if err != nil {
		return err
	}
	if bytes.Contains(raw, []byte("-- Shared Agent fragments.")) {
		if err := oaedit.ValidateStoredPrompts(ctx, db); err != nil {
			return fmt.Errorf("提示词升级校验失败，请先在管理端修正配置再部署: %w", err)
		}
	}
	if bytes.Contains(raw, []byte("-- MCP relational grants.")) {
		if err := migrateMCPGrants(ctx, db, grantMigrationIDs); err != nil {
			return fmt.Errorf("MCP 令牌授权迁移失败: %w", err)
		}
	}
	if activateKeyPolicies(raw) {
		if err := migrateKeyPolicies(ctx, db); err != nil {
			return fmt.Errorf("访问密钥策略迁移失败: %w", err)
		}
		if _, err := fmt.Fprintln(out, "access_key_policies=enabled"); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(out, "executed=%d ignored=%d\n", summary.Executed, summary.Ignored)
	return err
}
