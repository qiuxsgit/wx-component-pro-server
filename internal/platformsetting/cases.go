package platformsetting

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
)

var (
	ErrCaseNotFound = errors.New("客户案例不存在")
	ErrCaseOrder    = errors.New("案例列表已发生变化，请刷新后重新排序")
)

// SiteImage 只持久化文件 ID，Verified 表示本次保存已核实上传票据。
type SiteImage struct {
	FileID   string
	Verified bool
}

type imageReader interface {
	URL(context.Context, int64, string, filestorage.ReadUse) (string, error)
}

func (image SiteImage) URL(ctx context.Context, client imageReader) *string {
	id, err := strconv.ParseInt(image.FileID, 10, 64)
	if err != nil || id <= 0 || client == nil {
		return nil
	}
	value, err := client.URL(ctx, id, "", filestorage.Preview)
	if err != nil {
		return nil
	}
	return &value
}

type SiteCase struct {
	ID                       int64
	Name, Label, Description string
	Published                bool
	Screenshots              []SiteImage
	QRCode                   SiteImage
}

type PublicCase struct {
	Name        string   `json:"name"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Screenshots []string `json:"screenshots"`
	QRCodeURL   *string  `json:"qrcode_url"`
}

func publicCases(ctx context.Context, items []SiteCase, client imageReader) []PublicCase {
	result := make([]PublicCase, 0, len(items))
	for _, item := range items {
		if !item.Published {
			continue
		}
		entry := PublicCase{Name: item.Name, Label: item.Label, Description: item.Description, QRCodeURL: item.QRCode.URL(ctx, client)}
		for _, image := range item.Screenshots {
			if u := image.URL(ctx, client); u != nil {
				entry.Screenshots = append(entry.Screenshots, *u)
			}
		}
		if len(entry.Screenshots) > 0 {
			result = append(result, entry)
		}
	}
	return result
}

func (r *Repository) PublicCases(ctx context.Context) ([]PublicCase, error) {
	items, err := r.ListCases(ctx, true)
	if err != nil {
		return nil, err
	}
	client, err := r.Storage(ctx)
	if err != nil {
		return nil, err
	}
	return publicCases(ctx, items, client), nil
}

const caseColumns = `id, name, label, description, storage_screenshots, IFNULL(NULLIF(qrcode_storage_id,0),''), published`

func scanCase(row interface{ Scan(...any) error }) (SiteCase, error) {
	var item SiteCase
	var data []byte
	if err := row.Scan(&item.ID, &item.Name, &item.Label, &item.Description, &data, &item.QRCode.FileID, &item.Published); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return item, ErrCaseNotFound
		}
		return item, fmt.Errorf("读取客户案例: %w", err)
	}
	var ids []string
	if err := json.Unmarshal(data, &ids); err != nil {
		return item, fmt.Errorf("读取案例截图: %w", err)
	}
	for _, id := range ids {
		item.Screenshots = append(item.Screenshots, SiteImage{FileID: id})
	}
	return item, nil
}

func (r *Repository) ListCases(ctx context.Context, publishedOnly bool) ([]SiteCase, error) {
	q := `SELECT ` + caseColumns + ` FROM public_site_case`
	if publishedOnly {
		q += ` WHERE published=1`
	}
	rows, err := r.db.QueryContext(ctx, q+` ORDER BY sort_order`)
	if err != nil {
		return nil, fmt.Errorf("查询客户案例: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	var items []SiteCase
	for rows.Next() {
		item, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// 新上传的文件已通过凭证和对象校验。未携带凭证时只允许沿用本行同用途的文件。
func (item *SiteCase) prepare(previous SiteCase) error {
	item.Published = previous.Published
	item.Name = strings.TrimSpace(item.Name)
	item.Label = strings.TrimSpace(item.Label)
	item.Description = strings.TrimSpace(item.Description)
	switch {
	case item.Name == "" || utf8.RuneCountInString(item.Name) > 128:
		return fmt.Errorf("%w: 请填写不超过 128 个字符的案例名称", ErrInvalid)
	case utf8.RuneCountInString(item.Label) > 64:
		return fmt.Errorf("%w: 展示标签最多 64 个字符", ErrInvalid)
	case item.Description == "" || utf8.RuneCountInString(item.Description) > 1024:
		return fmt.Errorf("%w: 请填写不超过 1024 个字符的案例简介", ErrInvalid)
	case len(item.Screenshots) == 0:
		return fmt.Errorf("%w: 请至少上传一张案例截图", ErrInvalid)
	}
	existing := make(map[string]bool, len(previous.Screenshots))
	for _, image := range previous.Screenshots {
		existing[image.FileID] = true
	}
	for _, image := range item.Screenshots {
		if image.FileID == "" || !image.Verified && !existing[image.FileID] {
			return fmt.Errorf("%w: 请重新上传案例截图", ErrInvalid)
		}
	}
	if item.QRCode.FileID != "" && !item.QRCode.Verified && item.QRCode.FileID != previous.QRCode.FileID {
		return fmt.Errorf("%w: 请重新上传小程序码", ErrInvalid)
	}
	return nil
}

// 新增与排序共用预置行锁，空列表也能串行分配展示顺序。
func lockCaseOrder(ctx context.Context, tx *sql.Tx) error {
	var id int64
	return tx.QueryRowContext(ctx, `SELECT id FROM platform_setting WHERE id=? FOR UPDATE`, singletonID).Scan(&id)
}

func (r *Repository) SaveCase(ctx context.Context, item *SiteCase) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	var previous SiteCase
	if item.ID != 0 {
		previous, err = scanCase(tx.QueryRowContext(ctx, `SELECT `+caseColumns+` FROM public_site_case WHERE id=? FOR UPDATE`, item.ID))
		if err != nil {
			return err
		}
	}
	if err := item.prepare(previous); err != nil {
		return err
	}
	ids := make([]string, len(item.Screenshots))
	for i, image := range item.Screenshots {
		ids[i] = image.FileID
	}
	images, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if item.ID == 0 {
		if err := lockCaseOrder(ctx, tx); err != nil {
			return err
		}
		var position int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sort_order),0)+1 FROM public_site_case`).Scan(&position); err != nil {
			return err
		}
		err = r.ids.Insert(ctx, "public_site_case", func(id int64) error {
			item.ID = id
			_, err := tx.ExecContext(ctx, `INSERT INTO public_site_case
				(id,name,label,description,storage_screenshots,qrcode_storage_id,sort_order)
				VALUES (?,?,?,?,?,?,?)`, id, item.Name, item.Label, item.Description, string(images), storageID(&item.QRCode.FileID), position)
			return err
		})
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE public_site_case SET name=?,label=?,description=?,storage_screenshots=?,qrcode_storage_id=? WHERE id=?`,
			item.Name, item.Label, item.Description, string(images), storageID(&item.QRCode.FileID), item.ID)
	}
	if err != nil {
		return fmt.Errorf("保存客户案例: %w", err)
	}
	return tx.Commit()
}

func (r *Repository) SetCasePublished(ctx context.Context, id int64, published bool) error {
	var exists bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM public_site_case WHERE id=?)`, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrCaseNotFound
	}
	_, err := r.db.ExecContext(ctx, `UPDATE public_site_case SET published=? WHERE id=?`, published, id)
	return err
}

func validCaseOrder(current, ids []int64) bool {
	if len(current) != len(ids) {
		return false
	}
	remaining := make(map[int64]bool, len(current))
	for _, id := range current {
		remaining[id] = true
	}
	for _, id := range ids {
		if !remaining[id] {
			return false
		}
		delete(remaining, id)
	}
	return true
}

func (r *Repository) OrderCases(ctx context.Context, ids []int64) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	if err := lockCaseOrder(ctx, tx); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM public_site_case ORDER BY sort_order FOR UPDATE`)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	var current []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		current = append(current, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !validCaseOrder(current, ids) {
		return ErrCaseOrder
	}
	for i, id := range ids {
		if current[i] == id {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE public_site_case SET sort_order=? WHERE id=?`, i+1, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
