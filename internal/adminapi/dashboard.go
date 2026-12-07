package adminapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

var dashboardZone = time.FixedZone("Asia/Shanghai", 8*60*60)

type dashboardCounts struct {
	Users       int64 `json:"users"`
	Workspaces  int64 `json:"workspaces"`
	Authorizers int64 `json:"authorizers"`
}

type dashboardAccountTypes struct {
	MiniPrograms     int64 `json:"mini_programs"`
	MiniGames        int64 `json:"mini_games"`
	OfficialAccounts int64 `json:"official_accounts"`
	ServiceAccounts  int64 `json:"service_accounts"`
	Unknown          int64 `json:"unknown"`
}

func (types *dashboardAccountTypes) add(accountType int, serviceType *int, rawCategories []byte) {
	switch accountType {
	case 1:
		if serviceType != nil {
			switch *serviceType {
			case 0, 1:
				types.OfficialAccounts++
				return
			case 2:
				types.ServiceAccounts++
				return
			}
		}
	case 2:
		var categories []struct {
			First string `json:"first"`
		}
		if json.Unmarshal(rawCategories, &categories) == nil {
			ordinary := false
			for _, category := range categories {
				switch strings.TrimSpace(category.First) {
				case "游戏", "小游戏":
					types.MiniGames++
					return
				case "", "文化互动":
					// 文化互动也允许小游戏，单凭这个类目无法识别。
				default:
					ordinary = true
				}
			}
			if ordinary {
				types.MiniPrograms++
				return
			}
		}
	}
	types.Unknown++
}

type dashboardDay struct {
	Date string `json:"date"`
	dashboardCounts
}

type dashboardData struct {
	Totals       dashboardCounts       `json:"totals"`
	AccountTypes dashboardAccountTypes `json:"account_types"`
	Series       []dashboardDay        `json:"series"`
}

func dashboardDays(now time.Time, days int) (time.Time, []dashboardDay) {
	year, month, day := now.In(dashboardZone).Date()
	start := time.Date(year, month, day-days+1, 0, 0, 0, 0, dashboardZone)
	series := make([]dashboardDay, days)
	for i := range series {
		series[i].Date = start.AddDate(0, 0, i).Format(time.DateOnly)
	}
	return start, series
}

func dashboardDayIndex(start, timestamp time.Time) int {
	return int(timestamp.Sub(start) / (24 * time.Hour))
}

func readDashboard(ctx context.Context, db *sql.DB, now time.Time, days int) (dashboardData, error) {
	start, series := dashboardDays(now, days)
	data := dashboardData{Series: series}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return dashboardData{}, err
	}
	defer tx.Rollback() //nolint:errcheck // after Commit, rollback is a no-op

	const totals = `SELECT (SELECT COUNT(*) FROM account), (SELECT COUNT(*) FROM tenant WHERE status <> ?)`
	if err := tx.QueryRowContext(ctx, totals, tenant.StatusDeleted).Scan(&data.Totals.Users, &data.Totals.Workspaces); err != nil {
		return dashboardData{}, fmt.Errorf("dashboard totals: %w", err)
	}
	if err := readDashboardTypes(ctx, tx, &data); err != nil {
		return dashboardData{}, fmt.Errorf("dashboard authorizer types: %w", err)
	}
	if err := readDashboardSeries(ctx, tx, start, data.Series); err != nil {
		return dashboardData{}, fmt.Errorf("dashboard trends: %w", err)
	}
	return data, tx.Commit()
}

func readDashboardTypes(ctx context.Context, tx *sql.Tx, data *dashboardData) error {
	const query = `SELECT account_type,
		CASE WHEN JSON_TYPE(JSON_EXTRACT(raw_info, '$.service_type_info.id')) = 'INTEGER'
			THEN JSON_EXTRACT(raw_info, '$.service_type_info.id') + 0 END,
		JSON_EXTRACT(raw_info, '$.MiniProgramInfo.categories')
		FROM authorizer WHERE auth_status = ?`
	rows, err := tx.QueryContext(ctx, query, authorizer.AuthStatusAuthorized)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	for rows.Next() {
		var accountType int
		var serviceType *int
		var categories []byte
		if err := rows.Scan(&accountType, &serviceType, &categories); err != nil {
			return err
		}
		data.Totals.Authorizers++
		data.AccountTypes.add(accountType, serviceType, categories)
	}
	return rows.Err()
}

func readDashboardSeries(ctx context.Context, tx *sql.Tx, start time.Time, series []dashboardDay) error {
	const query = `SELECT 0 AS kind, created_at FROM account WHERE created_at >= ? AND created_at < ?
		UNION ALL
		SELECT 1, created_at FROM tenant WHERE created_at >= ? AND created_at < ?
		UNION ALL
		SELECT 2, created_at FROM authorizer_token WHERE created_at >= ? AND created_at < ?`
	from, until := start.In(time.Local), start.AddDate(0, 0, len(series)).In(time.Local)
	rows, err := tx.QueryContext(ctx, query, from, until, from, until, from, until)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	for rows.Next() {
		var kind int
		var createdAt time.Time
		if err := rows.Scan(&kind, &createdAt); err != nil {
			return err
		}
		point := &series[dashboardDayIndex(start, createdAt)]
		switch kind {
		case 0:
			point.Users++
		case 1:
			point.Workspaces++
		case 2:
			point.Authorizers++
		}
	}
	return rows.Err()
}

func (a *API) platformDashboard(c *gin.Context) {
	days, err := strconv.Atoi(c.DefaultQuery("days", "30"))
	if err != nil || (days != 7 && days != 30) {
		httpx.ErrorL(c, http.StatusBadRequest, "days 须为 7 或 30")
		return
	}
	data, err := readDashboard(c.Request.Context(), a.d.DashboardDB, time.Now(), days)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "获取数据看板失败", err)
		return
	}
	httpx.OK(c, data)
}
