package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"reflect"
	"strconv"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
)

func runFileMigration(ctx context.Context, args []string, db *sql.DB, box *secretbox.Box, ids *idgen.Generator, out io.Writer) error {
	flags := flag.NewFlagSet("migrate-file-storage", flag.ContinueOnError)
	run := flags.Bool("execute", false, "预检通过后写入文件引用")
	verify := flags.Bool("verify", false, "只读核验全部迁移结果")
	serverOnly := flags.Bool("server-only", false, "未部署公众号服务")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *run && *verify {
		return errors.New("usage: migrate-file-storage [--execute | --verify] [--server-only]")
	}
	var oa *sql.DB
	if !*serverOnly {
		dsn := config.MigrationOADSN()
		if dsn == "" {
			return errors.New("迁移任务需要 OA_MYSQL_DSN，未部署 OA 时使用 --server-only")
		}
		conn, err := sql.Open("mysql", dsn)
		if err != nil {
			return errors.New("OA_MYSQL_DSN 无效")
		}
		defer func() { _ = conn.Close() }()
		if conn.PingContext(ctx) != nil {
			return errors.New("无法连接 OA 迁移目标库")
		}
		oa = conn
	}
	m := fileMigration{db: db, oa: oa, repo: filestorage.New(db, box, ids, nil), out: out}
	return m.run(ctx, box, *run, *verify)
}

type fileMigration struct {
	db, oa  *sql.DB
	repo    *filestorage.Repository
	out     io.Writer
	origin  string
	objects map[string]string
	write   bool
	pending int
	invalid int
}

func legacyStorage(ctx context.Context, db *sql.DB, box *secretbox.Box) (filestorage.Config, error) {
	var c filestorage.Config
	var cipher string
	err := db.QueryRowContext(ctx, `SELECT
 COALESCE(MAX(IF(config_key='gfs_url',config_value,NULL)),''),
 COALESCE(MAX(IF(config_key='gfs_app_id',config_value,NULL)),''),
 COALESCE(MAX(IF(config_key='gfs_app_secret',config_value,NULL)),'')
 FROM system_config WHERE singleton IS NULL AND config_key IN ('gfs_url','gfs_app_id','gfs_app_secret')`).Scan(&c.URL, &c.AppID, &cipher)
	if err != nil || (c.URL == "" && c.AppID == "" && cipher == "") {
		return c, err
	}
	plain, err := box.Open(cipher)
	var pair struct{ URL, Value string }
	if err != nil || json.Unmarshal([]byte(plain), &pair) != nil || pair.URL != c.URL || pair.Value == "" || c.URL == "" || c.AppID == "" {
		return c, errors.New("原 GFS 配置不完整、解密失败或密钥与服务地址不匹配")
	}
	c.Provider, c.Secret = "gfs", pair.Value
	return c, nil
}

func (m *fileMigration) run(ctx context.Context, box *secretbox.Box, execute, verify bool) error {
	old, err := legacyStorage(ctx, m.db, box)
	if err != nil {
		return err
	}
	saved, err := m.repo.Config(ctx)
	if err != nil {
		return err
	}
	if old.Provider != "" {
		m.origin = old.Origin()
		if _, err = m.repo.Test(ctx, old); err != nil {
			return err
		}
		if saved.Provider != "" {
			if saved.Provider != "gfs" || saved.Origin() != m.origin {
				return errors.New("独立存储配置已经变更，停止迁移")
			}
			if _, err = m.repo.Storage(ctx); err != nil {
				return err
			}
		} else {
			m.pending++
		}
	}
	if err = m.scan(ctx); err != nil {
		return err
	}
	if m.oa != nil {
		if err = m.verifyOA(ctx); err != nil {
			return err
		}
	}
	if verify && m.pending > 0 {
		return fmt.Errorf("仍有 %d 项未完成迁移", m.pending)
	}
	if !execute || m.pending == 0 {
		return nil
	}
	if old.Provider != "" && saved.Provider == "" {
		if err = m.repo.SaveConfig(ctx, old); err != nil {
			return err
		}
	}
	m.write = true
	m.pending = 0
	return m.scan(ctx)
}

// Columns come only from the fixed list below. Legacy data is never overwritten.
type fileColumn struct {
	db                                  *sql.DB
	table, source, origin, target, kind string
}

func (m *fileMigration) scan(ctx context.Context) error {
	m.objects = make(map[string]string)
	cols := []fileColumn{
		{m.db, "platform_setting", "public_site_icon_file_id", "public_site_icon_origin", "public_site_icon_storage_id", ""},
		{m.db, "platform_setting", "wechat_qrcode_file_id", "wechat_qrcode_origin", "wechat_qrcode_storage_id", ""},
		{m.db, "platform_setting", "police_icon_file_id", "police_icon_origin", "police_icon_storage_id", ""},
		{m.db, "public_site_case", "qrcode_file_id", "qrcode_origin", "qrcode_storage_id", ""},
		{m.db, "public_site_case", "screenshots", "", "storage_screenshots", "screenshots"},
		{m.db, "workspace_project", "icon_file_id", "icon_origin", "icon_storage_id", ""},
		{m.db, "project_node", "gfs_id", "gfs_origin", "file_id", ""},
		{m.db, "image_job", "result", "", "storage_result", "result"},
	}
	if m.oa != nil {
		cols = append(cols,
			fileColumn{m.oa, "official_draft_asset", "gfs_file_id", "gfs_origin", "file_id", ""},
			fileColumn{m.oa, "official_draft_media", "gfs_file_id", "gfs_origin", "file_id", ""},
			fileColumn{m.oa, "official_platform_draft", "cover_uploads", "", "storage_cover_uploads", "covers"})
	}

	for _, col := range cols {
		count, err := m.column(ctx, col)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", col.table, col.source, err)
		}
		_, _ = fmt.Fprintf(m.out, "%s.%s=%d\n", col.table, col.source, count)
	}
	_, _ = fmt.Fprintf(m.out, "write=%t unique=%d pending=%d\n", m.write, len(m.objects), m.pending)
	if m.invalid > 0 {
		return fmt.Errorf("发现 %d 条异常引用，已停止迁移", m.invalid)
	}
	return nil
}

func (m *fileMigration) resolve(ctx context.Context, origin, key string) (string, error) {
	id, err := strconv.ParseInt(key, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != key {
		return "", errors.New("原文件 ID 无效")
	}
	if origin == "" || origin != m.origin {
		return "", errors.New("原文件来源缺失或与 GFS 配置不符")
	}
	if cached, ok := m.objects[key]; ok {
		return cached, nil
	}
	var target int64
	if m.write {
		f, e := m.repo.Register(ctx, origin, key, "", "", 0)
		if e != nil {
			return "", e
		}
		target = f.ID
	} else {
		err = m.db.QueryRowContext(ctx, "SELECT id FROM storage_file WHERE provider='gfs' AND storage_origin=? AND file_key=?", origin, key).Scan(&target)
		if errors.Is(err, sql.ErrNoRows) {
			m.objects[key] = ""
			return "", nil
		}
		if err != nil {
			return "", err
		}
	}
	m.objects[key] = strconv.FormatInt(target, 10)
	return m.objects[key], nil
}

func (m *fileMigration) column(ctx context.Context, col fileColumn) (int, error) {
	origin := "''"
	if col.origin != "" {
		origin = "COALESCE(" + col.origin + ",'')"
	}
	q := fmt.Sprintf("SELECT id,%s,%s,%s FROM %s WHERE %s IS NOT NULL ORDER BY id", col.source, origin, col.target, col.table, col.source)
	rows, err := col.db.QueryContext(ctx, q)
	if err != nil {
		return 0, err
	}
	defer rows.Close() //nolint:errcheck // read only
	var count int
	for rows.Next() {
		var id int64
		var old, current []byte
		var src string
		if err := rows.Scan(&id, &old, &src, &current); err != nil {
			return count, err
		}
		if col.kind == "" && (len(old) == 0 || string(old) == "0") {
			continue
		}
		count++
		if err := m.row(ctx, col, id, old, src, current); err != nil {
			if m.write {
				return count, fmt.Errorf("id=%d: %w", id, err)
			}
			m.invalid++
			_, _ = fmt.Fprintf(m.out, "%s.%s id=%d: %v\n", col.table, col.source, id, err)
		}
	}
	return count, rows.Err()
}

func (m *fileMigration) row(ctx context.Context, col fileColumn, id int64, old []byte, origin string, current []byte) error {
	var expected string
	var err error
	missing := false
	resolve := func(src, key string) (string, error) {
		value, e := m.resolve(ctx, src, key)
		missing = missing || value == ""
		return value, e
	}
	empty := " IS NULL"
	if col.kind == "" {
		empty = " IS NULL OR " + col.target + "=0"
		expected, err = resolve(origin, string(old))
		if len(current) == 0 || string(current) == "0" {
			current = nil
		}
	} else {
		var next []byte
		next, err = convertStorageJSON(col.kind, old, resolve)
		expected = string(next)
		if current != nil && err == nil && !missing && equalStorageJSON(current, next) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	if current != nil {
		if !missing && expected == string(current) {
			return nil
		}
		return errors.New("目标引用冲突，禁止覆盖")
	}
	if !m.write {
		m.pending++
		return nil
	}
	q := fmt.Sprintf("UPDATE %s SET %s=? WHERE id=? AND (%s%s)", col.table, col.target, col.target, empty)
	result, err := col.db.ExecContext(ctx, q, expected, id)
	if err != nil {
		return err
	}
	if n, e := result.RowsAffected(); e != nil || n != 1 {
		return errors.New("目标行已变更，请重新预检")
	}
	return nil
}

func jsonNumbers(raw []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(dst)
}
func equalStorageJSON(a, b []byte) bool {
	var left, right any
	return jsonNumbers(a, &left) == nil && jsonNumbers(b, &right) == nil && reflect.DeepEqual(left, right)
}

func convertStorageJSON(kind string, raw []byte, resolve func(string, string) (string, error)) ([]byte, error) {
	if kind == "screenshots" {
		var images []struct {
			Origin string
			FileID string `json:"file_id"`
		}
		if err := json.Unmarshal(raw, &images); err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(images))
		for _, image := range images {
			id, err := resolve(image.Origin, image.FileID)
			if err != nil {
				return nil, err
			}
			keys = append(keys, id)
		}
		return json.Marshal(keys)
	}
	var obj map[string]any
	if err := jsonNumbers(raw, &obj); err != nil {
		return nil, err
	}
	if kind == "covers" {
		for _, entry := range obj {
			receipt, ok := entry.(map[string]any)
			media, _ := receipt["media_id"].(string)
			if !ok || media == "" {
				return nil, errors.New("封面回执格式错误")
			}
			origin, _ := receipt["gfs_origin"].(string)
			id, err := resolve(origin, fmt.Sprint(receipt["gfs_file_id"]))
			if err != nil {
				return nil, err
			}
			delete(receipt, "gfs_origin")
			delete(receipt, "gfs_file_id")
			receipt["file_id"] = id
		}
	} else if obj["File"] != nil {
		file, ok := obj["File"].(map[string]any)
		if !ok {
			return nil, errors.New("生图文件引用格式错误")
		}
		origin, _ := file["origin"].(string)
		id, err := resolve(origin, fmt.Sprint(file["id"]))
		if err != nil {
			return nil, err
		}
		delete(file, "origin")
		file["id"] = id
	}
	return json.Marshal(obj)
}
